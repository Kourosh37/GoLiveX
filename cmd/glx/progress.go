package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"
)

type downloadMeter struct {
	total, received int64
	last            time.Time
	width           int
}

func (m *downloadMeter) line() string {
	size := fmt.Sprintf("%.2f MiB", float64(m.received)/(1<<20))
	if m.total <= 0 {
		return "Downloaded " + size
	}
	percent := min(100, 100*m.received/m.total)
	if m.width < 44 {
		return fmt.Sprintf("%3d%%  %s", percent, size)
	}
	filled := int(percent / 5)
	return fmt.Sprintf("[%s%s] %3d%%  %.2f/%.2f MiB", strings.Repeat("━", filled), strings.Repeat("·", 20-filled), percent, float64(m.received)/(1<<20), float64(m.total)/(1<<20))
}

func (m *downloadMeter) Write(p []byte) (int, error) {
	m.received += int64(len(p))
	if m.width > 0 && time.Since(m.last) >= 100*time.Millisecond {
		fmt.Fprint(os.Stderr, "\r", m.line())
		m.last = time.Now()
	}
	return len(p), nil
}

func transfer(dst io.Writer, src io.Reader, total int64) (int64, error) {
	m := downloadMeter{total: total}
	if term.IsTerminal(os.Stderr.Fd()) && os.Getenv("TERM") != "dumb" {
		m.width, _, _ = term.GetSize(os.Stderr.Fd())
	}
	n, err := io.Copy(io.MultiWriter(dst, &m), src)
	if m.width > 0 {
		fmt.Fprint(os.Stderr, "\r")
	}
	fmt.Fprintln(os.Stderr, m.line())
	return n, err
}
