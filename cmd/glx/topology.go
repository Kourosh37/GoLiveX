package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

type binding struct {
	address, protocol string
	host, target      int
}

func parseBinding(raw string) (binding, error) {
	b := binding{address: "127.0.0.1", protocol: "tcp"}
	ports, protocol, ok := strings.Cut(raw, "/")
	if ok {
		b.protocol = protocol
	}
	parts := strings.Split(ports, ":")
	bad := fmt.Errorf("unsupported port %q; use [127.0.0.1:|0.0.0.0:]auto:target or host:target with /tcp or /udp", raw)
	if len(parts) > 3 || b.protocol != "tcp" && b.protocol != "udp" {
		return b, bad
	}
	if len(parts) == 3 {
		b.address = parts[0]
		parts = parts[1:]
		if b.address != "127.0.0.1" && b.address != "0.0.0.0" {
			return b, bad
		}
	}
	if len(parts) == 2 && parts[0] != "auto" {
		n, e := strconv.Atoi(parts[0])
		if e != nil || n < 1 || n > 65535 {
			return b, bad
		}
		b.host = n
		// Existing Compose short syntax explicitly publishes on all interfaces.
		if strings.Count(ports, ":") == 1 {
			b.address = "0.0.0.0"
		}
	}
	n, e := strconv.Atoi(parts[len(parts)-1])
	if e != nil || n < 1 || n > 65535 {
		return b, bad
	}
	b.target = n
	return b, nil
}
func (b binding) render() string {
	return fmt.Sprintf("%s:%d:%d/%s", b.address, b.host, b.target, b.protocol)
}

func allocatePorts(jobs []*job, taken map[string]string) error {
	if taken == nil {
		taken = map[string]string{}
	}
	type pending struct {
		j           *job
		service, id string
		idx         int
		b           binding
	}
	var ports []pending
	for _, j := range jobs {
		j.req.Bindings = map[string]string{}
		for _, name := range slices.Sorted(maps.Keys(j.stack.Services)) {
			svc := j.stack.Services[name]
			for i, raw := range svc.Ports {
				b, e := parseBinding(raw)
				if e != nil {
					return e
				}
				id := fmt.Sprintf("%s:%s:%d/%s", j.req.Root, name, b.target, b.protocol)
				if _, ok := j.req.Bindings[id]; ok {
					return fmt.Errorf("duplicate publication for %s", id)
				}
				j.req.Bindings[id] = ""
				if b.host == 0 {
					prev, _, _ := strings.Cut(j.state.Bindings[id], "/")
					if n, e := strconv.Atoi(prev); e == nil && n >= 10000 && n <= 29999 {
						b.host = n
					}
				}
				ports = append(ports, pending{j, name, id, i, b})
			}
		}
	}
	// Reserve explicit and previously assigned ports before allocating new ones.
	for _, automatic := range []bool{false, true} {
		for _, p := range ports {
			b := p.b
			if (b.host == 0) != automatic {
				continue
			}
			key := func(n int) string { return strconv.Itoa(n) + "/" + b.protocol }
			if automatic {
				for n := 10000; n <= 29999; n++ {
					if taken[key(n)] == "" {
						b.host = n
						break
					}
				}
				if b.host == 0 {
					return errors.New("no available automatic host port")
				}
			}
			k := key(b.host)
			if owner := taken[k]; owner != "" && owner != p.id {
				return fmt.Errorf("%s needs host port %s already used by %s", p.id, k, owner)
			}
			taken[k] = p.id
			p.j.req.Bindings[p.id] = k
			p.j.stack.Services[p.service].Ports[p.idx] = b.render()
		}
	}
	return nil
}

func (j *job) topology(c config) error {
	j.networks = map[string]any{}
	for key, n := range j.stack.Networks {
		j.networks[key] = n
		if n.External {
			j.req.ExternalNetworks = append(j.req.ExternalNetworks, n.Name)
		}
	}
	slices.Sort(j.req.ExternalNetworks)
	j.req.NetworkOwners = map[string]string{}
	aliases := map[string]bool{}
	for provider, p := range c.Projects {
		for _, share := range p.Shares {
			if provider != j.name && share.Consumer != j.name {
				continue
			}
			client := c.Projects[share.Consumer]
			key := fmt.Sprintf("glx-share-%.20x", sha256.Sum256([]byte(strings.Join([]string{p.Remote, share.Service, client.Remote, share.Client, share.Alias}, "/"))))
			name := share.Service
			network := map[string]any{"name": key, "internal": true}
			var attachment any = map[string]any{"aliases": []string{share.Alias}}
			if j.name == share.Consumer {
				name = share.Client
				network = map[string]any{"name": key, "external": true}
				attachment = nil
				if _, exists := j.stack.Services[share.Alias]; aliases[share.Alias] || exists {
					return fmt.Errorf("ambiguous shared alias %s", share.Alias)
				}
				aliases[share.Alias] = true
				if !slices.Contains(j.spec.Required, share.Credential) && !slices.Contains(j.spec.Generate, share.Credential) {
					return fmt.Errorf("declare the dedicated consumer credential %s in deploy.required or deploy.generate", share.Credential)
				}
			}
			svc, ok := j.stack.Services[name]
			if !ok {
				return fmt.Errorf("missing shared service %s", name)
			}
			if _, dup := j.networks[key]; dup {
				return errors.New("duplicate service share")
			}
			if svc.Networks == nil {
				svc.Networks = map[string]any{"default": nil}
			}
			svc.Networks[key] = attachment
			j.stack.Services[name] = svc
			j.networks[key] = network
			j.req.NetworkOwners[key] = p.Remote
		}
	}
	if len(j.req.Routes) > 0 {
		j.networks["edge"] = map[string]any{"external": true, "name": "glx-proxy"}
		for _, r := range j.req.Routes {
			svc := j.stack.Services[r.Service]
			if svc.Networks == nil {
				svc.Networks = map[string]any{"default": nil}
			}
			alias := fmt.Sprintf("glx-%.20x", sha256.Sum256([]byte(j.req.Root+"/"+r.Service)))
			svc.Networks["edge"] = map[string]any{"aliases": []string{alias}}
			j.stack.Services[r.Service] = svc
		}
	}
	return nil
}
func (j *job) layout() error {
	raw, e := json.Marshal([]any{j.networks, j.req.Routes, j.req.Bindings})
	if e != nil {
		return e
	}
	if len(j.networks)+len(j.req.Bindings) > 0 || j.state.Layout != "" {
		j.req.Layout = fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	return nil
}

func (c config) selectedTargets(file, name string, deps bool) ([]string, map[string]string, error) {
	order, e := c.order(name, deps)
	if e != nil {
		return nil, nil, e
	}
	targets := map[string]string{}
	seen := map[string]bool{}
	for _, n := range order {
		paths, e := ciTargets(file, n, true, true)
		if e != nil {
			return nil, nil, e
		}
		if seen[paths[n]] {
			return nil, nil, fmt.Errorf("duplicate project directory %s", paths[n])
		}
		targets[n] = paths[n]
		seen[paths[n]] = true
	}
	return order, targets, nil
}

// Keep only runnable jobs in the queue. One scheduler owns dependency state.
func runJobs(ctx context.Context, c config, jobs []*job, parallel int, run func(*job) error) (map[string]string, error) {
	type node struct {
		job      *job
		waiting  int
		children []*node
		blocked  string
		failed   bool
	}
	type completion struct {
		n   *node
		err error
	}
	parallel = max(1, min(parallel, len(jobs)))
	nodes := make(map[string]*node, len(jobs))
	for _, j := range jobs {
		if nodes[j.name] != nil {
			return nil, fmt.Errorf("duplicate job %s", j.name)
		}
		nodes[j.name] = &node{job: j}
	}
	link := func(parent, child string) {
		p, n := nodes[parent], nodes[child]
		if p != nil && n != nil {
			n.waiting++
			p.children = append(p.children, n)
		}
	}
	for _, j := range jobs {
		p := c.Projects[j.name]
		for _, dep := range p.Depends {
			link(dep, j.name)
		}
		for _, share := range p.Shares {
			link(j.name, share.Consumer)
		}
	}
	ready := make([]*node, 0, len(jobs))
	for _, j := range jobs {
		if n := nodes[j.name]; n.waiting == 0 {
			ready = append(ready, n)
		}
	}
	done := make(chan completion, parallel)
	active := 0
	statuses := make(map[string]string, len(jobs))
	finish := func(n *node, err error) {
		j := n.job
		switch {
		case n.blocked != "":
			statuses[j.name] = "skipped · dependency " + n.blocked + " failed"
			n.failed = true
		case err != nil:
			statuses[j.name] = "failed · " + err.Error()
			n.failed = true
		case j.action == "no-op":
			statuses[j.name] = "unchanged"
		default:
			statuses[j.name] = "verified " + j.req.Release
		}
		for _, next := range n.children {
			if n.failed && (next.blocked == "" || j.name < next.blocked) {
				next.blocked = j.name
			}
			next.waiting--
			if next.waiting == 0 {
				ready = append(ready, next)
			}
		}
	}
	for len(ready) > 0 || active > 0 {
		for active < parallel && len(ready) > 0 {
			n := ready[0]
			ready = ready[1:]
			if n.blocked != "" || ctx.Err() != nil {
				finish(n, ctx.Err())
				continue
			}
			active++
			go func() {
				err := ctx.Err()
				if err == nil {
					err = run(n.job)
				}
				done <- completion{n, err}
			}()
		}
		if active > 0 {
			result := <-done
			active--
			finish(result.n, result.err)
		}
	}
	if len(statuses) != len(jobs) {
		return statuses, errors.New("dependency cycle in scheduled jobs")
	}
	var failed []string
	for _, j := range jobs {
		if nodes[j.name].failed {
			failed = append(failed, j.name)
		}
	}
	if len(failed) > 0 {
		return statuses, errors.Join(ctx.Err(), fmt.Errorf("failed or skipped: %s", strings.Join(failed, ", ")))
	}
	return statuses, nil
}

func hasPublishedPorts(jobs []*job) bool {
	for _, j := range jobs {
		for _, svc := range j.stack.Services {
			if len(svc.Ports) > 0 {
				return true
			}
		}
	}
	return false
}
func privateService(image string, port int) bool {
	parts := strings.Split(image, "/")
	name, _, _ := strings.Cut(parts[len(parts)-1], ":")
	name, _, _ = strings.Cut(name, "@")
	return slices.Contains([]string{"postgres", "mysql", "mariadb", "redis", "mongo", "rabbitmq", "elasticsearch", "minio", "valkey"}, name) || slices.Contains([]int{5432, 3306, 6379, 27017, 5672, 9200, 9300, 11211}, port)
}
