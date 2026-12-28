package acquire

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

func TestFailover(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	ref := "library/registry@" + digest
	t.Setenv("GLX_DOCKER_MIRROR", "")
	sources := Sources(ref, true)
	count := 0
	have := ""
	run := func(ctx context.Context, args ...string) (string, error) {
		r := args[len(args)-1]
		if args[0] == "pull" {
			count++
			if r == sources[2] {
				have = r
				return "", nil
			}
		}
		if r == have {
			return "linux/amd64 " + digest, nil
		}
		return "", errors.New("unavailable")
	}
	probe := func(context.Context, string) bool { return true }
	if _, e := resolve(t.Context(), run, ref, "linux/amd64", true, true, probe); e == nil || count != 0 {
		t.Fatal("offline contacted upstream")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			id, e := resolve(t.Context(), run, ref, "linux/amd64", true, false, probe)
			if e != nil || id != digest {
				t.Error(id, e)
			}
		})
	}
	wg.Wait()
	if count != 3 {
		t.Fatal(count)
	}
	if _, e := resolve(t.Context(), run, ref, "linux/arm64", true, true, probe); e == nil {
		t.Fatal("wrong platform")
	}
	if len(Sources("team/confidential@"+digest, false)) != 1 || len(Sources("project:latest", true)) != 1 {
		t.Fatal("private or mutable reference disclosed")
	}
	if mirrors := Sources("codeberg.org/forgejo/forgejo@"+digest, true); len(mirrors) != 2 || mirrors[1] != "data.forgejo.org/forgejo/forgejo@"+digest {
		t.Fatal("missing official Forgejo mirror")
	}
}
func TestRank(t *testing.T) {
	r := rank(t.Context(), []string{"docker.io/library/node", "example.org/library/node"}, func(ctx context.Context, h string) bool { return h == "example.org" })
	if r[0] != "example.org/library/node" {
		t.Fatal(r)
	}
}

func TestTaggedFallback(t *testing.T) {
	for _, ref := range []string{"team/private:latest", "private.example.org/test:1", "registry:5000/foo/bar:1", "ubuntu@sha256:" + strings.Repeat("a", 64)} {
		if Mirrorable(ref) {
			t.Fatal(ref)
		}
	}
	for _, ref := range []string{"node:22", "docker.io/library/postgres:16", "nginx", "python:3.13-slim"} {
		if !Mirrorable(ref) {
			t.Fatal(ref)
		}
	}
	ref := "oven/bun:1"
	id := "sha256:" + strings.Repeat("c", 64)
	pulled, tagged := "", ""
	run := func(ctx context.Context, args ...string) (string, error) {
		last := args[len(args)-1]
		if args[0] == "pull" && strings.Contains(last, "/oven/bun@"+fallbackPins[ref]) {
			pulled = last
			return "", nil
		}
		if args[0] == "image" && args[1] == "tag" {
			tagged = last
			return "", nil
		}
		if last == pulled {
			return "linux/amd64 " + id, nil
		}
		return "", errors.New("unavailable")
	}
	got, err := resolve(t.Context(), run, ref, "linux/amd64", false, false, func(context.Context, string) bool { return true })
	if err != nil || got != id || tagged != ref {
		t.Fatal(got, err, tagged)
	}
}
