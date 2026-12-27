package main

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestMirrorDownload(t *testing.T) {
	for _, s := range []string{"", "..", "../x", "https://example.org", "a/../x", "%2f", "a?secret", "/pkg"} {
		if publicPath(s) {
			t.Fatal(s)
		}
	}
	if !publicPath("golang.org/x/sys/@v/list") {
		t.Fatal("valid path")
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "data") }))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "file")
	fetch := func(s string) error {
		return fetchPackage(t.Context(), srv.Client(), srv.URL, fmt.Sprintf("%x", sha256.Sum256([]byte(s))), dest)
	}
	if fetch("bad") == nil {
		t.Fatal("corrupt")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := fetch("data"); err != nil {
		t.Fatal(err)
	}
	if fetch("data") == nil {
		t.Fatal("overwritten")
	}
}
