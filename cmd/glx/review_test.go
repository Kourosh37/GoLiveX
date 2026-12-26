package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestReviewedEnvironment(t *testing.T) {
	cfg := fixture(t, example)
	dir := filepath.Dir(cfg)
	original := "DATABASE_URL=postgres://user:canary@localhost:5432/db?sslmode=disable\nDEBUG=true\nVITE_APP=canary\nPRIVATE_ARG=canary\nBUILD_TOKEN=canary\n"
	for name, text := range map[string]string{
		"glx-deploy.yaml": "version: 1\ndeploy: {compose: compose.yaml, required: [DATABASE_URL], generate: [TOKEN]}",
		"compose.yaml":    "services: {app: {image: nginx, env_file: [.env]}, database: {image: 'postgres:17'}}",
		".env.local":      original,
		".env":            "DEV=canary",
		".env.example":    "TOKEN=",
		"Dockerfile":      "FROM alpine\nARG PRIVATE_ARG\nRUN --mount=type=secret,id=BUILD_TOKEN true\n",
	} {
		if e := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); e != nil {
			t.Fatal(e)
		}
	}
	run := func(args ...string) (string, error) {
		t.Helper()
		var output bytes.Buffer
		c := root(t.Context())
		c.SetIn(strings.NewReader("n\n"))
		c.SetOut(&output)
		c.SetErr(&output)
		c.SetArgs(append([]string{"-c", cfg}, args...))
		e := c.Execute()
		if strings.Contains(output.String(), "canary") || e != nil && strings.Contains(e.Error(), "canary") {
			t.Fatal("value disclosed")
		}
		return output.String(), e
	}
	if _, e := run("env", "import", "api", "--yes"); e == nil {
		t.Fatal("ambiguous selection")
	}
	if _, e := run("env", "import", "api", "--from", ".env.local"); !errors.Is(e, errDeclined) {
		t.Fatal(e)
	}
	if _, e := run("fix", "api", "--env-file", ".env.local", "--dry-run"); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(dir, reviewed)
	if _, e := os.Stat(path); !os.IsNotExist(e) {
		t.Fatal("preview wrote output")
	}
	if out, e := run("env", "import", "api", "--from", ".env.local", "--yes"); e != nil || !strings.Contains(out, "public build") || !strings.Contains(out, "private build") {
		t.Fatal(out, e)
	}
	read := func(name string) string {
		text, e := privateEnv(filepath.Join(dir, name))
		if e != nil {
			t.Fatal(e)
		}
		return text
	}
	before := read(reviewed)
	if strings.Contains(before, "VITE_APP") || strings.Contains(before, "PRIVATE_ARG") || strings.Contains(before, "BUILD_TOKEN") || !strings.Contains(before, "localhost") || !strings.Contains(before, "TOKEN=") {
		t.Fatal("incorrect import")
	}
	if out, e := run("env", "diff", "api", "--from", ".env.local"); e != nil || !strings.Contains(out, "unchanged DATABASE_URL") {
		t.Fatal(out, e)
	}
	for range 2 {
		if _, e := run("fix", "api", "--env-file", reviewed, "--yes"); e != nil {
			t.Fatal(e)
		}
		want := strings.Replace(strings.Replace(before, "localhost", "database", 1), "DEBUG=true", "DEBUG=false", 1)
		if read(reviewed) != want || read(".env.local") != original || read(".env") != "DEV=canary" {
			t.Fatal("changed source, generated key or URL components")
		}
	}
	if info, e := os.Stat(path); e != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal(info, e)
	}
	t.Setenv("PATH", dir)
	out, e := run("check", "api", "--env-file", reviewed, "--json")
	var result readiness
	if e == nil || json.Unmarshal([]byte(out), &result) != nil || result.Blockers == 0 {
		t.Fatal(out, e)
	}
}

func TestEnvironmentPlanning(t *testing.T) {
	for _, bad := range []string{"X=a\nX=b", "COMPOSE_FILE=a", "DOCKER_HOST=b", "K=$VALUE", "A='unterminated", "invalid line", "A=v\u2028B=s", "A=x\x00"} {
		if _, e := parseAssignments(bad, true); e == nil {
			t.Fatal("accepted unsafe assignment")
		}
	}
	for _, bad := range []string{"../.env", "/tmp/.env", ".env.example", ".env.glx-123", "secrets.txt"} {
		if candidateEnv(bad) {
			t.Fatal(bad)
		}
	}
	data, e := parseAssignments("A='a # $b' # note\r\nB=x=y\nC=\n", true)
	if e != nil || data["A"] != "'a # $b'" || data["B"] != "x=y" {
		t.Fatal("quoting")
	}
	d := deployment{Required: []string{"SERVER"}, Generate: []string{"SECRET"}, Routes: []endpoint{{Domain: "app.example.org", Path: "/"}}}
	old := assignments{"SECRET": "old", "SERVER": "only"}
	src := assignments{"SECRET": "new", "APP_URL": "http://127.0.0.1:8000/path", "DATABASE_URL": "postgres://localhost.example.org/db"}
	plan := planEnvironment(src, old, d, production{}, planOptions{fix: true, generate: true})
	if len(plan.missing) != 0 || plan.patch["SECRET"] != "" || plan.patch["APP_URL"] != "https://app.example.org/path" || plan.patch["DATABASE_URL"] != src["DATABASE_URL"] {
		t.Fatal("unsafe changes")
	}
	if planEnvironment(src, old, d, production{}, planOptions{replace: true}).patch["SECRET"] != "new" {
		t.Fatal("explicit replacement ignored")
	}
	stack := production{Services: map[string]runtimeService{"a": {Image: "redis:7"}, "b": {Image: "redis:8"}}}
	if got, _ := productionValue("REDIS_URL", "redis://localhost:6379", d, stack); got != "redis://localhost:6379" {
		t.Fatal("ambiguous endpoint guessed")
	}
}

func TestDeployEnvironmentTransport(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX fixture executables")
	}
	cfg := fixture(t, example)
	dir := filepath.Dir(cfg)
	tools := t.TempDir()
	for file, body := range map[string]string{
		"glx-deploy.yaml": "version: 1\ndeploy: {compose: compose.yaml, required: [API_KEY, KEEP]}",
		"compose.yaml":    "services: {app: {image: nginx, env_file: [.env]}}",
		".env.production": "API_KEY=local-canary\nKEEP=ignored-canary\nVITE_PUBLIC=browser-canary\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for name, script := range map[string]string{
		"docker": `#!/bin/sh
case "$1" in
context) echo unix:///fixture ;;
compose) cat >/dev/null ;;
image) echo 'linux/amd64 sha256:abc' ;;
*) exit 12 ;;
esac
`,
		"ssh": `#!/bin/sh
set -eu
case "$*" in *canary*) exit 13 ;; esac
request=$(tail -n1)
case "$request" in *ignored-canary*|*browser-canary*) exit 14 ;; esac
case "$request" in
  *'"Action":"activate"'*) case "$request" in *'"EnvPatch":{"API_KEY":"local-canary"}'*) ;; *) exit 15 ;; esac ;;
  *canary*) exit 16 ;;
esac
case "$request" in
  *'"Action":"pull"'*) echo '{"State":{"Env":"KEEP=server-canary","EnvStamp":"123"}}'; exit ;;
  *'"EnvStamp":"123","EnvKeys":["API_KEY"]'*) ;;
  *) exit 17 ;;
esac
case "$request" in
  *'"Action":"activate"'*) echo activated >> "$RECORD" ;;
  *'"Action":"inspect"'*) echo inspect >> "$RECORD" ;;
  *'"Action":"inventory"'*) echo inventory >> "$RECORD" ;;
  *) exit 18 ;;
esac
echo '{"State":{"Revision":"rev","Platform":"linux/amd64","Images":{"app":"sha256:abc"}}}'
`,
	} {
		if e := os.WriteFile(filepath.Join(tools, name), []byte(script), 0700); e != nil {
			t.Fatal(e)
		}
	}
	record := filepath.Join(tools, "record")
	t.Setenv("RECORD", record)
	t.Setenv("PATH", tools+":"+os.Getenv("PATH"))
	t.Setenv("DOCKER_HOST", "")
	for _, dry := range []bool{true, false} {
		o := deployOptions{dry: dry, offline: true, force: true, envFile: ".env.production"}
		if err := deploy(t.Context(), cfg, "api", o, dialogue{}); err != nil {
			t.Fatal(err)
		}
		b, e := os.ReadFile(record)
		want := "inspect\n"
		if !dry {
			want += "inspect\ninventory\nactivated\n"
		}
		if e != nil || string(b) != want {
			t.Fatal("unexpected SSH operations", e)
		}
	}
}

func TestCheckOnlySelectedSource(t *testing.T) {
	cfg := fixture(t, example)
	dir := filepath.Dir(cfg)
	for name, text := range map[string]string{
		"glx-deploy.yaml": "version: 1\ndeploy: {compose: compose.yaml}",
		"compose.yaml":    "services: {app: {image: nginx, environment: {API_KEY: '${API_KEY:?required}'}}}",
		".env.local":      "API_KEY=local-canary",
		".env.production": "OTHER=prod-canary",
	} {
		if e := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); e != nil {
			t.Fatal(e)
		}
	}
	p, e := loadReview(t.Context(), cfg, "api", true)
	if e != nil {
		t.Fatal(e)
	}
	for _, test := range []struct {
		name   string
		server assignments
		want   int
	}{
		{".env.local", nil, 0}, {".env.production", nil, 1}, {".env.production", assignments{"API_KEY": "present"}, 0},
	} {
		var r readiness
		p.checkEnvironment(t.Context(), test.name, test.server, &r)
		if r.Blockers != test.want {
			t.Fatal(test.name, r)
		}
	}
}
