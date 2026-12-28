package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func recoveryConfig() config {
	c := config{Name: "lab", Version: 1, Projects: map[string]project{
		"db":     {Path: "db", Remote: "/opt/db"},
		"api":    {Path: "api", Remote: "/opt/api", Depends: []string{"db"}},
		"worker": {Path: "worker", Remote: "/opt/worker"},
	}}
	c.Server.Host = "192.0.2.1"
	c.Server.User = "deploy"
	c.Server.Port = 22
	c.Proxy.Type = "none"
	c.Monitoring.Backups = map[string]int{"db/main": 24, "worker": 3}
	return c
}

func TestChangeIP(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "golivex.yaml")
	if err := create(file, recoveryConfig()); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) error {
		cmd := root(t.Context())
		cmd.SetArgs(append([]string{"-c", file, "server", "set-ip"}, args...))
		return cmd.Execute()
	}
	if err := run("192.0.2.22", "--projects", "api"); err == nil {
		t.Fatal("overwrote source")
	}
	if err := run("192.0.2.22", "--projects", "api", "--profile", "new", "--port", "2222", "--user", "root"); err != nil {
		t.Fatal(err)
	}
	got, path, err := fleetFor(file).profile("new")
	if err != nil {
		t.Fatal(err)
	}
	if got.Server.Port != 2222 || got.Server.User != "root" || got.Server.Host != "192.0.2.22" || len(got.Projects) != 2 || got.Projects["db"].Remote != "/opt/db" || filepath.Join(filepath.Dir(path), got.Projects["api"].Path) != filepath.Join(dir, "api") {
		t.Fatal(got)
	}
	before, err := load(file)
	if err != nil || before.Server.Host != "192.0.2.1" || len(before.Projects) != 3 {
		t.Fatal(before, err)
	}
	if err = run("2001:db8::1"); err != nil {
		t.Fatal(err)
	}
	after, err := load(file)
	if err != nil || after.Server.Host != "2001:db8::1" || len(after.Projects) != 3 {
		t.Fatal(after, err)
	}
}

func TestServerArchive(t *testing.T) {
	dir := t.TempDir()
	const pass = "this-is-a-test-passphrase"
	file := filepath.Join(dir, "server.glx")
	data := []byte("sensitive-password-should-never-be-plaintext")
	cfg, err := encode(recoveryConfig())
	if err != nil {
		t.Fatal(err)
	}
	h := recoveryHeader{Format: recoveryVersion, Workspace: cfg, Ubuntu: "24.04", Platform: "linux/amd64"}
	for _, name := range []string{"docker.io_1.deb", "docker-compose-v2_1.deb", "containerd_1.deb", "runc_1.deb", "curl_1.deb", "ca-certificates_1.deb"} {
		path := filepath.Join(dir, name)
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		f, e := fileDigest(path)
		if e != nil {
			t.Fatal(e)
		}
		h.Packages = append(h.Packages, f)
	}
	if err = sealRecovery(file, pass, h, dir, func(w io.Writer) error { _, e := w.Write(data); return e }); err != nil {
		t.Fatal(err)
	}
	disk, err := os.ReadFile(file)
	if err != nil || bytes.Contains(disk, data) {
		t.Fatal("plaintext archive", err)
	}
	tmp := t.TempDir()
	_, c, part, err := openRecovery(file, pass, tmp)
	if err != nil {
		t.Fatal(err)
	}
	body, e := os.ReadFile(filepath.Join(tmp, part.Name))
	if e != nil || !bytes.Equal(body, data) || fingerprint(c) != fingerprint(recoveryConfig()) {
		t.Fatal(e, c)
	}
	disk[len(disk)-1] ^= 1
	if err = os.WriteFile(file, disk, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = openRecovery(file, pass, t.TempDir()); err == nil {
		t.Fatal("accepted corrupt file")
	}
}

func TestRecoveryInventory(t *testing.T) {
	c := recoveryConfig()
	rows := []hubRequest{{Root: "/opt/db", Revision: "1"}, {Root: "/opt/api", Revision: "2"}, {Name: "git", Root: "/opt/glx-git", App: "forgejo", Revision: "3"}}
	_, order, e := recoveryProjects(c, rows, nil)
	if e != nil || !slices.Equal(order, []string{"db", "api", "git"}) {
		t.Fatal(e, order)
	}
	_, order, e = recoveryProjects(c, rows, []string{"api"})
	if e != nil || !slices.Equal(order, []string{"db", "api"}) {
		t.Fatal(e, order)
	}
}
