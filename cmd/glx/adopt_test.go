package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAdoptSelection(t *testing.T) {
	c := config{Projects: map[string]project{"web": {Remote: "/opt/web", Depends: []string{"api"}}, "api": {Remote: "/opt/api"}}}
	group, e := c.adoptionTargets("", "web", true, false)
	if e != nil || len(group) != 2 || group[0].Name != "api" {
		t.Fatal(group, e)
	}
	for _, mode := range []string{"scan", "plan", "apply", "status", "abort", "resume"} {
		cmd, _, e := root(context.Background()).Find([]string{"adopt", mode})
		if e != nil || cmd.Name() != mode {
			t.Fatal(mode, e)
		}
	}
}
func TestLegacyPaths(t *testing.T) {
	p := project{Remote: "/opt/new"}
	a := legacySource{Root: "/opt/old", Containers: []string{"app-1"}, Data: map[string]string{"files": "volume:uploads"}}
	if e := a.validate(p); e != nil {
		t.Fatal(e)
	}
	for _, bad := range []legacySource{
		{Root: "/opt/new", Manual: true},
		{Root: "/opt/old"},
		{Root: "/opt/old", Containers: []string{"--all"}},
		{Root: "/opt/old", Manual: true, Data: map[string]string{"files": "../etc"}},
		{Root: "/opt/old", Manual: true, Containers: []string{"app"}},
	} {
		if bad.validate(p) == nil {
			t.Fatal(bad)
		}
	}
}

// Exercise the CLI and the embedded Python frames, redirecting SSH paths to a
// disposable workspace. Docker Compose and the activation checks run for real.
func TestAdoptRelease(t *testing.T) {
	if os.Getenv("GLX_TEST_DOCKER") != "1" || runtime.GOOS != "linux" {
		t.Skip("requires local Docker on Linux")
	}
	dir := t.TempDir()
	for _, path := range []string{"app", "new/images", "new/data", "old/data/files"} {
		if err := os.MkdirAll(filepath.Join(dir, path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	put := func(path, text string) {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(text), 0700); err != nil {
			t.Fatal(err)
		}
	}
	put("old/data/files/item", "test")
	put("old/.env", "VALUE=test\n")
	put("app/glx-deploy.yaml", "version: 1\ndeploy:\n  compose: compose.yaml\n  required: [VALUE]\n")
	id, err := exec.Command("docker", "image", "inspect", "-f", "{{.Id}}", "debian:bookworm-slim").Output()
	if err != nil {
		t.Fatal(err)
	}
	put("app/compose.yaml", `networks:
  core: {internal: true}
services:
  initialize:
    networks: [core]
    image: `+strings.TrimSpace(string(id))+`
    restart: "no"
    command: ["true"]
  bootstrap:
    networks: [core]
    image: debian:bookworm-slim
    depends_on:
      initialize: {condition: service_completed_successfully}
    command: ["true"]
  app:
    networks: [core]
    depends_on:
      bootstrap: {condition: service_completed_successfully}
    image: debian:bookworm-slim
    env_file: [.env]
    command: [sleep, "120"]
    volumes: ["./data/files:/files"]
`)
	put("golivex.yaml", `version: 1
name: test
server: {host: example.org, user: root, port: 22}
proxy: {type: none}
projects:
  app:
    path: app
    remote: /opt/new
    adopt: {root: /opt/old, manual: true, env: true, data: {files: files}}
`)
	put("ssh", `#!/usr/bin/env python3
import sys,os,re
if sys.argv[-1]=="-V":sys.exit(0)
length=int(re.search(r'read\((\d+)\)', sys.argv[-1]).group(1))
script=sys.stdin.buffer.read(length).decode()
base=os.environ["GLX_ADOPT_FIXTURE"]
exec(script[:-8].replace('"/opt/[a-zA-Z','"'+base+'/[a-zA-Z').replace('"/(opt|srv)/','"'+base+'/'))
local_mode=True
trusted=lambda *a,**kw:None
original=dispatch
def dispatch(req,stream):
    return original(json.loads(json.dumps(req).replace('/opt/',base+'/')),stream)
serve()
`)
	t.Setenv("GLX_ADOPT_FIXTURE", dir)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	project := fmt.Sprintf("glx%.10x", sha256.Sum256([]byte(dir+"/new")))
	defer func() {
		if b, err := exec.Command("docker", "compose", "-p", project, "-f", dir+"/new/docker-compose.yaml", "down", "-t", "1").CombinedOutput(); err != nil {
			t.Errorf("fixture cleanup: %v %s", err, b)
		}
	}()
	cmd := root(context.Background())
	cmd.SetArgs([]string{"-c", dir + "/golivex.yaml", "adopt", "apply"})
	cmd.SetIn(strings.NewReader("APPLY example.org\n"))
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	active := dir + "/new/images/active.json"
	before, err := os.ReadFile(active)
	if err != nil {
		t.Fatal(err)
	}
	next := root(context.Background())
	next.SetArgs([]string{"-c", dir + "/golivex.yaml", "deploy", "app"})
	if err = next.Execute(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(active)
	if err != nil || string(before) != string(after) {
		t.Fatal("unchanged deployment should reuse the adopted release", err)
	}
	for f, want := range map[string]string{".glx-adoption-backup/data/files/item": "test", "images/adoption.json": "complete", "data/files/item": "test", "images/active.json": "Release"} {
		data, err := os.ReadFile(dir + "/new/" + f)
		if err != nil || !strings.Contains(string(data), want) {
			t.Fatal(f, err)
		}
	}
}
