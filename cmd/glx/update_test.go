package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestVersions(t *testing.T) {
	for _, c := range []struct {
		tag              string
		upgrade, invalid bool
	}{
		{"v1.10.0", true, false}, {"v1.9.9", false, false}, {"v1.8.11", false, false}, {"v1.9.10", true, false}, {"v2.0.0-rc", false, true}, {"../tag", false, true},
	} {
		got, err := newer(c.tag, "v1.9.9")
		if got != c.upgrade || (err != nil) != c.invalid {
			t.Errorf("%s: %v %v", c.tag, got, err)
		}
	}
}

func TestInstall(t *testing.T) {
	for _, payload := range []string{"corrupt", "new"} {
		t.Run(payload, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/SHA256SUMS":
					fmt.Fprintf(w, "%x  glx-test\n", sha256.Sum256([]byte("new")))
				case "/glx-test":
					fmt.Fprint(w, payload)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			path := filepath.Join(t.TempDir(), "glx")
			if err := os.WriteFile(path, []byte("old"), 0755); err != nil {
				t.Fatal(err)
			}
			err := install(context.Background(), server.Client(), server.URL+"/", "glx-test", path)
			want := "old"
			if payload == "new" {
				want = "new"
			}
			if (err == nil) != (want == "new") {
				t.Fatalf("unexpected result: %v", err)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != want {
				t.Fatalf("got %q %v", got, err)
			}
		})
	}
}

func TestUpdateSource(t *testing.T) {
	old := version
	defer func() { version = old }()
	version = "v1.8.0"
	var hits string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits += r.URL.Path
		if r.URL.Path == "/down" {
			http.Error(w, "offline", 503)
			return
		}
		fmt.Fprint(w, `{"tag_name":"v1.8.0"}`)
	}))
	defer server.Close()
	for _, tc := range []struct {
		source, first, want string
		fail                bool
	}{
		{"auto", "/a", "/a", false}, {"auto", "/down", "/down/b", false}, {"forgejo", "/down", "/down", true}, {"github", "/a", "/b", false}, {"invalid", "/a", "", true},
	} {
		hits = ""
		err := updateFrom(t.Context(), server.Client(), "", tc.source, releaseSource{"a", server.URL + tc.first, ""}, releaseSource{"b", server.URL + "/b", ""})
		if hits != tc.want || (err != nil) != tc.fail {
			t.Errorf("%+v: %s %v", tc, hits, err)
		}
	}
}
