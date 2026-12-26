package main

import (
	"os"
	"path/filepath"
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
