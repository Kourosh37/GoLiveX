package main

import (
	"fmt"
	"io"
	"os"

	"github.com/Kourosh37/GoLiveX/internal/console"
)

func transferSize(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	if n < 1<<20 {
		return fmt.Sprintf("%.1f KiB", float64(n)/1024)
	}
	if n >= 1<<30 {
		return fmt.Sprintf("%.2f GiB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%.2f MiB", float64(n)/(1<<20))
}

type downloadMeter struct {
	meter           *console.Progress
	total, received int64
}

func (m *downloadMeter) sizes() string {
	if m.total <= 0 {
		return transferSize(m.received) + " / ?"
	}
	return transferSize(m.received) + " / " + transferSize(m.total)
}

func (m *downloadMeter) Write(p []byte) (int, error) {
	m.received += int64(len(p))
	m.meter.Bytes("Downloading", m.sizes(), m.received, m.total)
	return len(p), nil
}

func (m *downloadMeter) finish(success bool) {
	if success && m.total <= 0 {
		m.total = m.received
		m.meter.Bytes("Downloading", m.sizes(), m.received, m.total)
	}
	complete := success && m.received > 0 && m.received == m.total
	m.meter.Finish(complete)
	if complete && m.meter == nil {
		fmt.Fprintln(os.Stderr, "Downloaded · "+m.sizes())
	}
}

func transfer(dst io.Writer, src io.Reader, total int64) (int64, error) {
	m := downloadMeter{total: total, meter: console.Start(os.Stderr, "Downloading")}
	n, err := io.Copy(io.MultiWriter(dst, &m), src)
	if err == nil && total > 0 && n != total {
		err = io.ErrUnexpectedEOF
	}
	m.finish(err == nil)
	return n, err
}
