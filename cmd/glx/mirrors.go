package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Kourosh37/GoLiveX/internal/acquire"
	"github.com/spf13/cobra"
)

func mirrorsCommand(ctx context.Context) *cobra.Command {
	cmd := command("mirrors", "Rank public repositories by local reachability and latency", "mirrors --kind npm", nil)
	var kind, artifact, sum, output string
	cmd.Flags().StringVar(&artifact, "fetch", "", "Public repository-relative artifact path")
	cmd.Flags().StringVar(&sum, "sha256", "", "Expected SHA-256 from a trusted source")
	cmd.Flags().StringVar(&output, "output", "", "New file for the verified download")
	cmd.Flags().StringVar(&kind, "kind", "", "Package kind or upstream registry")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if artifact != "" || sum != "" || output != "" {
			if _, err := hex.DecodeString(sum); err != nil || len(sum) != 64 || output == "" || len(acquire.Bases(kind)) == 0 || !publicPath(artifact) {
				return fmt.Errorf("provide a package --kind, public relative --fetch path, --sha256 and new --output file")
			}
		}
		type result struct {
			acquire.Repository
			live    bool
			elapsed time.Duration
			status  string
		}
		var rows []result
		add := func(r acquire.Repository) {
			if kind == "" || kind == r.Kind {
				rows = append(rows, result{Repository: r, status: "unreachable"})
			}
		}
		for _, r := range acquire.Repositories {
			add(r)
		}
		for upstream, hosts := range acquire.Registries() {
			for _, h := range hosts {
				if h == "docker.io" {
					h = "registry-1.docker.io"
				}
				add(acquire.Repository{Kind: upstream, Provider: h, Base: "https://" + h, Probe: "/v2/"})
			}
		}
		if len(rows) == 0 {
			return fmt.Errorf("unknown repository kind %q", kind)
		}
		client := http.Client{Timeout: 10 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" || len(via) > 3 {
				return http.ErrUseLastResponse
			}
			return nil
		}}
		markers := map[string]string{"npm": "lodash", "yarn": "lodash", "nuget": "resources", "composer": "packages", "go": "v0.", "maven": "project", "node": "version", "pypi": "pip", "cargo": "\"dl\"", "alpine": "\x1f\x8b", "ruby": "\x1f\x8b"}
		var wg sync.WaitGroup
		slots := make(chan struct{}, 10)
		for i := range rows {
			wg.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				r := &rows[i]
				req, err := http.NewRequestWithContext(ctx, "GET", r.Base+r.Probe, nil)
				if err != nil {
					return
				}
				req.Header.Set("Accept", "*/*")
				start := time.Now()
				defer func() { r.elapsed = time.Since(start).Round(time.Millisecond) }()
				resp, err := client.Do(req)
				if err != nil {
					return
				}
				defer resp.Body.Close()
				r.status = resp.Status
				if r.Probe == "/v2/" {
					r.live = resp.StatusCode == 200 || resp.StatusCode == 401
					return
				}
				if resp.StatusCode != 200 {
					return
				}
				marker := markers[r.Kind]
				if marker == "" {
					marker = "BEGIN PGP SIGNED MESSAGE"
				}
				b, err := io.ReadAll(io.LimitReader(resp.Body, 8192))
				r.live = err == nil && (strings.Contains(string(b), marker) || r.Kind == "composer" && strings.Contains(string(b), "metadata-url"))
				if !r.live {
					r.status = "unexpected metadata"
				}
			})
		}
		wg.Wait()
		sort.Slice(rows, func(i, j int) bool {
			a, b := rows[i], rows[j]
			if a.Kind != b.Kind {
				return a.Kind < b.Kind
			}
			if a.live != b.live {
				return a.live
			}
			return a.elapsed < b.elapsed
		})
		for _, r := range rows {
			if artifact != "" {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				download := client
				download.Timeout = 5 * time.Minute
				if err := fetchPackage(ctx, &download, r.Base+artifact, sum, output); err == nil {
					return nil
				}
				continue
			}
			fmt.Fprintln(cmd.OutOrStdout(), r.Kind, r.Provider, r.Base, r.status, r.elapsed)
		}
		if artifact != "" {
			return fmt.Errorf("could not save verified %s artifact %s to %s", kind, artifact, output)
		}
		return ctx.Err()
	}
	return cmd
}

func publicPath(s string) bool {
	u, e := url.Parse(s)
	return e == nil && u.Path == s && s != "" && s != "." && s != ".." && !strings.HasPrefix(s, "../") && !path.IsAbs(s) && path.Clean(s) == s && !strings.ContainsAny(s, "\\?#%:")
}

func fetchPackage(ctx context.Context, client *http.Client, src, sum, dest string) error {
	req, e := http.NewRequestWithContext(ctx, "GET", src, nil)
	if e != nil {
		return e
	}
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Accept-Encoding", "identity")
	resp, e := client.Do(req)
	if e != nil {
		return e
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed (%d)", resp.StatusCode)
	}
	f, e := os.CreateTemp(filepath.Dir(dest), ".glx-fetch-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	h := sha256.New()
	_, e = transfer(io.MultiWriter(f, h), resp.Body, resp.ContentLength)
	closeErr := f.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	if !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), sum) {
		return fmt.Errorf("SHA-256 mismatch")
	}
	return os.Link(f.Name(), dest)
}
