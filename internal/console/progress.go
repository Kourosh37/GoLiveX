// Package console draws live status on interactive terminals only.
package console

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
)

func Interactive(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && os.Getenv("TERM") != "dumb" && term.IsTerminal(f.Fd())
}

func Color(w io.Writer, code, text string) string {
	if _, off := os.LookupEnv("NO_COLOR"); off || !Interactive(w) {
		return text
	}
	return "\033[" + code + "m" + text + "\033[0m"
}

// Only one foreground job owns the terminal, even during parallel deployments.
var owner sync.Mutex

type Progress struct {
	mu             sync.Mutex
	label          string
	current, total int64
	stop           chan bool
	done           chan struct{}
	sizes          string
	once           sync.Once
}

func Start(w io.Writer, label string) *Progress {
	if !Interactive(w) || !owner.TryLock() {
		return nil
	}
	f := w.(*os.File)
	p := &Progress{label: label, stop: make(chan bool), done: make(chan struct{})}
	go p.run(f)
	return p
}
func (p *Progress) Set(label string, current, total int64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.label, p.current, p.total, p.sizes = label, current, total, ""
	p.mu.Unlock()
}
func (p *Progress) Bytes(label, sizes string, n, total int64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.label, p.sizes, p.current, p.total = label, sizes, n, total
	p.mu.Unlock()
}
func (p *Progress) Close() { p.Finish(false) }
func (p *Progress) Finish(success bool) {
	if p == nil {
		return
	}
	p.once.Do(func() { p.stop <- success; <-p.done; owner.Unlock() })
}

func (p *Progress) run(f *os.File) {
	defer close(p.done)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	start := time.Now()
	drawn := false
	for i := 0; ; i++ {
		finished, success := false, false
		select {
		case success = <-p.stop:
			finished = true
		case <-ticker.C:
		}
		width, _, err := term.GetSize(f.Fd())
		p.mu.Lock()
		label, sizes, n, total := p.label, p.sizes, p.current, p.total
		p.mu.Unlock()
		complete := finished && success && (drawn || sizes != "") && (sizes == "" || n == total)
		if finished && !complete {
			if drawn {
				fmt.Fprint(f, "\r\033[2K")
			}
			return
		}
		if err != nil || width < 8 {
			if finished {
				return
			}
			continue
		}
		_, plain := os.LookupEnv("NO_COLOR")
		fmt.Fprint(f, "\r\033[2K", render(label, sizes, n, total, width-1, i, time.Since(start), !plain, complete))
		if finished {
			fmt.Fprintln(f)
			return
		}
		drawn = true
	}
}
func frame(label string, n, total int64, width, i int, elapsed time.Duration, color bool) string {
	return render(label, "", n, total, width, i, elapsed, color, false)
}
func render(label, sizes string, n, total int64, width, i int, elapsed time.Duration, color, complete bool) string {
	label = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, ansi.Strip(label))
	spin := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
	prefix := string(spin[i%len(spin)]) + " "
	if complete {
		prefix = "✓ "
		n, total = 1, 1
	}
	tail := fmt.Sprintf(" %ds", int(elapsed.Seconds()))
	size := min(22, width/4)
	bar := ""
	if total > 0 {
		ratio := min(1.0, max(0.0, float64(n)/float64(total)))
		full := int(ratio * float64(size))
		bar = strings.Repeat("━", full) + strings.Repeat("─", size-full)
		tail = fmt.Sprintf(" %3d%%", int(ratio*100))
	} else if size >= 4 {
		pos := i % (2 * (size - 3))
		if pos > size-3 {
			pos = 2*(size-3) - pos
		}
		bar = strings.Repeat("─", pos) + "━━━" + strings.Repeat("─", size-3-pos)
	}
	if sizes != "" {
		tail = " " + sizes + tail
		sizeLimit := width - ansi.StringWidth(prefix+tail) - 10
		if sizeLimit < 4 {
			bar = ""
		} else if len([]rune(bar)) > sizeLimit {
			full := int(float64(sizeLimit) * float64(n) / float64(max(total, 1)))
			full = min(sizeLimit, max(0, full))
			bar = strings.Repeat("━", full) + strings.Repeat("─", sizeLimit-full)
		}
		if ansi.StringWidth(prefix+tail) > width {
			tail = " " + sizes
		}
		if ansi.StringWidth(prefix+tail) > width {
			return ansi.Truncate(prefix+sizes, width, "…")
		}
	}
	if width < 36 || bar == "" {
		bar = ""
	} else {
		bar = " " + bar
	}
	label = ansi.Truncate(label, max(0, width-ansi.StringWidth(prefix+bar+tail)), "…")
	if color {
		return "\033[96m" + prefix + "\033[0m" + label + "\033[36m" + bar + "\033[1;92m" + tail + "\033[0m"
	}
	return prefix + label + bar + tail
}
