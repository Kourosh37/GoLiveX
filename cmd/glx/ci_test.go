package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCIIndependent(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if e := os.WriteFile("go.mod", []byte("module demo"), 0600); e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct {
		args []string
		fail bool
	}{
		{[]string{"ci", "init"}, false},
		{[]string{"ci", "--dry-run", "--step", "vet"}, false},
		{[]string{"ci", "--full", "--step", "vet"}, true},
		{[]string{"ci", "--retry", "--smart"}, true},
		{[]string{"ci", "--stage", "missing", "--dry-run"}, true},
	} {
		cmd := root(context.Background())
		cmd.SetArgs(tc.args)
		if err := cmd.Execute(); (err != nil) != tc.fail {
			t.Fatalf("%v: %v", tc.args, err)
		}
	}
}
func TestCIWorkspace(t *testing.T) {
	file := fixture(t, example)
	dir := filepath.Dir(file)
	for _, sub := range []string{"api", "web"} {
		if err := os.Mkdir(filepath.Join(dir, sub), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ciTargets(file, "", true, true); err == nil {
		t.Fatal("duplicate directory accepted")
	}
	m, err := ciTargets(file, "api", true, true)
	if err != nil || len(m) != 1 {
		t.Fatal(m, err)
	}
}
