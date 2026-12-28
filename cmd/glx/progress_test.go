package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/creack/pty"
)

func TestDownloadMeter(t *testing.T) {
	for _, tc := range []struct {
		total int64
		want  string
	}{{2 << 20, "1.00 MiB / 2.00 MiB"}, {-1, "1.00 MiB / ?"}, {1 << 30, "1.00 MiB / 1.00 GiB"}} {
		m := downloadMeter{total: tc.total, received: 1 << 20}
		if m.sizes() != tc.want {
			t.Errorf("got %s, expected %s", m.sizes(), tc.want)
		}
	}
	if _, err := transfer(io.Discard, strings.NewReader("abc"), 4); err != io.ErrUnexpectedEOF {
		t.Fatal(err)
	}
}

func TestDockerLayerProgress(t *testing.T) {
	layers := layerProgress{}
	for _, tc := range []struct {
		line     string
		n, total int64
	}{
		{"0123456789ab: Downloading [======>  ]  1.049MB/7.089MB", 1049000, 7089000},
		{"123456789abc: Downloading [==>  ]  50kB/100kB", 1099000, 7189000},
		{"123456789abc: Download complete ", 1149000, 7189000},
		{"0123456789ab: Pull complete ", 7189000, 7189000},
		{"other log", 0, 0},
	} {
		if n, total := layers.update(tc.line); n != tc.n || total != tc.total {
			t.Fatalf("%s: %d / %d", tc.line, n, total)
		}
	}
}

func TestTransferTTY(t *testing.T) {
	master, tty, err := pty.Open()
	if err != nil {
		t.Skip(err)
	}
	defer master.Close()
	defer tty.Close()
	if err = pty.Setsize(tty, &pty.Winsize{Rows: 24, Cols: 90}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TERM", "xterm")
	t.Setenv("NO_COLOR", "1")
	dir := t.TempDir()
	t.Setenv("FLAG", filepath.Join(dir, "pulled"))
	t.Setenv("PATH", dir)
	script := `#!/bin/sh
if [ "$1" = pull ]; then
 test -t 1 || exit 1
 printf '0123456789ab: Downloading [====> ]  1.049MB/7.089MB\r0123456789ab: Download complete \r'
 : > "$FLAG"
elif [ -e "$FLAG" ]; then
 echo "linux/amd64 sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
else exit 1;fi
`
	if err = os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = resolveImage(t.Context(), tty, "Pulling", "example.test/image:v1", "linux/amd64", false, false); err != nil {
		t.Fatal(err)
	}
	tty.Close()
	b, _ := io.ReadAll(master)
	if !strings.Contains(string(b), "6.76 MiB / 6.76 MiB 100%") {
		t.Fatalf("missing completed transfer: %q", b)
	}
}
