package main

import (
	"strings"
	"testing"
)

func TestDownloadMeter(t *testing.T) {
	for _, tc := range []struct {
		total int64
		width int
		want  string
	}{
		{2 << 20, 80, "50%  1.00/2.00 MiB"}, {-1, 80, "Downloaded 1.00 MiB"}, {1 << 20, 30, "100%  1.00 MiB"},
	} {
		m := downloadMeter{total: tc.total, width: tc.width, received: 1 << 20}
		if !strings.Contains(m.line(), tc.want) {
			t.Errorf("got %s, expected %s", m.line(), tc.want)
		}
	}
}
