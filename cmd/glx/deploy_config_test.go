package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDeploySpec(t *testing.T) {
	dir := t.TempDir()
	put := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	base := "version: 1\ndeploy:\n  compose: compose.yaml\n"
	put("compose.yaml", "services: {web: {image: nginx:alpine}}")
	owners := map[string]bool{}
	parse := func() error { _, _, e := parseDeploy(dir, "app.example.com", owners); return e }
	put("glx-deploy.yaml", base+"  routes: [{service: web, path: /, port: 80}]")
	if e := parse(); e != nil {
		t.Fatal(e)
	}
	if parse() == nil {
		t.Fatal("route collision")
	}
	for _, bad := range []string{"  unknown: true", "  builds: {web: {context: ../outside}}", "  migrations: {service: api, command: migrate}", "  checks: [{service: web, port: 80, path: /../}]", "  generate: [A, A]", "---\nversion: 1"} {
		put("glx-deploy.yaml", base+bad)
		if parse() == nil {
			t.Fatal(bad)
		}
	}
	put("glx-deploy.yaml", base)
	for _, bad := range []string{"build: .", "volumes: ['./:/src']", "volumes: ['./data/../../:/app']", "env_file: ['../.env']", "depends_on: [unknown]", "extends: base"} {
		put("compose.yaml", "services: {web: {image: nginx, "+bad+"}}")
		if parse() == nil {
			t.Fatal(bad)
		}
	}
	if planAction(false, false, false) != "install" || planAction(true, true, false) != "no-op" || planAction(true, true, true) != "update" || planAction(true, false, false) != "update" {
		t.Fatal("plan")
	}
}

func TestDeployFlags(t *testing.T) {
	for _, args := range [][]string{{"--local-ci", "--require-ci"}, {"--local-ci", "--dry-run"}} {
		cmd := root(t.Context())
		cmd.SetArgs(append([]string{"deploy"}, args...))
		if e := cmd.Execute(); e == nil || !strings.Contains(e.Error(), "group") {
			t.Fatalf("expected conflicting flags, got %v", e)
		}
	}
}
func TestLocalEnvironment(t *testing.T) {
	cfg := fixture(t, example)
	dir := filepath.Dir(cfg)
	for name, text := range map[string]string{
		"glx-deploy.yaml": "version: 1\ndeploy: {compose: compose.yaml, generate: [TOKEN]}",
		"compose.yaml":    "services: {app: {image: nginx}}",
	} {
		if e := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); e != nil {
			t.Fatal(e)
		}
	}
	run := func(action string) error { return manageEnv(t.Context(), cfg, "api", action, false) }
	if e := run("init"); e != nil {
		t.Fatal(e)
	}
	if run("init") == nil {
		t.Fatal("overwrote env")
	}
	if e := run("validate"); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(dir, ".env")
	info, e := os.Stat(path)
	if e != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal(info, e)
	}
	if e = os.WriteFile(path, []byte("TOKEN=private-value\nTOKEN=x"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = run("validate"); e == nil || strings.Contains(e.Error(), "private-value") {
		t.Fatal("accepted duplicate or revealed value")
	}
}
