package main

import (
	"bufio"
	"context"
	"github.com/Kourosh37/GoLiveX/internal/acquire"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHubManifest(t *testing.T) {
	for name, a := range catalog {
		t.Run(name, func(t *testing.T) {
			h := hubRequest{Name: name, App: name, IP: "192.0.2.1"}
			if !a.Private {
				h.Domain = name + ".example.com"
			}
			dir := t.TempDir()
			if e := hubProject(a, h, dir); e != nil {
				t.Fatal(e)
			}
			d, stack, e := parseDeploy(dir, h.Domain, map[string]bool{})
			if e != nil {
				t.Fatal(e)
			}
			j := &job{stack: stack, spec: d, work: dir}
			if e = allocatePorts([]*job{j}, map[string]string{}); e != nil {
				t.Fatal(e)
			}
			hubPorts(j)
			for _, s := range j.stack.Services {
				for _, v := range s.Environment {
					if strings.Contains(v, "@WEB@") || strings.Contains(v, "@HOST@") || strings.Contains(v, "@MEDIA@") || strings.Contains(v, "@SSH@") {
						t.Fatal(v)
					}
				}
			}
			if os.Getenv("GLX_TEST_DOCKER") == "1" {
				if e = j.validateCompose(context.Background()); e != nil {
					t.Fatal(e)
				}
			}
		})
	}
}
func TestHubWorkspace(t *testing.T) {
	file := filepath.Join(t.TempDir(), "golivex.yaml")
	c := config{Name: "lab", Version: 1, Projects: map[string]project{"api": {Path: ".", Remote: "/opt/api"}}}
	c.Server.Host = "localhost"
	c.Server.User = "deploy"
	c.Server.Port = 22
	c.Proxy.Type = "none"
	if e := create(file, c); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"personal", "company", "personal"} {
		c, e := load(file)
		if e != nil {
			t.Fatal(e)
		}
		if e = registerHub(context.Background(), file, c, hubRequest{Name: name, App: "forgejo"}, false); e != nil {
			t.Fatal(e)
		}
	}
	c, e := load(file)
	if e != nil || len(c.Projects) != 3 || c.Projects["personal"].Remote == c.Projects["company"].Remote {
		t.Fatal(c, e)
	}
	if registerHub(context.Background(), file, c, hubRequest{Name: "api", App: "forgejo"}, false) == nil {
		t.Fatal("overwrote project")
	}
}

func TestHubScope(t *testing.T) {
	if len(catalog) != 4 {
		t.Fatal(len(catalog))
	}
	for _, name := range []string{"forgejo", "rocketchat", "jitsi", "filebrowser"} {
		a, ok := catalog[name]
		if !ok {
			t.Fatal(name)
		}
		for _, img := range a.Images {
			for _, platform := range []string{"linux/amd64", "linux/arm64"} {
				id := acquire.PlatformDigest(img.Image, platform)
				if id == "" || !knownID(img.Image, platform, id) {
					t.Fatal(name, platform)
				}
				if name == "jitsi" && !strings.Contains(strings.Join(acquire.Sources(img.Image, true, platform), " "), "docker-mirror.liara.ir/"+strings.Split(img.Image, "@")[0]+"@"+id) {
					t.Fatal(img.Image)
				}
			}
		}
	}
}

func TestForgejoRunnerOptIn(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		dir := t.TempDir()
		h := hubRequest{Name: "git", App: "forgejo", Runner: enabled}
		if e := hubProject(catalog["forgejo"], h, dir); e != nil {
			t.Fatal(e)
		}
		_, stack, err := parseDeploy(dir, "", map[string]bool{})
		if err != nil {
			t.Fatal(err)
		}
		runner, ok := stack.Services["runner"]
		if ok != enabled || len(runner.Volumes) > 0 {
			t.Fatal("socket access in generated project")
		}
		if !enabled {
			continue
		}
		if stack.Services["web"].Environment["FORGEJO__actions__ENABLED"] != "true" {
			t.Fatal("actions disabled")
		}
		runner.Command = []string{"untrusted"}
		runner.Environment = map[string]string{"ENV": "untrusted"}
		stack.Services["runner"] = runner
		j := &job{stack: stack}
		hubPorts(j)
		if len(j.stack.Services["runner"].Volumes) > 0 {
			t.Fatal("unapproved socket")
		}
		j.state.Runner = true
		hubPorts(j)
		r := j.stack.Services["runner"]
		if len(r.Volumes) != 2 || len(r.Environment) != 0 || r.Command[0] != "sh" || !strings.Contains(r.Volumes[0], "docker.sock") {
			t.Fatal(r)
		}
	}
}

func TestHubResourceApproval(t *testing.T) {
	for _, tc := range []struct {
		name           string
		cpu, ram, disk int
		flag           bool
		answer         string
		fail, asked    bool
	}{
		{"exact", 2, 4096, 8192, false, "", false, false},
		{"small RAM", 2, 2267, 9000, false, "y\n", false, true},
		{"small CPU", 1, 4096, 9000, false, "n\n", true, true},
		{"default no", 2, 3000, 9000, false, "\n", true, true},
		{"EOF", 1, 2000, 9000, false, "", true, true},
		{"flag", 1, 2200, 9000, true, "", false, false},
		{"hard disk floor", 1, 2200, 8191, true, "y\n", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := hubRequest{Name: "rocketchat", CPU: 2, Memory: 4096, Disk: 8192, AllowLowResources: tc.flag}
			var out strings.Builder
			d := dialogue{bufio.NewReader(strings.NewReader(tc.answer)), &out}
			st := remoteState{CPUs: tc.cpu, Memory: int64(tc.ram) << 20, Free: int64(tc.disk) << 20}
			err := checkHubResources(t.Context(), d, &h, st)
			if (err != nil) != tc.fail || strings.Contains(out.String(), "[y/N]") != tc.asked || h.AllowLowResources != (tc.flag || tc.asked && !tc.fail) {
				t.Fatalf("err=%v approval=%t output=%s", err, h.AllowLowResources, out.String())
			}
			if tc.asked && (!strings.Contains(out.String(), "RAM (MiB)") || !strings.Contains(out.String(), "Disk (MiB)")) {
				t.Fatal(out.String())
			}
		})
	}
}

func TestHubResourceFlag(t *testing.T) {
	for _, name := range []string{"app", "pack"} {
		cmd, _, err := root(t.Context()).Find([]string{name, "install"})
		if err != nil || cmd.Flags().Lookup("allow-low-resources") == nil {
			t.Fatalf("%s install: %v", name, err)
		}
	}
}
