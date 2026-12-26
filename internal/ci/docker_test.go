package ci

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Run explicitly with an already installed local Debian image. Never pull in tests.
func TestDockerLifecycle(t *testing.T) {
	if os.Getenv("GLX_TEST_DOCKER") != "1" {
		t.Skip("set GLX_TEST_DOCKER=1 for local Docker checks")
	}
	dir := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	put(t, dir, "input", "source")
	put(t, dir, ".env", "token=secret")
	put(t, dir, File, strings.Replace(sample, "echo ok", "test ! -e .env && test -f input && touch private && echo password=example", 1))
	opts := Options{Offline: true}
	run := func(o Options) error { return Run(context.Background(), "test", dir, o) }
	if err := run(opts); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "private")); !os.IsNotExist(err) {
		t.Fatal("host modified")
	}
	s, _ := storage(dir)
	if err := run(Options{Offline: true, Smart: true}); err != nil {
		t.Fatal(err)
	}
	history, e := s.records()
	if e != nil || len(history) != 1 || history[0].Status != "passed" || !history[0].Full {
		t.Fatal(history, e)
	}
	work := t.TempDir()
	hash, err := Snapshot(t.Context(), dir, work)
	if err != nil {
		t.Fatal(err)
	}
	if err = RequireFull(t.Context(), dir, work, hash, true); err != nil {
		t.Fatal(err)
	}
	if RequireFull(t.Context(), dir, work, hash, false) == nil || RequireFull(t.Context(), dir, work, "stale", true) == nil {
		t.Fatal("mismatched mode or stale source accepted")
	}
	b, e := os.ReadFile(filepath.Join(s.path("logs"), history[0].ID+".log"))
	if e != nil || strings.Contains(string(b), "password=example") {
		t.Fatal(string(b), e)
	}
	put(t, dir, File, strings.Replace(sample, "name: lint, run: echo ok", "name: lint, run: sleep 30, timeout: 500ms", 1))
	if run(Options{Offline: true, Smart: true}) == nil {
		t.Fatal("stale success after change")
	}
	history, e = s.records()
	if e != nil || history[0].Status != "failed" || history[0].FailedStage != "quality" {
		t.Fatal(history, e)
	}
	put(t, dir, "input", "changed")
	if e = run(Options{Offline: true, Retry: true}); e == nil || !strings.Contains(e.Error(), "source changed") {
		t.Fatal(e)
	}
}
