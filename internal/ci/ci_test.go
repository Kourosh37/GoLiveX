package ci

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sample = `version: 1
ci:
  image: debian:bookworm-slim
  stages:
    - name: prepare
      steps: [{name: deps, run: echo ok}]
    - name: quality
      parallel: true
      steps:
        - {name: lint, run: echo ok}
        - {name: format, run: echo ok}
    - name: tests
      steps:
        - {name: unit, run: echo ok}
        - {name: integration, run: echo ok}
`

func put(t *testing.T, dir, path, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, path), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}
func TestInvalidConfig(t *testing.T) {
	for _, pair := range [][2]string{{"version: 1", "version: 2"}, {"image:", "oops:"}, {"image:", "timeout: -5s\n  image:"}, {"image:", "cache: [/work]\n  image:"}, {"image:", "dockerfile: Dockerfile\n  image:"}, {"image: debian:bookworm-slim", "dockerfile: ../outside"}, {"name: format", "name: lint"}, {"name: tests", "name: quality"}, {"parallel: true", "parallel: true\n      parallel: false"}} {
		if _, err := Parse([]byte(strings.Replace(sample, pair[0], pair[1], 1))); err == nil {
			t.Errorf("accepted %q", pair[1])
		}
	}
}

func TestPlan(t *testing.T) {
	for _, tc := range []struct {
		opts Options
		want string
	}{
		{Options{}, "deps lint format unit integration"},
		{Options{Stage: "QUALITY"}, "deps lint format"},
		{Options{Step: "format"}, "deps format"},
		{Options{Step: "integration"}, "deps lint format unit integration"},
		{Options{Retry: true}, "deps lint unit integration"},
	} {
		p, e := Parse([]byte(sample))
		if e != nil {
			t.Fatal(e)
		}
		plan, e := selectStages(p, tc.opts, Record{Status: "failed", FailedStage: "quality", Failed: []string{"lint"}})
		if e != nil {
			t.Fatal(e)
		}
		var names []string
		for _, s := range plan {
			for _, st := range s.Steps {
				names = append(names, st.Name)
			}
		}
		if strings.Join(names, " ") != tc.want {
			t.Error(names)
		}
	}
}
func TestSnapshot(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, File, sample)
	put(t, dir, "input", "one")
	put(t, dir, ".env", "token=secret")
	tmp := t.TempDir()
	a, e := snapshot(context.Background(), dir, tmp)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(filepath.Join(tmp, ".env")); !os.IsNotExist(e) {
		t.Fatal("copied credentials")
	}
	put(t, dir, ".env", "changed")
	put(t, dir, "database.dump.gz.gpg", "backup")
	put(t, dir, "database.dump", "private data")
	put(t, dir, "export.glx", "private archive")
	b, e := snapshot(context.Background(), dir, t.TempDir())
	if e != nil || a != b {
		t.Fatal(e)
	}
	put(t, dir, "input", "two")
	c, e := snapshot(context.Background(), dir, t.TempDir())
	if e != nil || c == a {
		t.Fatal("stale fingerprint")
	}
	var buf bytes.Buffer
	if e = archive(tmp, &buf); e != nil {
		t.Fatal(e)
	}
	h, e := tar.NewReader(&buf).Next()
	if e != nil || h.Uid != 0 || h.Gid != 0 {
		t.Fatal(h, e)
	}
}
func TestInit(t *testing.T) {
	for _, name := range []string{"go.mod", "pyproject.toml", "package.json", "Dockerfile", "Makefile", "Cargo.toml", "compose.yaml"} {
		dir := t.TempDir()
		data := ""
		if name == "package.json" {
			data = `{"scripts":{"test":"vitest"}}`
			put(t, dir, "pnpm-lock.yaml", "")
		}
		if name == "compose.yaml" {
			data = "services: {test: {image: debian}}"
		}
		put(t, dir, name, data)
		if err := Init(dir); err != nil {
			t.Fatal(name, err)
		}
		if err := Init(dir); !os.IsExist(err) {
			t.Fatal("overwrote existing config")
		}
		if err := Run(context.Background(), "demo", dir, Options{Dry: true}); err != nil {
			t.Fatal(err)
		}
	}
}
func TestComposeIsolation(t *testing.T) {
	dir := t.TempDir()
	for _, extra := range []string{"privileged: true", "ports: [80]", "volumes: [/tmp:/tmp]", "network_mode: host", "env_file: .env", "container_name: db"} {
		put(t, dir, "compose.yaml", "services:\n  app:\n    image: debian\n    "+extra)
		if _, err := newEngine(Pipeline{Compose: "compose.yaml", Service: "app"}, Options{}, &output{}, dir, "", ""); err == nil {
			t.Errorf("accepted %s", extra)
		}
	}
}
func TestLogs(t *testing.T) {
	o := output{masks: []string{"example-value"}}
	o.detail("test", "safe\npassword=hidden\nBearer hidden\nhttps://user:hidden@example.org\n-----BEGIN PRIVATE KEY-----\nhidden\n-----END PRIVATE KEY-----\nexample-value", false)
	got := o.log.String()
	if strings.Contains(got, "hidden") || strings.Contains(got, "example-value") || !strings.Contains(got, "safe") {
		t.Fatal(got)
	}
	s := store{t.TempDir(), "project"}
	r := Record{ID: newID(), Full: true, Status: "passed", Source: "hash"}
	if e := s.save(r, o.log.Bytes()); e != nil {
		t.Fatal(e)
	}
	records, e := s.records()
	if e != nil || len(records) != 1 || records[0].Source != "hash" {
		t.Fatal(records, e)
	}
}
