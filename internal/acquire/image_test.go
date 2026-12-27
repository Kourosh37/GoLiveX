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
	if len(Sources("codeberg.org/forgejo/forgejo@"+digest, true)) != 1 {
		t.Fatal("unrelated registry")
	}
}
func TestRank(t *testing.T) {
	r := rank(t.Context(), []string{"docker.io/library/node", "example.org/library/node"}, func(ctx context.Context, h string) bool { return h == "example.org" })
	if r[0] != "example.org/library/node" {
		t.Fatal(r)
	}
}
