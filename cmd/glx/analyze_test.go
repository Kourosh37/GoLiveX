package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kourosh37/GoLiveX/internal/analyze"
)

func TestAnalyzeCommand(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{
		"package.json": `{"scripts":{"start":"echo CANARY"},"dependencies":{"express":"*"}}`,
		"server.js":    "const token = process.env.KEY",
		".env":         "KEY=CANARY",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", "")
	t.Chdir(dir)
	for _, args := range [][]string{{"analyze"}, {"analyze", dir, "--verbose"}, {"analyze", ".", "--recursive", "--json"}} {
		cmd := root(t.Context())
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "CANARY") || !strings.Contains(out.String(), "Express") {
			t.Fatal("unexpected analysis output")
		}
		switch args[len(args)-1] {
		case "--json":
			var r analyze.Report
			if e := json.Unmarshal(out.Bytes(), &r); e != nil || r.Version != 1 || len(r.Projects) != 1 {
				t.Fatal(e)
			}
		case "--verbose":
			if !strings.Contains(out.String(), "inferred · package.json") {
				t.Fatal(out.String())
			}
		}
	}
}
