package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestObservationSettings(t *testing.T) {
	fleetFixture(t)
	c, err := load("golivex.yaml")
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.Monitoring.normalized(c.Projects)
	if err != nil || p.Retain != 30 || p.Interval != 60 || p.Failures != 2 {
		t.Fatal(p, err)
	}
	for _, bad := range []monitorPolicy{{Interval: 10}, {Disk: 101}, {Certificate: -2}, {Backups: map[string]int{"api/../db": 12}}, {Backups: map[string]int{"unknown": 12}}} {
		c.Monitoring = bad
		if c.validate() == nil {
			t.Fatalf("invalid %+v", bad)
		}
	}
	t.Setenv("GLX_ALERT_WEBHOOK", "http://example.org/secret")
	for _, cmd := range []string{"observe enable --all", "observe enable --webhook", "observe uptime --since -1h", "observe alerts --limit 0", "observe collect --all --server production"} {
		fleetCLI(t, "", cmd, false)
	}
}

func TestObservationEmbedded(t *testing.T) {
	fleetFixture(t)
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("OBS_TEST_DIR", dir)
	// Exercise the same framed helper as a remote host, restricted to a temporary directory.
	ssh := `#!/usr/bin/env python3
import sys,os,re
helper=sys.stdin.buffer.read(int(re.search(r'read\((\d+)\)', sys.argv[-1]).group(1)))
prefix=helper.decode().rsplit("\nserve()",1)[0]
exec(prefix)
OBS_ROOT=Path(os.environ["OBS_TEST_DIR"])/sys.argv[-2]/"obs"
OBS_UNITS=OBS_ROOT.parent
trusted=lambda *args,**kwargs:None
def test_observed_project(root,name,now,row):
    row["checks"][name+"/deployment"]=True
observed_project=test_observed_project
observe_system=lambda *args:None
helper=(prefix+"\ntrusted=lambda *args,**kwargs:None\nobserved_project=lambda *args:None\nobserved_timers=lambda *args:None\nserve()").encode()
serve()
`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(ssh), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GLX_ALERT_WEBHOOK", "https://example.org/sensitive")
	out := fleetCLI(t, "", "observe enable --server staging --webhook --dry-run", true)
	if strings.Contains(out, "sensitive") || !strings.Contains(out, "Every 60s") {
		t.Fatal(out)
	}
	fleetCLI(t, "no\n", "observe enable --server staging --webhook", false)
	out = fleetCLI(t, "", "observe collect --all --json", true)
	if !strings.Contains(out, "rx_bytes") || !strings.Contains(out, "production") || !strings.Contains(out, "staging") {
		t.Fatal(out)
	}
	for _, query := range []struct{ cmd, want string }{
		{"history --json", "available_bytes"}, {"uptime --since 1h", "api/deployment · 100.0%"}, {"status --json", "last"}, {"alerts --json", "staging"},
	} {
		out = fleetCLI(t, "", "observe "+query.cmd+" --server staging", true)
		if !strings.Contains(out, query.want) {
			t.Fatal(out)
		}
	}
	fleetCLI(t, "ENABLE staging.example.org\n", "observe enable --server staging", true)
	scripts, e := filepath.Glob(filepath.Join(dir, "*", "obs", "*", "collect.py"))
	if e != nil || len(scripts) != 1 {
		t.Fatal(scripts, e)
	}
	if output, err := exec.CommandContext(t.Context(), "python3", "-I", scripts[0]).CombinedOutput(); err != nil || !strings.Contains(string(output), "CPU") {
		t.Fatal(err, string(output))
	}
	fleetCLI(t, "DISABLE staging.example.org\n", "observe disable --server staging", true)
	if _, err := os.Stat(scripts[0]); !os.IsNotExist(err) {
		t.Fatal("collector left after disable")
	}
	if !strings.Contains(fleetCLI(t, "", "observe history --server staging --json", true), "rx_bytes") {
		t.Fatal("lost monitoring history")
	}

}
