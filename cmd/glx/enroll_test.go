package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBootstrapKey(t *testing.T) {
	if _, e := exec.LookPath("ssh-keygen"); e != nil {
		t.Skip("requires OpenSSH")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, ".ssh", "pair", "id_ed25519")
	key, fresh, e := bootstrapKey(t.Context(), path)
	if e != nil || !fresh || !strings.HasPrefix(key, "ssh-ed25519 ") {
		t.Fatal(e)
	}
	again, fresh, e := bootstrapKey(t.Context(), path)
	if e != nil || fresh || again != key {
		t.Fatal(e)
	}
	if e = os.WriteFile(path+".pub", []byte("invalid"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, _, e = bootstrapKey(t.Context(), path); e == nil {
		t.Fatal("mismatched public file")
	}
	if data, _ := os.ReadFile(path + ".pub"); string(data) != "invalid" {
		t.Fatal("overwritten")
	}
}

func TestBootstrapSequence(t *testing.T) {
	if _, e := exec.LookPath("ssh-keygen"); e != nil {
		t.Skip("requires OpenSSH")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	script := `#!/bin/sh
case "$*" in
*StrictHostKeyChecking=ask*PreferredAuthentications=password*)
 test "$SSH_ASKPASS_REQUIRE" = never || exit 1
 grep '^ssh-ed25519 .* golivex$' >/dev/null || exit 1
 echo install >>"$HOME/trace"
 echo GLX_KEY_ADDED ;;
*PreferredAuthentications=publickey*StrictHostKeyChecking=yes*BatchMode=yes*)
 echo verify >>"$HOME/trace"
 test -z "$FAIL_VERIFY" || exit 1
 echo GLX_KEY_OK ;;
*) exit 1;;
esac`
	if e := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0700); e != nil {
		t.Fatal(e)
	}
	var c config
	c.Server.Host = "test.invalid"
	c.Server.User = "deploy"
	c.Server.Port = 2222
	c.Server.Identity = bootstrapIdentity(c)
	var out bytes.Buffer
	for range 2 {
		if e := bootstrapSSH(t.Context(), c, "golivex.yaml", &out); e != nil {
			t.Fatal(e, out.String())
		}
	}
	if trace, _ := os.ReadFile(filepath.Join(dir, "trace")); string(trace) != "install\nverify\nverify\n" {
		t.Fatal(string(trace))
	}
	t.Setenv("FAIL_VERIFY", "1")
	if e := bootstrapSSH(t.Context(), c, "golivex.yaml", &out); e == nil {
		t.Fatal("unverified connection")
	}
}
