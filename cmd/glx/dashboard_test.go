package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func TestDashboardNavigation(t *testing.T) {
	fleetFixture(t)
	targets, e := dashboardTargets("golivex.yaml")
	if e != nil || len(targets) != 3 {
		t.Fatal(e, len(targets))
	}
	m := &dashboard{ctx: t.Context(), targets: targets, interval: time.Second, width: 100, height: 20}
	press := func(key string) tea.Cmd {
		_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
		return cmd
	}
	press("]")
	if m.host != 1 || !strings.Contains(m.View(), "production") {
		t.Fatal(m.View())
	}
	press("4")
	m.Update(dashResult{seq: m.seq - 1, lines: []string{"stale"}})
	if strings.Contains(m.View(), "stale") {
		t.Fatal("old host overwrote state")
	}
	m.Update(dashResult{seq: m.seq, lines: []string{"\x1b[2Jclean\x07"}})
	if !strings.Contains(m.View(), "clean") || strings.Contains(m.View(), "\x1b[2J") {
		t.Fatal(m.View())
	}
	press("7")
	press("down")
	press("enter")
	if !m.confirm || !strings.Contains(m.View(), "y confirm") {
		t.Fatal(m.View())
	}
	if press("n") != nil || m.confirm {
		t.Fatal("cancel failed")
	}
	press("enter")
	if press("y") == nil {
		t.Fatal("action missing")
	}
	m.readonly = true
	press("1")
	press("7")
	if m.tab != 0 {
		t.Fatal("read-only allowed actions")
	}
	m.Update(tea.WindowSizeMsg{Width: 20, Height: 10})
	if !strings.Contains(m.View(), "resize") {
		t.Fatal(m.View())
	}
	press("q")
}
func TestDashboardReads(t *testing.T) {
	fleetFixture(t)
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	script := `#!/usr/bin/env python3
import sys,re,json
sys.stdin.buffer.read(int(re.search(r'read\((\d+)\)', sys.argv[-1]).group(1)))
r=json.loads(sys.stdin.buffer.readline())
s=dict(Report=['api'])
if r['Action']=='operations' and r['Ops']['Action']!='status':
    assert r['Ops']['Action'] in ('logs','monitor')
    if r['Dry']: s=dict(Revision="stable")
    else:
        assert r['Expected']=='stable'
        print(json.dumps(dict(Line='api')))
        s={}
elif r['Action']=='history': s=dict(Records=[dict(Release='api')])
print(json.dumps(dict(State=s)))
`
	if e := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0700); e != nil {
		t.Fatal(e)
	}
	targets, e := dashboardTargets("golivex.yaml")
	if e != nil {
		t.Fatal(e)
	}
	for tab := range 6 {
		rows, e := dashboardRead(t.Context(), targets[0], "api", tab)
		if e != nil || !strings.Contains(strings.Join(rows, " "), "api") {
			t.Fatal(tab, rows, e)
		}
	}
	var buf dashBuffer
	buf.WriteString(strings.Repeat("x", 200000))
	buf.WriteString("last")
	if buf.Len() != 128<<10 || !strings.HasSuffix(buf.String(), "last") {
		t.Fatal(buf.Len())
	}
}
