package console

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func TestProgress(t *testing.T) {
	for _, width := range []int{8, 20, 36, 64, 100} {
		for _, total := range []int64{0, 100} {
			for i := range 50 {
				label := "Sending · فارسی 🚀\n\033[31m" + strings.Repeat("x", 100)
				plain := frame(label, 50, total, width, i, time.Second, false)
				color := frame(label, 50, total, width, i, time.Second, true)
				if ansi.StringWidth(plain) > width || strings.ContainsAny(plain, "\r\n\033") || ansi.Strip(color) != plain {
					t.Fatal(width, plain)
				}
				if total > 0 && !strings.Contains(plain, "50%") {
					t.Fatal(plain)
				}
			}
		}
	}
	var b bytes.Buffer
	m := Start(&b, "must not animate")
	m.Set("no", 1, 2)
	m.Close()
	if m != nil || b.Len() != 0 {
		t.Fatal(b.String())
	}
}
