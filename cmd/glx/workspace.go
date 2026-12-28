package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Kourosh37/GoLiveX/internal/analyze"
	"github.com/spf13/cobra"
)

func (c config) validateProject(p project) error {
	if p.EnvFile != "" && !candidateEnv(p.EnvFile) {
		return errors.New("env_file must be a project-root .env or .env.NAME")
	}
	for _, ref := range p.Requires {
		host, name, ok := strings.Cut(ref, "/")
		if !ok || !label.MatchString(host) || !label.MatchString(name) {
			return errors.New("requires entries must be SERVER/PROJECT")
		}
	}
	if p.Memory < 0 || p.Disk < 0 || p.Memory > 1<<30 || p.Disk > 1<<30 || math.IsNaN(p.CPU) || p.CPU < 0 || p.CPU > 65536 {
		return errors.New("invalid capacity estimate")
	}
	if p.Domain != "" && (!hostname(p.Domain) || !strings.Contains(p.Domain, ".") || c.Proxy.Type != "caddy") {
		return errors.New("project domain requires a valid hostname and Caddy")
	}
	if p.Routes != nil {
		seen := map[string]bool{}
		for _, r := range *p.Routes {
			if err := validatePool(r, true); err != nil {
				return err
			}
			key := strings.ToLower(r.Domain) + r.Path
			if !hostname(r.Domain) || !strings.Contains(r.Domain, ".") || c.Proxy.Type != "caddy" || !dnsLabel.MatchString(r.Service) || r.Port < 1 || r.Port > 65535 || !routePath.MatchString(r.Path) || path.Clean(r.Path) != r.Path || seen[key] {
				return fmt.Errorf("invalid or duplicate route %s", key)
			}
			seen[key] = true
		}
	}
	seen := map[string]bool{}
	for _, dep := range p.Depends {
		if _, ok := c.Projects[dep]; !ok || seen[dep] {
			return fmt.Errorf("unknown or duplicate dependency %q", dep)
		}
		seen[dep] = true
	}
	for _, s := range p.Shares {
		if s.Grant != "" || s.Revoke != "" {
			if !label.MatchString(s.Account) || !label.MatchString(s.Database) {
				return errors.New("access hooks require simple account and database names")
			}
			for _, hook := range []string{s.Grant, s.Revoke} {
				if hook != "" && (!routePath.MatchString(hook) || path.Clean(hook) != hook || hook == "/") {
					return errors.New("expected an absolute executable path inside the provider")
				}
			}
		}
		if _, ok := c.Projects[s.Consumer]; !ok || !dnsLabel.MatchString(s.Service) || !dnsLabel.MatchString(s.Client) || !dnsLabel.MatchString(s.Alias) || !envName.MatchString(s.Credential) {
			return errors.New("share requires a service, known consumer, client service, alias and credential key")
		}
	}
	return nil
}

func (c config) deps(name string) []string {
	deps := slices.Clone(c.Projects[name].Depends)
	for provider, p := range c.Projects {
		for _, s := range p.Shares {
			if s.Consumer == name {
				deps = append(deps, provider)
			}
		}
	}
	slices.Sort(deps)
	return slices.Compact(deps)
}

func (c config) order(name string, withDeps bool) ([]string, error) {
	state := map[string]int{}
	var order, chain []string
	var visit func(string) error
	visit = func(n string) error {
		if _, ok := c.Projects[n]; !ok {
			return fmt.Errorf("unknown project %q", n)
		}
		if state[n] == 1 {
			return fmt.Errorf("dependency cycle: %s", strings.Join(append(chain, n), " → "))
		}
		if state[n] == 2 {
			return nil
		}
		state[n] = 1
		chain = append(chain, n)
		if withDeps || name == "" {
			for _, dep := range c.deps(n) {
				if err := visit(dep); err != nil {
					return err
				}
			}
		}
		chain = chain[:len(chain)-1]
		state[n] = 2
		order = append(order, n)
		return nil
	}
	names := []string{name}
	if name == "" {
		names = slices.Sorted(maps.Keys(c.Projects))
	}
	for _, n := range names {
		if err := visit(n); err != nil {
			return nil, err
		}
	}
	return order, nil
}

func scanCommand(ctx context.Context) *cobra.Command {
	var recursive, asJSON bool
	cmd := command("scan [directory]", "Discover applications and deployment gaps without executing them", "scan ~/Projects --recursive", nil)
	cmd.Args = cobra.MaximumNArgs(1)
	cmd.Flags().BoolVar(&recursive, "recursive", false, "Split nested entrypoints and container directories")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Include structured evidence")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		dir := "."
		if len(args) > 0 {
			dir = args[0]
		}
		report, e := analyze.Scan(ctx, dir, recursive)
		if e != nil {
			return e
		}
		type app struct {
			analyze.Project
			Status      string   `json:"status"`
			Stack       []string `json:"stack"`
			Suggestions []string `json:"suggested_dependencies,omitempty"`
		}
		peers := map[string][]string{}
		for _, p := range report.Projects {
			peers[path.Base(p.Root)] = append(peers[path.Base(p.Root)], p.Root)
		}
		apps := make([]app, 0, len(report.Projects))
		for _, p := range report.Projects {
			a := app{Project: p, Status: "No static blockers"}
			if report.Incomplete {
				a.Status = "Partial scan"
			}
			for _, issue := range p.Issues {
				if issue.Severity == "blocker" {
					a.Status = "Needs review"
					if issue.Code == "deploy-missing" || issue.Code == "compose-missing" {
						a.Status = "Needs Docker"
						break
					}
					if issue.Code == "env-required" {
						a.Status = "Missing ENV"
					}
				}
			}
			for _, f := range p.Facts {
				switch f.Kind {
				case "language", "framework", "runtime", "worker", "schedule", "external service", "service", "container", "container service":
					a.Stack = append(a.Stack, f.Name)
				case "dependency":
					for _, peer := range peers[path.Base(f.Name)] {
						if p.Root != peer {
							a.Suggestions = append(a.Suggestions, peer)
						}
					}
				}
			}
			slices.Sort(a.Suggestions)
			a.Suggestions = slices.Compact(a.Suggestions)
			slices.Sort(a.Stack)
			a.Stack = slices.Compact(a.Stack)
			apps = append(apps, a)
		}
		out := cmd.OutOrStdout()
		if asJSON {
			return json.NewEncoder(out).Encode(map[string]any{"version": 1, "incomplete": report.Incomplete, "skipped": report.Skipped, "projects": apps})
		}
		fmt.Fprintf(out, "%d projects · %d skipped entries\n", len(apps), report.Skipped)
		for _, a := range apps {
			fmt.Fprintf(out, "%-26s %-20s %s\n", a.Root, a.Status, strings.Join(a.Stack, ", "))
			for _, s := range a.Suggestions {
				fmt.Fprintln(out, "  possible dependency ·", s, "· confirm with project depend")
			}
		}
		return nil
	}
	return cmd
}

func (c config) deployment(dir, name string, owners map[string]bool) (deployment, production, error) {
	p := c.Projects[name]
	domain := c.Proxy.Domain
	if p.Domain != "" {
		domain = p.Domain
	}
	d, stack, err := parseProject(dir, domain, owners, p)
	if err == nil {
		for i := range d.Routes {
			r := &d.Routes[i]
			r.TLS = c.Proxy.HTTPS
			if r.TLS == "manual" {
				spec, ok := c.certFor(r.Domain)
				if !ok {
					return d, stack, fmt.Errorf("no certificate configured for %s", r.Domain)
				}
				r.Slot = spec.slot()
			}
		}
	}
	return d, stack, err
}

func defaultRoute(d deployment, service string, port int) (endpoint, error) {
	if service != "" && port != 0 {
		return endpoint{Service: service, Port: port, Path: "/"}, nil
	}
	var options []endpoint
	for _, ep := range append(slices.Clone(d.Routes), d.Checks...) {
		if service != "" && ep.Service != service || port != 0 && ep.Port != port {
			continue
		}
		r := endpoint{Service: ep.Service, Port: ep.Port, Path: "/"}
		if !slices.ContainsFunc(options, func(v endpoint) bool { return v.Service == r.Service && v.Port == r.Port }) {
			options = append(options, r)
		}
	}
	if len(options) != 1 {
		return endpoint{}, errors.New("specify --service and --port for an unambiguous upstream")
	}
	return options[0], nil
}

func addWorkspaceCommands(root *cobra.Command, ctx context.Context, file *string) {
	projects := command("project", "Manage workspace membership and dependencies", "project list", nil)
	domains := command("domain", "Manage desired Caddy routes in the workspace", "domain list", nil)
	root.AddCommand(scanCommand(ctx), projects, domains)
	projects.AddCommand(uninstallProjects(ctx, file), accessCommand(ctx, file, "grant"), accessCommand(ctx, file, "revoke"))
	for _, def := range []struct {
		parent    *cobra.Command
		use, help string
		count     int
		write     bool
	}{
		{projects, "list", "Show deployment order", 0, false}, {projects, "info project", "Show configuration and dependencies", 1, false},
		{projects, "add directory", "Register a local directory", 1, true}, {projects, "remove project", "Forget a project locally and leave the server intact", 1, true},
		{projects, "depend project dependency", "Confirm a dependency", 2, true}, {projects, "undepend project dependency", "Remove an explicit dependency", 2, true},
		{domains, "list", "List effective workspace routes", 0, false}, {domains, "check", "Check route ownership and DNS against the server", 0, false},
		{domains, "add project hostname", "Add a route for the next deployment", 2, true}, {domains, "remove hostname", "Remove a route for the next deployment", 1, true},
	} {
		cmd := command(def.use, def.help, def.parent.Name()+" "+def.use, nil)
		cmd.Args = cobra.ExactArgs(def.count)
		var name, service, prefix string
		var port int
		if def.parent == projects && cmd.Name() == "add" {
			cmd.Flags().StringVar(&name, "name", "", "Unique project name")
		}
		if def.parent == domains && def.write {
			cmd.Flags().StringVar(&prefix, "path", "/", "URL prefix")
			if cmd.Name() == "add" {
				cmd.Flags().StringVar(&service, "service", "", "Compose upstream")
				cmd.Flags().IntVar(&port, "port", 0, "Internal HTTP port")
			}
		}
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			run := func(filename string) error {
				c, e := load(filename)
				if e != nil {
					return e
				}
				order, _ := c.order("", true)
				if def.parent == projects {
					e = c.projectAction(filename, cmd, args, name, order)
				} else {
					e = c.domainAction(ctx, filename, cmd, args, order, service, prefix, port, def.write)
				}
				if e != nil {
					return e
				}

				if !def.write {
					return nil
				}
				if e = c.validate(); e != nil {
					return e
				}
				b, e := encode(c)
				if e != nil {
					return e
				}
				return os.WriteFile(filename, b, 0600)
			}
			if !def.write {
				return run(*file)
			}
			if e := rewriteConfig(ctx, *file, run); e != nil {
				return e
			}
			fmt.Fprintln(out, "Workspace updated locally · server unchanged")
			return nil
		}
		def.parent.AddCommand(cmd)
	}
}
func checkDNS(ctx context.Context, server, domain string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	hosts, e := net.DefaultResolver.LookupHost(ctx, server)
	if e != nil {
		return e
	}
	ips, e := net.DefaultResolver.LookupHost(ctx, domain)
	if e != nil {
		return e
	}
	for _, ip := range ips {
		if slices.Contains(hosts, ip) {
			return nil
		}
	}
	return fmt.Errorf("%s does not resolve to the configured server; review DNS or CDN", domain)
}

func (c config) projectAction(filename string, cmd *cobra.Command, args []string, name string, order []string) error {
	out := cmd.OutOrStdout()
	if cmd.Name() == "add" {
		dir, e := filepath.Abs(args[0])
		if e != nil {
			return e
		}
		dir, e = filepath.EvalSymlinks(dir)
		if e != nil {
			return e
		}
		if st, e := os.Stat(dir); e != nil || !st.IsDir() {
			return errors.New("expected a local project directory")
		}
		if name == "" {
			name = filepath.Base(dir)
		}
		if _, ok := c.Projects[name]; ok {
			return errors.New("project already registered; use --name")
		}
		base, e := filepath.Abs(filepath.Dir(filename))
		if e != nil {
			return e
		}
		rel, e := filepath.Rel(base, dir)
		if e != nil {
			return e
		}
		for _, p := range c.Projects {
			other := p.Path
			if !filepath.IsAbs(other) {
				other = filepath.Join(base, other)
			}
			if resolved, err := filepath.EvalSymlinks(other); err == nil && resolved == dir {
				return errors.New("directory already registered")
			}
		}
		c.Projects[name] = project{Path: filepath.ToSlash(rel), Remote: "/opt/" + name}
	} else {
		if len(args) > 0 {
			if _, ok := c.Projects[args[0]]; !ok {
				return errors.New("unknown project")
			}
			order = args[:1]
		}
		for _, n := range order {
			p := c.Projects[n]
			switch cmd.Name() {
			case "remove":
				delete(c.Projects, n)
			case "depend", "undepend":
				if cmd.Name() == "depend" {
					p.Depends = append(p.Depends, args[1])
				} else {
					p.Depends = slices.DeleteFunc(p.Depends, func(v string) bool { return v == args[1] })
				}
				c.Projects[n] = p
			case "info":
				return json.NewEncoder(out).Encode(map[string]any{"project": p, "dependencies": c.deps(n)})
			default:
				fmt.Fprintln(out, n, p.Path, p.Remote, "depends on", c.deps(n))
			}
		}
	}

	return nil
}
func (c config) domainAction(ctx context.Context, filename string, cmd *cobra.Command, args, order []string, service, prefix string, port int, write bool) error {
	out := cmd.OutOrStdout()
	if c.Proxy.Type != "caddy" {
		return errors.New("configure Caddy first")
	}
	owners := map[string]bool{}
	changed := false
	for _, n := range order {
		p, e := loadReview(ctx, filename, n, true)
		if e != nil {
			return e
		}
		if p.specErr != nil {
			return p.specErr
		}
		routes := p.spec.Routes
		if cmd.Name() == "add" && args[0] == n {
			r, e := defaultRoute(p.spec, service, port)
			if e != nil {
				return e
			}
			if _, ok := p.stack.Services[r.Service]; !ok {
				return errors.New("unknown upstream service")
			}
			r.Domain = strings.ToLower(args[1])
			r.Path = prefix
			routes = append(routes, r)
			changed = true
		}
		if cmd.Name() == "remove" {
			before := len(routes)
			routes = slices.DeleteFunc(routes, func(r endpoint) bool { return r.Domain == strings.ToLower(args[0]) && r.Path == prefix })
			changed = changed || len(routes) != before
		}
		if write && ((cmd.Name() == "add" && args[0] == n) || len(routes) != len(p.spec.Routes)) {
			v := c.Projects[n]
			v.Routes = &routes
			c.Projects[n] = v
		}
		for _, r := range routes {
			key := r.Domain + r.Path
			if owners[key] {
				return fmt.Errorf("duplicate route %s", key)
			}
			owners[key] = true
			fmt.Fprintf(out, "%s %s → %s:%d\n", n, key, r.Service, r.Port)
			if cmd.Name() == "check" {
				if e = checkDNS(ctx, c.Server.Host, r.Domain); e != nil {
					return e
				}
			}
		}
	}
	if write && !changed {
		return errors.New("unknown project or route")
	}
	return nil
}
