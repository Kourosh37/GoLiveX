package ci

import (
	"bytes"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/charmbracelet/x/term"
)

var sensitive = regexp.MustCompile(`(?i)(authorization|bearer[ :]|password|passwd|secret|token|api[_-]?key|private key|://[^/ ]+:[^/ ]+@|gh[pousr]_|github_pat_|AKIA[A-Z0-9]{16}|eyJ[A-Za-z0-9_-]+\.)`)

func redact(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
	lines := strings.Split(s, "\n")
	block := false
	for i, v := range lines {
		if strings.Contains(v, "BEGIN ") && strings.Contains(v, "PRIVATE KEY") {
			block = true
		}
		if block || sensitive.MatchString(v) {
			lines[i] = "[redacted]"
		}
		if strings.Contains(v, "END ") && strings.Contains(v, "PRIVATE KEY") {
			block = false
		}
	}
	return strings.Join(lines, "\n")
}

var console sync.Mutex

func printLine(s string) {
	console.Lock()
	defer console.Unlock()
	if term.IsTerminal(os.Stdout.Fd()) && os.Getenv("TERM") != "dumb" {
		fmt.Print("\r\033[2K")
	}
	fmt.Println(s)
}

type output struct {
	sync.Mutex
	log         bytes.Buffer
	verbose     bool
	prefix      string
	total, done int
	start       time.Time
	masks       []string
}

func (o *output) line(msg string) {
	o.Lock()
	defer o.Unlock()
	text := o.prefix + msg
	fmt.Fprintln(&o.log, text)
	printLine(text)
}
func (o *output) detail(name, s string, failed bool) {
	for _, value := range o.masks {
		s = strings.ReplaceAll(s, value, "[redacted]")
	}
	s = strings.TrimSpace(redact(s))
	if s == "" {
		return
	}
	o.Lock()
	defer o.Unlock()
	fmt.Fprintf(&o.log, "--- %s ---\n%s\n", name, s)
	if o.verbose || failed {
		if !o.verbose {
			lines := strings.Split(s, "\n")
			s = strings.Join(lines[max(0, len(lines)-18):], "\n")
			if len(s) > 4000 {
				s = "…" + s[len(s)-4000:]
			}
		}
		printLine(o.prefix + name + "\n" + s)
	}
}
func (o *output) finish(name string, start time.Time, err error) {
	o.Lock()
	o.done++
	n := o.done
	o.Unlock()
	mark := "✓"
	if err != nil {
		mark = "✗"
	}
	o.line(fmt.Sprintf("%s %s · %s [%d/%d]", mark, name, time.Since(start).Round(time.Millisecond), n, o.total))
}
func (o *output) spinner() func() {
	if !term.IsTerminal(os.Stdout.Fd()) || os.Getenv("TERM") == "dumb" || o.verbose {
		return func() {}
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(120 * time.Millisecond)
		defer ticker.Stop()
		frames := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
		for i := 0; ; i++ {
			select {
			case <-stop:
				console.Lock()
				fmt.Print("\r\033[2K")
				console.Unlock()
				return
			case <-ticker.C:
				o.Lock()
				n := o.done
				o.Unlock()
				k := n * 12 / o.total
				console.Lock()
				fmt.Printf("\r%c %s%s %d/%d · %s", frames[i%len(frames)], strings.Repeat("━", k), strings.Repeat("·", 12-k), n, o.total, time.Since(o.start).Round(time.Second))
				console.Unlock()
			}
		}
	}()
	return func() { close(stop); <-done }
}
