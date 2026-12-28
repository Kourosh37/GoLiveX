package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Kourosh37/GoLiveX/internal/ci"
)

func TestManualCertificate(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caDER, e := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if e != nil {
		t.Fatal(e)
	}
	ca, e = x509.ParseCertificate(caDER)
	if e != nil {
		t.Fatal(e)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: []string{"*.example.org"}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, e := x509.CreateCertificate(rand.Reader, leaf, ca, &k.PublicKey, key)
	if e != nil {
		t.Fatal(e)
	}
	secret, _ := x509.MarshalPKCS8PrivateKey(k)
	put := func(name, kind string, b []byte) {
		t.Helper()
		if e := os.WriteFile(filepath.Join(dir, name), pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: b}), 0600); e != nil {
			t.Fatal(e)
		}
	}
	put("leaf.crt", "CERTIFICATE", der)
	put("ca.pem", "CERTIFICATE", caDER)
	put("tls.key", "PRIVATE KEY", secret)
	cfg := config{}
	cfg.Proxy.HTTPS = "manual"
	spec := certificateSpec{Domain: "*.example.org", Cert: "leaf.crt", Key: "tls.key", CA: "ca.pem"}
	cfg.Proxy.Certificates = []certificateSpec{spec}
	if e = cfg.validateTLS(); e != nil {
		t.Fatal(e)
	}
	if _, ok := cfg.certFor("api.example.org"); !ok {
		t.Fatal("wildcard missing")
	}
	for _, bad := range []string{"example.org", "api.dev.example.org"} {
		if _, ok := cfg.certFor(bad); ok {
			t.Fatal("overbroad wildcard")
		}
	}
	file := filepath.Join(dir, "golivex.yaml")
	cert, e := spec.load(t.Context(), file)
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(certSummary(cert.certStatus), "CRITICAL") {
		t.Fatal("expiry warning missing")
	}
	t.Run("encrypted PKCS12", func(t *testing.T) {
		if _, err := exec.LookPath("openssl"); err != nil {
			t.Skip("requires OpenSSL")
		}
		t.Setenv("BUNDLE_TEST_PASSWORD", "test-only")
		export := exec.CommandContext(t.Context(), "openssl", "pkcs12", "-export", "-inkey", "tls.key", "-in", "leaf.crt", "-out", "site.p12", "-passout", "env:BUNDLE_TEST_PASSWORD")
		export.Dir = dir
		if err := export.Run(); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, "site.p12"), 0600); err != nil {
			t.Fatal(err)
		}
		bundle := spec
		bundle.Cert, bundle.Key, bundle.PasswordEnv = "site.p12", "", "BUNDLE_TEST_PASSWORD"
		got, err := bundle.load(t.Context(), file)
		if err != nil {
			t.Fatal(err)
		}
		if got.Chain != cert.Chain || got.Key != cert.Key {
			t.Fatal("PKCS12 mismatch")
		}
		t.Setenv("BUNDLE_TEST_PASSWORD", "incorrect")
		if _, err = bundle.load(t.Context(), file); err == nil {
			t.Fatal("accepted incorrect password")
		}
	})
	spec.Domain = "example.org"
	if _, e = spec.load(t.Context(), file); e == nil {
		t.Fatal("SAN mismatch")
	}
	spec.Domain = "api.example.org"
	if runtime.GOOS != "windows" {
		os.Chmod(filepath.Join(dir, "tls.key"), 0644)
		if _, e = spec.load(t.Context(), file); e == nil {
			t.Fatal("insecure key permissions")
		}
		os.Chmod(filepath.Join(dir, "tls.key"), 0600)
	}
	wrong, _ := x509.MarshalPKCS8PrivateKey(key)
	put("tls.key", "PRIVATE KEY", wrong)
	if _, e = spec.load(t.Context(), file); e == nil {
		t.Fatal("wrong key accepted")
	}
	put("archive.pfx", "PRIVATE KEY", secret)
	work := t.TempDir()
	if _, e = ci.Snapshot(t.Context(), dir, work); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"archive.pfx", "tls.key"} {
		if _, e = os.Stat(filepath.Join(work, name)); !os.IsNotExist(e) {
			t.Fatal("credential included in build context")
		}
	}
}
func TestChunkArchiveReuse(t *testing.T) {
	dir := t.TempDir()
	body := make([]byte, chunkSize+17)
	rand.Read(body)
	makeArchive := func(label string) artifact {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for i, b := range [][]byte{[]byte(label), body} {
			if e := tw.WriteHeader(&tar.Header{Name: fmt.Sprintf("blob%d", i), Mode: 0600, Size: int64(len(b))}); e != nil {
				t.Fatal(e)
			}
			if _, e := tw.Write(b); e != nil {
				t.Fatal(e)
			}
		}
		tw.Close()
		a, e := splitArchive(bytes.NewReader(buf.Bytes()), "test", dir)
		if e != nil {
			t.Fatal(e)
		}
		var restored bytes.Buffer
		for _, p := range a.Chunks {
			b, e := os.ReadFile(filepath.Join(dir, p.Sum))
			if e != nil {
				t.Fatal(e)
			}
			r, e := gzip.NewReader(bytes.NewReader(b))
			if e != nil {
				t.Fatal(e)
			}
			if _, e = io.Copy(&restored, r); e != nil {
				t.Fatal(e)
			}
			r.Close()
		}
		if !bytes.Equal(restored.Bytes(), buf.Bytes()) || a.Sum != fmt.Sprintf("%x", sha256.Sum256(buf.Bytes())) {
			t.Fatal("data changed")
		}
		return a
	}
	a := makeArchive("a")
	b := makeArchive(strings.Repeat("x", 7000))
	if a.Chunks[1] != b.Chunks[1] || a.Chunks[0] == b.Chunks[0] {
		t.Fatal("layer reuse failed")
	}
}

func TestCachedDockerTransfer(t *testing.T) {
	if os.Getenv("GLX_TEST_DOCKER") != "1" || runtime.GOOS == "windows" {
		t.Skip("requires cached Debian and local Docker")
	}
	ctx := t.Context()
	id, e := dockerOutput(ctx, "image", "inspect", "--format", "{{.Id}}", "debian:bookworm-slim")
	if e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", dir)
	cache, e := cacheDir()
	if e != nil {
		t.Fatal(e)
	}
	a, e := cachedArchive(ctx, id, cache, false)
	if e != nil {
		t.Fatal(e)
	}
	if a.Bytes == 0 || len(a.Chunks) < 2 {
		t.Fatal("expected chunked archive")
	}
	if b, e := cachedArchive(ctx, id, cache, true); e != nil || b.Sum != a.Sum {
		t.Fatal("cannot reuse image manifest", e)
	}
	// Run the exact SSH frames and embedded helpers against a disposable directory.
	// Only replace root ownership, Docker operations and the read-only inspection.
	remote := filepath.Join(dir, "project")
	for _, name := range []string{"images", "data"} {
		if e = os.MkdirAll(filepath.Join(remote, name), 0700); e != nil {
			t.Fatal(e)
		}
	}
	t.Setenv("FIXTURE", remote)
	t.Setenv("IMAGE", id)
	helper := `#!/usr/bin/env python3
import sys,os,re
length=int(re.search(r'read\((\d+)\)', sys.argv[-1]).group(1))
import gzip
script=gzip.decompress(sys.stdin.buffer.read(length)).decode()
assert script.endswith("serve()\n")
exec(script[:-8])
CHUNKS=Path(os.environ["FIXTURE"])/"chunks"
image_id=os.environ["IMAGE"]
trusted=lambda *a,**kw:None
inspect_project=lambda *a,**kw:{"Revision":"rev"}
def docker(*args,**kwargs):
    if args[:2]==("image","load"):
        assert kwargs["stdin"].read(1)
        return ""
    return "" if kwargs.get("optional") else image_id
serve()
`
	if e = os.WriteFile(filepath.Join(dir, "ssh"), []byte(helper), 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	j := job{name: "fixture", req: rollout{Root: remote, Expected: "rev"}}
	s := connection{user: "root"}
	if e = j.upload(ctx, s, a); e != nil {
		t.Fatal(e)
	}
	if j.req.Transferred == 0 {
		t.Fatal("expected initial transfer")
	}
	j.req.Transferred = 0
	if e = j.upload(ctx, s, a); e != nil || j.req.Transferred != 0 {
		t.Fatal("unexpected repeat upload", e)
	}
	path := filepath.Join(remote, "chunks", a.Chunks[0].Sum)
	if e = os.WriteFile(path, []byte("corrupt"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = j.upload(ctx, s, a); e != nil || j.req.Transferred != a.Chunks[0].Bytes {
		t.Fatal("incorrect repair", e)
	}
}

func TestOfflineBundleIntegrity(t *testing.T) {
	base := t.TempDir()
	input := filepath.Join(base, "debs")
	os.Mkdir(input, 0700)
	os.WriteFile(filepath.Join(input, "fixture_1.0_amd64.deb"), []byte("synthetic"), 0600)
	os.WriteFile(filepath.Join(input, "secret.key"), []byte("private"), 0600)
	dir := filepath.Join(base, "bundle")
	if e := prepareBundle(t.Context(), dir, input, nil); e != nil {
		t.Fatal(e)
	}
	if _, e := os.Stat(filepath.Join(dir, "secret.key")); !os.IsNotExist(e) {
		t.Fatal("unrelated credential included")
	}
	if e := prepareBundle(t.Context(), dir, input, nil); e == nil {
		t.Fatal("existing bundle overwritten")
	}
	os.WriteFile(filepath.Join(dir, "fixture_1.0_amd64.deb"), []byte("tampered"), 0600)
	c := root(t.Context())
	c.SetArgs([]string{"offline", "install", "--dir", dir, "--dry-run", "-c", fixture(t, example)})
	if e := c.Execute(); e == nil || !strings.Contains(e.Error(), "checksum mismatch") {
		t.Fatal(e)
	}
}
func TestOfflineModesAndStrategies(t *testing.T) {
	for _, mode := range []string{"auto", "internal", "off", "manual"} {
		c := config{}
		c.Proxy.HTTPS = mode
		if mode == "manual" {
			c.Proxy.Certificates = []certificateSpec{{Domain: "test.example", Cert: "cert.pem", Key: "key.pem"}}
		}
		if e := c.validateTLS(); e != nil {
			t.Fatal(e)
		}
		j := job{dir: t.TempDir(), state: remoteState{Platform: "linux/amd64"}, req: rollout{Routes: []endpoint{{TLS: mode}}}}
		if e := j.plan(t.Context(), deployOptions{offline: true}); (e != nil) != (mode == "auto") {
			t.Fatal(mode, e)
		}
		j.stack.Services = map[string]runtimeService{"data": {Volumes: []string{"./data:/data"}}}
		if j.releasePlan(t.Context(), deployOptions{strategy: "blue-green"}) == nil {
			t.Fatal("stateful preview")
		}
	}
}

func TestSmallOCILayerReuse(t *testing.T) {
	dir := t.TempDir()
	pack := func(code string) artifact {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		for i, data := range []string{code, "unchanged dependency"} {
			if err := tw.WriteHeader(&tar.Header{Name: fmt.Sprintf("blobs/sha256/%x", sha256.Sum256([]byte(data))), Size: int64(len(data)), Mode: 0600}); err != nil {
				t.Fatal(i, err)
			}
			if _, err := io.WriteString(tw, data); err != nil {
				t.Fatal(err)
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		a, err := splitArchive(&b, "test", dir)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	a, b := pack("first"), pack("changed source")
	for _, x := range a.Chunks {
		if x.Size != int64(len("unchanged dependency")) {
			continue
		}
		for _, y := range b.Chunks {
			if x == y {
				return
			}
		}
	}
	t.Fatal("stable OCI dependency must be reusable independently of code")
}
