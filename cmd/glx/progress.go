package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Kourosh37/GoLiveX/internal/console"
)

func transferSize(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	if n < 1<<20 {
		return fmt.Sprintf("%.1f KiB", float64(n)/1024)
	}
	return fmt.Sprintf("%.2f MiB", float64(n)/(1<<20))
}

type downloadMeter struct {
	meter           *console.Progress
	total, received int64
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
	m.meter.Set(fmt.Sprintf("Downloading · %.1f MiB", float64(m.received)/(1<<20)), m.received, m.total)
	return len(p), nil
}

func transfer(dst io.Writer, src io.Reader, total int64) (int64, error) {
	m := downloadMeter{total: total, meter: console.Start(os.Stderr, "Downloading")}
	n, err := io.Copy(io.MultiWriter(dst, &m), src)
	m.meter.Finish(err == nil && (total <= 0 || n == total))
	if err == nil {
		fmt.Fprintln(os.Stderr, m.line())
	}
	return n, err
}
