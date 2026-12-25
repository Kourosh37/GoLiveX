package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSetupOptions(t *testing.T) {
	file := fixture(t, strings.Replace(example, "port: 22", "port: 2202, identity: key, setup: {timezone: Asia/Tehran, swap: off, docker: false, log_rotation: false}", 1))
	c, err := load(file)
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(filepath.Dir(file), "key")
	if err = os.WriteFile(key, nil, 0600); err != nil {
		t.Fatal(err)
	}
	args, err := sshArgs(c, file, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(args, " "), "-i "+key+" -o IdentitiesOnly=yes") || !strings.Contains(strings.Join(args, " "), "-p 2202") {
		t.Fatal(args)
	}
	r := makeRequest(c, "setup")
	if r.Timezone != "Asia/Tehran" || r.Swap != "off" || r.Docker || r.Rotation || r.Dirs[0] != "/opt/api" {
		t.Fatal(r)
	}
	c.Server.Setup.Timezone = "Bad/UnknownZone"
	if c.validate() == nil {
		t.Fatal("invalid timezone accepted")
	}
}

func TestSetupPhases(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell helper")
	}
	dir := t.TempDir()
	file := fixture(t, example)
	stub := `#!/bin/sh
echo "$@" >> "$0.calls"
/bin/cat >/dev/null
echo '{"System":"Ubuntu","Steps":["Create /opt/api"]}'
`
	ssh := filepath.Join(dir, "ssh")
	if err := os.WriteFile(ssh, []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	for _, tc := range []struct {
		args  []string
		calls int
		fails bool
	}{
		{[]string{"setup", "--dry-run"}, 1, false},
		{[]string{"setup", "--yes"}, 2, false},
		{[]string{"setup", "--yes", "--dry-run"}, 0, true},
		{[]string{"proxy", "reload"}, 0, true},
	} {
		os.Remove(ssh + ".calls")
		cmd := root(context.Background())
		cmd.SetArgs(append(tc.args, "-c", file))
		if err := cmd.Execute(); (err != nil) != tc.fails {
			t.Errorf("%v: %v", tc.args, err)
		}
		data, _ := os.ReadFile(ssh + ".calls")
		if strings.Count(string(data), "sudo -n python3 -I -") != tc.calls {
			t.Fatalf("%v: %s", tc.args, data)
		}
	}
}
