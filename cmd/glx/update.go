package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/Kourosh37/GoLiveX/internal/console"
)

const repo = "Kourosh37/GoLiveX"

var stable = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

func newer(tag, current string) (bool, error) {
	a, b := stable.FindStringSubmatch(tag), stable.FindStringSubmatch(current)
	if a == nil || b == nil {
		return false, fmt.Errorf("expected stable release versions, got %q and %q", tag, current)
	}
	for i := 1; i <= 3; i++ {
		if len(a[i]) != len(b[i]) {
			return len(a[i]) > len(b[i]), nil
		}
		if a[i] != b[i] {
			return a[i] > b[i], nil
		}
	}
	return false, nil
}

func fetch(ctx context.Context, client *http.Client, url string, dst io.Writer, limit int64, progress bool) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub returned %s for %s", resp.Status, url)
	}
	if resp.ContentLength > limit {
		return fmt.Errorf("download exceeds size limit")
	}
	src := io.LimitReader(resp.Body, limit+1)
	var n int64
	if progress {
		n, err = transfer(dst, src, resp.ContentLength)
	} else {
		n, err = io.Copy(dst, src)
	}
	if err != nil {
		return err
	}
	if n == 0 || n > limit {
		return fmt.Errorf("invalid download size for %s", url)
	}
	return nil
}

func update(ctx context.Context) error {
	if version == "dev" {
		return fmt.Errorf("install a release build first")
	}
	path, err := os.Executable()
	if err != nil {
		return err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" || len(via) > 5 {
			return fmt.Errorf("refused redirect")
		}
		return nil
	}}
	meter := console.Start(os.Stderr, "Checking GitHub Releases")
	var buf bytes.Buffer
	fetchErr := fetch(ctx, client, "https://api.github.com/repos/"+repo+"/releases/latest", &buf, 2<<20, false)
	meter.Finish(fetchErr == nil)
	if err := fetchErr; err != nil {
		return err
	}
	var release struct {
		Tag string `json:"tag_name"`
	}
	if err := json.Unmarshal(buf.Bytes(), &release); err != nil {
		return err
	}
	ok, err := newer(release.Tag, version)
	if err != nil {
		return err
	}
	if !ok {
		fmt.Println("Already up to date:", version)
		return nil
	}
	name := "glx-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	fmt.Printf("Downloading %s → %s…\n", version, release.Tag)
	base := "https://github.com/" + repo + "/releases/download/" + release.Tag + "/"
	if err := install(ctx, client, base, name, path); err != nil {
		return err
	}
	fmt.Println("✓ Installed GoLiveX", release.Tag)
	return nil
}

func install(ctx context.Context, client *http.Client, base, name, path string) error {
	var manifest bytes.Buffer
	if err := fetch(ctx, client, base+"SHA256SUMS", &manifest, 16384, false); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".glx-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	hash := sha256.New()
	err = fetch(ctx, client, base+name, io.MultiWriter(tmp, hash), 64<<20, true)
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	line := fmt.Sprintf("%x  %s", hash.Sum(nil), name)
	if !strings.Contains("\n"+manifest.String()+"\n", "\n"+line+"\n") {
		return fmt.Errorf("SHA-256 verification failed")
	}
	fmt.Println("✓ SHA-256 verified · Installing…")
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if err = os.Chmod(tmp.Name(), info.Mode().Perm()); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		return os.Rename(tmp.Name(), path)
	}
	// Windows permits renaming a running executable, but not replacing it directly.
	backup := tmp.Name() + ".old"
	if err = os.Rename(path, backup); err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		if rollback := os.Rename(backup, path); rollback != nil {
			return fmt.Errorf("%w; restore %s manually: %v", err, backup, rollback)
		}
		return err
	}
	os.Remove(backup)
	return nil
}
