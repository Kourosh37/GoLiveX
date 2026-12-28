package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kourosh37/GoLiveX/internal/ci"
	"github.com/Kourosh37/GoLiveX/internal/dockerize"
)

func appFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for file, text := range files {
		path := filepath.Join(dir, file)
		if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(path, []byte(text), 0600); e != nil {
			t.Fatal(e)
		}
	}
	return dir
}
func dockerizeCLI(t *testing.T, input string, args ...string) (string, error) {
	t.Helper()
	c := root(t.Context())
	var out bytes.Buffer
	c.SetOut(&out)
	c.SetErr(&out)
	c.SetIn(strings.NewReader(input))
	c.SetArgs(append([]string{"dockerize"}, args...))
	e := c.Execute()
	return out.String(), e
}
func TestDockerizeLifecycle(t *testing.T) {
	t.Setenv("PATH", "")
	dir := appFixture(t, map[string]string{
		"package.json":      `{"scripts":{"build":"echo PRIVATE","start":"node server.js"},"dependencies":{"express":"*"}}`,
		"package-lock.json": "{}",
		"server.js":         "const token=process.env.TOKEN;app.listen(4000);app.get('/health',ready)",
		".env":              "TOKEN=PRIVATE\n",
	})
	args := []string{dir, "--dev", "--postgres", "--redis", "--storage", "/app/uploads"}
	check := func(args []string, answer string, success bool) string {
		t.Helper()
		out, e := dockerizeCLI(t, answer, args...)
		if strings.Contains(out, "PRIVATE") || (e == nil) != success {
			t.Fatal(e, out)
		}
		return out
	}
	out := check(append(args, "--dry-run"), "", true)
	if !strings.Contains(out, "+++ Dockerfile") {
		t.Fatal(out)
	}
	check(args, "no\n", false)
	if _, e := os.Stat(filepath.Join(dir, "Dockerfile")); !os.IsNotExist(e) {
		t.Fatal("wrote without approval")
	}
	check(args, "yes\n", true)
	d, p, e := parseDeploy(dir, "", map[string]bool{})
	if e != nil || len(p.Services) != 3 || d.Checks[0].Port != 4000 || d.Checks[0].Path != "/health" || d.Required[0] != "TOKEN" || d.Generate[0] != "POSTGRES_PASSWORD" {
		t.Fatal(d, p, e)
	}
	read := func(name string) string {
		b, e := os.ReadFile(filepath.Join(dir, name))
		if e != nil {
			t.Fatal(e)
		}
		return string(b)
	}
	for _, name := range []string{"compose.dev.yaml", "Dockerfile", "glx-deploy.yaml", ".env.example", "compose.yaml", ".dockerignore"} {
		if strings.Contains(read(name), "PRIVATE") {
			t.Fatal(name)
		}
	}
	if !strings.Contains(read("Dockerfile"), "npm ci") || !strings.Contains(read("Dockerfile"), "USER 1000") || !strings.Contains(read(".env.example"), "TOKEN=") || !strings.Contains(read("compose.dev.yaml"), "127.0.0.1:4000") || read(".env") != "TOKEN=PRIVATE\n" {
		t.Fatal("incorrect output")
	}
	if !strings.Contains(check(args, "", true), "No file changes") {
		t.Fatal("not idempotent")
	}
	path := filepath.Join(dir, "Dockerfile")
	if e = os.WriteFile(path, []byte("FROM custom\n# PRIVATE"), 0600); e != nil {
		t.Fatal(e)
	}
	check(append(args, "--yes"), "", false)
	check(append(args, "--force"), "n\n", false)
	if !strings.Contains(read("Dockerfile"), "PRIVATE") {
		t.Fatal("lost custom edits")
	}
	check(append(args, "--force"), "yes\n", true)
}
func TestDockerizeProfiles(t *testing.T) {
	for _, tc := range []struct {
		profile string
		files   map[string]string
		expect  string
	}{
		{"go", map[string]string{"go.mod": "module example\ngo 1.26", "main.go": `package main
func main(){http.ListenAndServe(":8000",nil)}`}, "CGO_ENABLED=0"},
		{"static", map[string]string{"index.html": "Hi"}, "caddy file-server"},
		{"python", map[string]string{"main.py": "from fastapi import FastAPI\napp = FastAPI()", "requirements.txt": "fastapi"}, "uvicorn"},
		{"django", map[string]string{"manage.py": "# django", "config/wsgi.py": "application=None", "requirements.txt": "django"}, "config.wsgi:application"},
		{"node", map[string]string{"package.json": `{"scripts":{"build":"vite build"},"dependencies":{"vite":"*"}}`, "pnpm-lock.yaml": ""}, "pnpm install --frozen-lockfile"},
		{"dotnet", map[string]string{"API.csproj": "<TargetFramework>net8.0</TargetFramework>"}, "dotnet publish"},
		{"java", map[string]string{"pom.xml": "<project/>"}, "mvn -B package"},
		{"ruby", map[string]string{"Gemfile": "gem 'rails'"}, "rails"},
		{"rust", map[string]string{"Cargo.toml": "[package]"}, "cargo build"},
		{"php", map[string]string{"composer.json": "{}", "public/index.php": "<?php"}, "frankenphp"},
		{"deno", map[string]string{"deno.json": `{"tasks":{"start":"deno run app.ts"}}`}, "deno"},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			dir := appFixture(t, tc.files)
			out, e := dockerizeCLI(t, "", dir, "--yes")
			if e != nil || strings.Contains(out, "+USER ") {
				t.Fatal(e, out)
			}
			recipe, err := os.ReadFile(filepath.Join(dir, "Dockerfile"))
			if err != nil || !strings.Contains(string(recipe), strings.ReplaceAll(tc.expect, "caddy file-server", `"caddy","file-server"`)) || !strings.Contains(string(recipe), "USER ") {
				t.Fatal(e, out)
			}
			if _, _, e = parseDeploy(dir, "", map[string]bool{}); e != nil {
				t.Fatal(e)
			}
		})
	}
}
func TestDockerizeGuards(t *testing.T) {
	for _, files := range []map[string]string{
		{"unknown.xyz": "?"}, {"package.json": "{}", "go.mod": "module app"}, {"package.json": "{bad"}, {"package.json": "{}", "yarn.lock": "", "pnpm-lock.yaml": ""}, {"index.html": "hi", "Dockerfile.dockerignore": "!**"}, {"index.html": "hi", "a.js": strings.Repeat("x", 1<<20+1)},
	} {
		if _, e := dockerizeCLI(t, "", appFixture(t, files), "--yes"); e == nil {
			t.Fatal("should refuse unsafe or ambiguous recipe")
		}
	}
	dir := appFixture(t, map[string]string{"index.html": "hello"})
	for _, args := range [][]string{{"--port", "70000"}, {"--health", "/../oops"}, {"--start", "node a; exit"}, {"--storage", "/app/../../root"}, {"--dry-run", "--verify"}, {"--version", "20\nENV KEY=secret"}} {
		if _, e := dockerizeCLI(t, "", append([]string{dir, "--yes"}, args...)...); e == nil {
			t.Fatal(args)
		}
	}
	if e := os.Symlink(filepath.Join(dir, "index.html"), filepath.Join(dir, "Dockerfile")); e == nil {
		if _, e = dockerizeCLI(t, "", dir, "--force", "--yes"); e == nil {
			t.Fatal("replaced symlink")
		}
	}
}
func TestWriteRollback(t *testing.T) {
	dir := appFixture(t, map[string]string{"first": "original", "third": "edited"})
	e := writeChanges(t.Context(), dir, []fileChange{{"first", []byte("original"), []byte("replace")}, {"second", nil, []byte("added")}, {"third", nil, []byte("wrong")}})
	if e == nil {
		t.Fatal("missed concurrent change")
	}
	b, e := os.ReadFile(filepath.Join(dir, "first"))
	if e != nil || string(b) != "original" {
		t.Fatal(e)
	}
	if _, e = os.Stat(filepath.Join(dir, "second")); !os.IsNotExist(e) {
		t.Fatal("partial output")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if writeChanges(ctx, dir, []fileChange{{"test", nil, []byte("added")}}) == nil {
		t.Fatal("ignored cancellation")
	}
}
func TestVerificationIsolation(t *testing.T) {
	t.Setenv("POSTGRES_PASSWORD", "PRIVATE")
	dir := appFixture(t, map[string]string{"main.py": "print('hello')"})
	if _, e := dockerizeCLI(t, "", dir, "--yes", "--postgres", "--redis"); e != nil {
		t.Fatal(e)
	}
	_, stack, e := parseDeploy(dir, "", map[string]bool{})
	if e != nil {
		t.Fatal(e)
	}
	s := sandbox{t.TempDir(), "glxfixture", io.Discard}
	if e = s.configure(dockerize.Plan{}, stack); e != nil {
		t.Fatal(e)
	}
	b, _ := os.ReadFile(filepath.Join(s.dir, "check.yaml"))
	if !bytes.Contains(b, []byte("internal: true")) {
		t.Fatal("external network")
	}
	for _, bad := range []string{"PRIVATE", "./data", "ports:", "$", "env_file:"} {
		if bytes.Contains(b, []byte(bad)) {
			t.Fatal(bad)
		}
	}
}
func TestDockerizeIntegration(t *testing.T) {
	if os.Getenv("GLX_TEST_DOCKERIZE") != "1" {
		t.Skip("requires cached Python, Redis and PostgreSQL images")
	}
	dir := appFixture(t, map[string]string{"main.py": `from http.server import HTTPServer,SimpleHTTPRequestHandler
import os
assert not os.path.exists(".env")
assert os.environ["TOKEN"] != "PRIVATE"
HTTPServer(("0.0.0.0",8000),SimpleHTTPRequestHandler).serve_forever()`, ".env": "TOKEN=PRIVATE"})
	t.Setenv("TOKEN", "PRIVATE")
	g := generation{Options: dockerize.Options{Postgres: true, Redis: true, Storage: "/app/uploads"}, yes: true, verify: true, timeout: 3 * time.Minute}
	if e := generate(t.Context(), dir, g, dialog("", io.Discard)); e != nil {
		t.Fatal(e)
	}
}
func TestBuildProgressStripsLogs(t *testing.T) {
	var out bytes.Buffer
	p := buildProgress{out: &out, done: map[string]bool{}}
	for _, line := range []string{`{"vertexes":[{"digest":"abc","name":"[build 2/5] RUN echo PRIVATE","completed":"now"}]}`, `{"statuses":[{"id":"transferring context:","current":12345,"completed":"now"}]}`, `{"logs":[{"data":"PRIVATE"}]}`} {
		for _, b := range []byte(line + "\n") {
			p.Write([]byte{b})
		}
	}
	if strings.Contains(out.String(), "PRIVATE") || !strings.Contains(out.String(), "2/5 RUN") || !strings.Contains(out.String(), "12345 bytes") {
		t.Fatal(out.String())
	}
}
func TestDownloadSizeSharedLayers(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	load := func(ref string) (string, error) {
		if ref == "node@"+digest {
			return `{"layers":[{"digest":"` + digest + `","size":250}]}`, nil
		}
		return `{"manifests":[{"digest":"` + digest + `","platform":{"os":"linux","architecture":"amd64"}}]}`, nil
	}
	seen := map[string]bool{}
	for _, want := range []int64{250, 0} {
		if got, ok := manifestBytes("node:24", "amd64", seen, load); !ok || got != want {
			t.Fatal(got, ok)
		}
	}
	if _, ok := manifestBytes("node:24", "arm64", seen, load); ok {
		t.Fatal("wrong platform")
	}
}

func TestGeneratedSnapshot(t *testing.T) {
	dir := appFixture(t, map[string]string{"package.json": "{\"scripts\":{\"start\":\"node server.js\"}}", "server.js": "console.log(1)"})
	if _, e := dockerizeCLI(t, "", dir, "--yes"); e != nil {
		t.Fatal(e)
	}
	capture := func() string {
		hash, files, e := ci.DeploymentSnapshot(t.Context(), dir, t.TempDir())
		if e != nil || files["server.js"] == "" || files["compose.yaml"] == "" || files["Dockerfile"] == "" {
			t.Fatal(files, e)
		}
		return hash
	}
	before := capture()
	for _, file := range []string{"node_modules/a/x.js", "web/.next/cache/1", "build/bundle.js", ".pnpm-store/a", "src/.env.local"} {
		f := filepath.Join(dir, file)
		if e := os.MkdirAll(filepath.Dir(f), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(f, []byte("ignored"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	if before != capture() {
		t.Fatal("generated files changed deployment fingerprint")
	}
	if e := os.WriteFile(filepath.Join(dir, "server.js"), []byte("console.log(2)"), 0600); e != nil {
		t.Fatal(e)
	}
	if before == capture() {
		t.Fatal("lost code change")
	}
}

func TestNodeDependencyLayer(t *testing.T) {
	if os.Getenv("GLX_TEST_NODE") != "1" {
		t.Skip("requires cached node:24.24.0-bookworm-slim")
	}
	dir := appFixture(t, map[string]string{
		"package.json":       "{\"name\":\"demo\",\"version\":\"1.0.0\",\"scripts\":{\"start\":\"node server.js\"},\"dependencies\":{\"mydep\":\"file:./mydep\"}}",
		"mydep/package.json": "{\"name\":\"mydep\",\"version\":\"1.0.0\"}",
		"mydep/marker":       "runtime", "server.js": "console.log(1)",
		"node_modules/local": "host", "build/junk": "local", ".cache/junk": "local",
	})
	if _, err := dockerizeCLI(t, "", dir, "--yes", "--port", "3000", "--runtime", "node", "--version", "24.24.0"); err != nil {
		t.Fatal(err)
	}
	image := "glx-test-" + strings.ToLower(rand.Text())
	t.Cleanup(func() { _, _ = dockerOutput(context.Background(), "image", "rm", image) })
	build := func() []string {
		if _, err := dockerOutput(t.Context(), "build", "--network", "none", "-t", image, dir); err != nil {
			t.Fatal(err)
		}
		if _, err := dockerOutput(t.Context(), "run", "--rm", "--network", "none", image, "sh", "-ec", "test -f node_modules/mydep/marker && test ! -e node_modules/local && test ! -e build/junk && test ! -e .cache/junk"); err != nil {
			t.Fatal(err)
		}
		raw, err := dockerOutput(t.Context(), "image", "inspect", "-f", "{{json .RootFS.Layers}}", image)
		var layers []string
		if err != nil || json.Unmarshal([]byte(raw), &layers) != nil || len(layers) < 2 {
			t.Fatal(err, raw)
		}
		return layers
	}
	a := build()
	if err := os.WriteFile(filepath.Join(dir, "server.js"), []byte("console.log(2)"), 0600); err != nil {
		t.Fatal(err)
	}
	b := build()
	if !slices.Equal(a[:len(a)-1], b[:len(b)-1]) || slices.Equal(a, b) {
		t.Fatal("expected only the source layer to change")
	}
}
