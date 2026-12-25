package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const example = `version: 1
name: demo
server: {host: localhost, user: deploy, port: 22}
proxy: {type: none}
projects:
  api: {path: ., remote: /opt/api}
  web: {path: ., remote: /opt/web}
`

func fixture(t *testing.T, s string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "example.yaml")
	if err := os.WriteFile(file, []byte(s), 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestConfig(t *testing.T) {
	file := fixture(t, example)
	c, err := load(file)
	if err != nil {
		t.Fatal(err)
	}
	if err = create(file, c); err == nil {
		t.Fatal("overwrote existing file")
	}
	b, err := encode(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = load(fixture(t, string(b))); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{
		{"deploy", "-oProxyCommand=x"}, {"localhost", "-bad"}, {"port: 22", "port: 0"},
		{"port: 22", "password: secret"}, {"none", "caddy"}, {"/opt/web", "/opt/api"},
		{"/opt/web", "/opt/.."}, {"version: 1", "version: 1\nversion: 2"},
		{"name: demo", "name: demo\n---\nname: second"},
	} {
		if _, err := load(fixture(t, strings.Replace(example, pair[0], pair[1], 1))); err == nil {
			t.Errorf("accepted %v", pair)
		}
	}
}

func TestEditRejectsInvalid(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell helper")
	}
	file := fixture(t, example)
	editor := fixture(t, "#!/bin/sh\necho 'invalid: true' > \"$1\"\n")
	if err := os.Chmod(editor, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VISUAL", editor)
	if err := edit(context.Background(), file); err == nil {
		t.Fatal("accepted invalid edit")
	}
	b, _ := os.ReadFile(file)
	if string(b) != example {
		t.Fatal("lost original")
	}
}

func TestRemote(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell helper")
	}
	file := fixture(t, example)
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	helper := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$0.args\"\n"
	ssh := filepath.Join(dir, "ssh")
	if err := os.WriteFile(ssh, []byte(helper), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if doctor(ctx, fixture(t, "bad: true"), true) == nil {
		t.Fatal("accepted invalid config")
	}
	if _, err := os.Stat(ssh + ".args"); !os.IsNotExist(err) {
		t.Fatal("SSH ran before validation")
	}
	if err := doctor(ctx, file, true); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(ssh + ".args")
	for _, s := range []string{"StrictHostKeyChecking=yes", "BatchMode=yes", "ForwardAgent=no", "UpdateHostKeys=no", "--\nlocalhost\nsudo -n sh -c", "docker info --format", "docker compose version"} {
		if !strings.Contains(string(b), s) {
			t.Errorf("missing %s", s)
		}
	}
}
