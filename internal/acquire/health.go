package acquire

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// Probe only registry roots. No repository path, Docker credentials or
// network identifiers are sent. A challenge is a live registry, not proof
// that the requested manifest can be downloaded.
func Probe(ctx context.Context, registry string) bool {
	if !host.MatchString(registry) {
		return false
	}
	if registry == "docker.io" {
		registry = "registry-1.docker.io"
	}
	c, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(c, "GET", "https://"+registry+"/v2/", nil)
	if e != nil {
		return false
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := client.Do(req)
	if e != nil {
		return false
	}
	defer res.Body.Close()
	return res.StatusCode == 200 || res.StatusCode == 401
}

func Registry(ref string) string {
	first, _, ok := strings.Cut(ref, "/")
	if ok && strings.ContainsAny(first, ".:") {
		return first
	}
	return "docker.io"
}

func rank(ctx context.Context, refs []string, probe func(context.Context, string) bool) []string {
	if len(refs) < 2 {
		return refs
	}
	type result struct {
		ref   string
		live  bool
		delay time.Duration
	}
	results := make([]result, len(refs))
	var wg sync.WaitGroup
	for i, r := range refs {
		wg.Go(func() {
			start := time.Now()
			live := probe(ctx, Registry(r))
			delay := time.Since(start) / (50 * time.Millisecond)
			if i == 0 {
				delay = -1
			}
			results[i] = result{r, live, delay}
		})
	}
	wg.Wait()
	sort.SliceStable(results, func(i, j int) bool {
		a, b := results[i], results[j]
		if a.live != b.live {
			return a.live
		}
		return a.delay < b.delay
	})
	ordered := make([]string, len(results))
	for i, r := range results {
		ordered[i] = r.ref
	}
	return ordered
}
