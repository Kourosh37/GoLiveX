//go:build unix

package ci

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSnapshotPermissions(t *testing.T) {
	// Change the process-wide umask only in a dedicated child.
	if os.Getenv("GLX_TEST_PRIVATE_MASK") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestSnapshotPermissions$")
		cmd.Env = append(os.Environ(), "GLX_TEST_PRIVATE_MASK=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}
	defer syscall.Umask(syscall.Umask(0077))
	for _, mode := range []os.FileMode{0600, 0664, 0755} {
		dir := t.TempDir()
		if err := copyInput(strings.NewReader("input"), io.Discard, dir, "input", mode); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(filepath.Join(dir, "input"))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != mode {
			t.Fatalf("got %o, want %o", st.Mode().Perm(), mode)
		}
	}
}
