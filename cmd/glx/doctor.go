package main

import (
	"context"
	"fmt"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/term"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

var mint = lipgloss.AdaptiveColor{Light: "#006A60", Dark: "#62F3CF"}

type check struct {
	name string
	run  func() (string, error)
}

func probe(ctx context.Context, tool string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.WaitDelay = time.Second
	data, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	out := strings.TrimSpace(string(data))
	if err != nil {
		return out, err
	}
	return out, nil
}

const diagnostics = `set -e
uname -sm
df -Pk / | awk 'NR==2 {print $4 " KiB free on /"}'
docker --version
docker compose version
docker info --format 'Engine {{.ServerVersion}}'
`

func sshArgs(c config) []string {
	return []string{"-F", "none", "-T", "-o", "StrictHostKeyChecking=yes", "-o", "BatchMode=yes", "-o", "ForwardAgent=no", "-o", "ConnectTimeout=8", "-p", strconv.Itoa(c.Server.Port), "-l", c.Server.User, "--", c.Server.Host, diagnostics}
}

func doctor(ctx context.Context, file string, remote bool) error {
	c, configErr := load(file)
	if remote && configErr != nil {
		return configErr
	}
	tests := []check{{"Configuration", func() (string, error) {
		if configErr != nil {
			return "", configErr
		}
		return c.Name, nil
	}}}
	if remote {
		tests = append(tests, check{"SSH · " + c.Server.Host, func() (string, error) {
			out, err := probe(ctx, "ssh", sshArgs(c)...)
			if err != nil {
				return "", fmt.Errorf("%s (%w) — check known_hosts, SSH keys and Docker permissions", out, err)
			}
			return out, nil
		}})
	} else {
		tests = append(tests, check{"System", func() (string, error) { return runtime.GOOS + " / " + runtime.GOARCH, nil }},
			check{"Free disk", func() (string, error) {
				dir, err := filepath.Abs(filepath.Dir(file))
				if err != nil {
					return "", err
				}
				n, err := freeDisk(dir)
				return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30)), err
			}})
		for _, tool := range [][]string{{"Git", "git", "--version"}, {"SSH", "ssh", "-V"}, {"Docker CLI", "docker", "--version"}, {"Compose", "docker", "compose", "version"}} {
			tests = append(tests, check{tool[0], func() (string, error) {
				out, err := probe(ctx, tool[1], tool[2:]...)
				if err != nil {
					return "", fmt.Errorf("check %s installation (%w)", tool[0], err)
				}
				return out, nil
			}})
		}
		names := []string{}
		for name := range c.Projects {
			names = append(names, name)
		}
		sort.Strings(names)
		if configErr == nil {
			for _, name := range names {
				tests = append(tests, check{name, func() (string, error) {
					dir := c.Projects[name].Path
					if !filepath.IsAbs(dir) {
						dir = filepath.Join(filepath.Dir(file), dir)
					}
					info, err := os.Stat(dir)
					if err != nil {
						return "", err
					}
					if !info.IsDir() {
						return "", fmt.Errorf("projects.%s.path must be a directory", name)
					}
					return dir, nil
				}})
			}
		}
	}
	return report(ctx, tests)
}

func report(ctx context.Context, tests []check) error {
	start := time.Now()
	tty := term.IsTerminal(os.Stdout.Fd()) && os.Getenv("TERM") != "dumb"
	accent := lipgloss.NewStyle().Bold(true).Foreground(mint)
	fmt.Println(accent.Render("GoLiveX · Diagnostics"))
	failed := 0
	for i, test := range tests {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		clear := func() {}
		if tty {
			done := make(chan struct{})
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				tick := time.NewTicker(90 * time.Millisecond)
				defer tick.Stop()
				frames := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
				for j := 0; ; j++ {
					fmt.Printf("\r%c [%s%s] %d/%d", frames[j%len(frames)], strings.Repeat("━", 10*i/len(tests)), strings.Repeat("·", 10-10*i/len(tests)), i+1, len(tests))
					select {
					case <-done:
						return
					case <-tick.C:
					}
				}
			}()
			clear = func() { close(done); <-stopped; fmt.Print("\r\033[2K") }
		}
		out, err := test.run()
		clear()
		mark := accent.Render("✓")
		if err != nil {
			failed++
			out = err.Error()
			mark = "✗"
		}
		out = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, out)
		fmt.Printf("%s %s · %s\n", mark, test.name, out)
	}
	fmt.Printf("%d/%d passed · %s\n", len(tests)-failed, len(tests), time.Since(start).Round(time.Millisecond))
	if failed != 0 {
		return fmt.Errorf("%d checks failed", failed)
	}
	return nil
}
