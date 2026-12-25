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
