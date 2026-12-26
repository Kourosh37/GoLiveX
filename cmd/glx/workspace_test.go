package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkspaceOrderAndFailure(t *testing.T) {
	c := config{Projects: map[string]project{"app": {Depends: []string{"db"}}, "db": {}, "free": {}, "ui": {Depends: []string{"app"}}}}
	for _, test := range []struct {
		name string
		deps bool
		want string
	}{{"ui", false, "ui"}, {"ui", true, "db app ui"}, {"", false, "db app free ui"}} {
		got, err := c.order(test.name, test.deps)
		if err != nil || strings.Join(got, " ") != test.want {
			t.Fatal(got, err)
		}
	}
	c.Projects["db"] = project{Depends: []string{"ui"}}
	if _, err := c.order("", true); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatal(err)
	}
	c.Projects["db"] = project{}
	jobs := []*job{{name: "db"}, {name: "app"}, {name: "free"}, {name: "ui"}}
	var count atomic.Int32
	both := make(chan struct{})
	result, err := runJobs(t.Context(), c, jobs, 2, func(j *job) error {
		if count.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
		case <-time.After(2 * time.Second):
			return errors.New("independent jobs ran sequentially")
		}
		if j.name == "db" {
			return errors.New("unhealthy")
		}
		return nil
	})
	if err == nil || count.Load() != 2 || !strings.Contains(result["app"], "skipped") || !strings.Contains(result["ui"], "skipped") || !strings.Contains(result["free"], "verified") {
		t.Fatal(result, err)
	}
}

func TestPortsAndShares(t *testing.T) {
	newJob := func(name string, ports ...string) *job {
		return &job{name: name, req: rollout{Root: "/opt/" + name}, stack: production{Services: map[string]runtimeService{"app": {Image: "test", Ports: ports}}}}
	}
	a, b := newJob("a", "auto:3000", "auto:3000/udp"), newJob("b", "10001:3000")
	a.state.Bindings = map[string]string{"/opt/a:app:3000/tcp": "10003/tcp"}
	if e := allocatePorts([]*job{a, b}, map[string]string{"10000/tcp": "host"}); e != nil {
		t.Fatal(e)
	}
	if !slices.Equal(a.stack.Services["app"].Ports, []string{"127.0.0.1:10003:3000/tcp", "127.0.0.1:10000:3000/udp"}) {
		t.Fatal(a.stack)
	}
	for _, bad := range []string{"-1:80", "auto:0", "8000-8001:80", "22:22/sctp", "host:8080:80", "auto:90000"} {
		if _, e := parseBinding(bad); e == nil {
			t.Fatal(bad)
		}
	}
	if allocatePorts([]*job{b, newJob("c", "10001:5555")}, nil) == nil {
		t.Fatal("missed conflict")
	}
	if allocatePorts([]*job{newJob("a", "10000:80")}, map[string]string{"10000/tcp": "external"}) == nil {
		t.Fatal("host conflict")
	}
	c := config{Projects: map[string]project{"a": {Remote: "/opt/a", Shares: []share{{Service: "app", Client: "app", Alias: "store", Consumer: "b", Credential: "STORE_KEY"}}}, "b": {Remote: "/opt/b"}}}
	if e := b.topology(c); e == nil {
		t.Fatal("no credential")
	}
	b.spec.Required = []string{"STORE_KEY"}
	if e := a.topology(c); e != nil {
		t.Fatal(e)
	}
	if e := b.topology(c); e != nil {
		t.Fatal(e)
	}
	if len(a.networks) != 1 || len(b.networks) != 1 || !slices.Equal(c.deps("b"), []string{"a"}) {
		t.Fatal(a.networks, b.networks)
	}
	for k := range a.networks {
		if b.networks[k].(map[string]any)["external"] != true {
			t.Fatal(k)
		}
	}
}

func TestWorkspaceCLI(t *testing.T) {
	cfg := fixture(t, "version: 1\nname: demo\nserver: {host: localhost, user: deploy, port: 22}\nproxy: {type: caddy, domain: example.org, https: auto}\nprojects: {backend: {path: backend, remote: /opt/backend}}")
	dir := filepath.Dir(cfg)
	for _, n := range []string{"backend", "frontend"} {
		p := filepath.Join(dir, n)
		if e := os.Mkdir(p, 0700); e != nil {
			t.Fatal(e)
		}
		for f, b := range map[string]string{"glx-deploy.yaml": "version: 1\ndeploy: {compose: compose.yaml, checks: [{service: app, path: /, port: 3000}]}", "compose.yaml": "services: {app: {image: nginx}}", ".env": "SECRET=canary", "package.json": `{"name":"demo","scripts":{"start":"node index.js"}}`} {
			if e := os.WriteFile(filepath.Join(p, f), []byte(b), 0600); e != nil {
				t.Fatal(e)
			}
		}
	}
	run := func(fail bool, args ...string) string {
		t.Helper()
		cmd := root(t.Context())
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{"-c", cfg}, args...))
		if e := cmd.Execute(); (e != nil) != fail {
			t.Fatal(args, e, out.String())
		}
		if strings.Contains(out.String(), "canary") {
			t.Fatal("secret disclosed")
		}
		return out.String()
	}
	out := run(false, "scan", dir, "--recursive", "--json")
	if !json.Valid([]byte(out)) || !strings.Contains(out, "frontend") {
		t.Fatal(out)
	}
	run(false, "project", "add", filepath.Join(dir, "frontend"))
	run(false, "project", "depend", "frontend", "backend")
	before, _ := os.ReadFile(cfg)
	run(true, "project", "depend", "backend", "frontend")
	run(true, "project", "remove", "backend")
	after, _ := os.ReadFile(cfg)
	if !bytes.Equal(before, after) {
		t.Fatal("invalid update persisted")
	}
	run(false, "domain", "add", "backend", "example.org", "--path", "/api")
	run(false, "domain", "add", "frontend", "example.org")
	run(true, "domain", "add", "frontend", "example.org", "--path", "/api")
	run(false, "domain", "remove", "example.org")
	routes := run(false, "domain", "list")
	if strings.Contains(routes, "frontend") || !strings.Contains(routes, "example.org/api") {
		t.Fatal(routes)
	}
	run(false, "project", "remove", "frontend")
	if _, e := os.Stat(filepath.Join(dir, "frontend", ".env")); e != nil {
		t.Fatal(e)
	}
}

func TestSharedComposeValidation(t *testing.T) {
	if os.Getenv("GLX_TEST_DOCKER") != "1" {
		t.Skip("requires Compose v2")
	}
	c := config{Projects: map[string]project{"store": {Remote: "/opt/store", Shares: []share{{Service: "redis", Client: "app", Alias: "cache", Consumer: "web", Credential: "CACHE_PASSWORD"}}}, "web": {Remote: "/opt/web"}}}
	for _, n := range []string{"store", "web"} {
		j := &job{name: n, work: t.TempDir(), spec: deployment{Required: []string{"CACHE_PASSWORD"}}, req: rollout{Root: c.Projects[n].Remote}, stack: production{Services: map[string]runtimeService{}}}
		if n == "web" {
			j.stack.Services["app"] = runtimeService{Image: "test", Ports: []string{"auto:8080"}, Memory: "128m", CPUs: .25}
			j.req.Routes = []endpoint{{Service: "app", Domain: "example.org", Port: 8080, Path: "/"}}
		} else {
			j.stack.Services["redis"] = runtimeService{Image: "redis:7"}
		}
		if err := j.topology(c); err != nil {
			t.Fatal(err)
		}
		if err := allocatePorts([]*job{j}, nil); err != nil {
			t.Fatal(err)
		}
		if err := j.validateCompose(t.Context()); err != nil {
			t.Fatal(n, err)
		}
		if err := j.layout(); err != nil || j.req.Layout == "" {
			t.Fatal(err)
		}
	}
}

func TestAccessApproval(t *testing.T) {
	cfg := fixture(t, `version: 1
name: demo
server: {host: localhost, user: deploy, port: 22}
proxy: {type: none}
projects:
  store:
    path: ./store
    remote: /opt/store
    shares:
      - {service: redis, client: app, consumer: api, alias: cache, credential: CACHE_KEY, account: app, database: cache, grant: /usr/bin/grant, revoke: /usr/bin/revoke}
  api: {path: ., remote: /opt/api}
`)
	dir := filepath.Dir(cfg)
	for f, b := range map[string]string{"glx-deploy.yaml": "version: 1\ndeploy: {compose: compose.yaml, generate: [CACHE_KEY]}", "compose.yaml": "services: {app: {image: nginx}}"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(b), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, dry := range []bool{false, true} {
		args := []string{"-c", cfg, "project", "grant", "api", "cache"}
		if dry {
			args = append(args, "--dry-run")
		}
		cmd := root(t.Context())
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetIn(strings.NewReader("n\n"))
		cmd.SetArgs(args)
		err := cmd.Execute()
		if dry && err != nil || !dry && !errors.Is(err, errDeclined) || !strings.Contains(out.String(), "Generate and save") {
			t.Fatal(out.String(), err)
		}
	}
}
