package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"
)

var dashboardTabs = []string{"Host", "Services", "Metrics", "Logs", "Releases", "Alerts", "Actions"}
var dashboardActions = []struct {
	title  string
	args   []string
	writes bool
}{
	{"Preview deployment", []string{"deploy", "%", "--dry-run"}, false},
	{"Deploy project", []string{"deploy", "%"}, true},
	{"Start services", []string{"service", "start", "%"}, true},
	{"Restart services", []string{"service", "restart", "%"}, true},
	{"Stop services", []string{"service", "stop", "%"}, true},
	{"Preview rollback", []string{"rollback", "%", "--dry-run"}, false},
	{"Roll back project", []string{"rollback", "%"}, true},
	{"Back up project", []string{"backup", "%"}, true},
	{"GoLiveX Hub · browse, search, install and prepare packs", []string{"app", "browse"}, true},
}

type dashTarget struct {
	alias, path string
	cfg         config
	projects    []string
}
type dashTick struct{}
type dashResult struct {
	seq   int
	lines []string
	err   error
}
type dashDone struct{ err error }
type dashboard struct {
	ctx                                                    context.Context
	targets                                                []dashTarget
	host, project, tab, choice, offset, width, height, seq int
	interval                                               time.Duration
	lines                                                  []string
	note, updated                                          string
	paused, busy, confirm, readonly                        bool
	cancel                                                 context.CancelFunc
}

func dashboardCommand(ctx context.Context, file *string) *cobra.Command {
	cmd := command("dashboard", "Explore hosts, projects, logs and operations in the terminal", "dashboard --read-only", nil)
	cmd.Aliases = []string{"tui"}
	var interval time.Duration
	var readonly bool
	cmd.Flags().DurationVar(&interval, "interval", 5*time.Second, "Refresh interval (2s–5m)")
	cmd.Flags().BoolVar(&readonly, "read-only", false, "Disable the operations menu")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if interval < 2*time.Second || interval > 5*time.Minute {
			return errors.New("choose --interval between 2s and 5m")
		}
		if !term.IsTerminal(os.Stdin.Fd()) || !term.IsTerminal(os.Stdout.Fd()) {
			return errors.New("dashboard needs an interactive terminal. Use glx server overview --json for scripts")
		}
		targets, err := dashboardTargets(*file)
		if err != nil {
			return err
		}
		run, cancel := context.WithCancel(ctx)
		defer cancel()
		model := &dashboard{ctx: run, targets: targets, interval: interval, readonly: readonly, width: 80, height: 24}
		_, err = tea.NewProgram(model, tea.WithContext(run), tea.WithAltScreen()).Run()
		return err
	}
	return cmd
}

func dashboardTargets(file string) ([]dashTarget, error) {
	g := fleetFor(file)
	names, e := g.names()
	if e != nil {
		return nil, e
	}
	if _, err := os.Stat(g.base); err == nil {
		names = append(names, "default")
	}
	current, e := filepath.Abs(file)
	if e != nil {
		return nil, e
	}
	cfg, e := load(file)
	if e != nil {
		return nil, e
	}
	targets := []dashTarget{{cfg.Name, file, cfg, slices.Sorted(maps.Keys(cfg.Projects))}}
	for _, name := range names {
		c, p, e := g.profile(name)
		absolute, _ := filepath.Abs(p)
		if absolute == current {
			targets[0].alias = name
			continue
		}
		if e == nil {
			targets = append(targets, dashTarget{name, p, c, slices.Sorted(maps.Keys(c.Projects))})
		}
	}
	return targets, nil
}

func (m *dashboard) tick() tea.Cmd {
	return tea.Tick(m.interval, func(time.Time) tea.Msg { return dashTick{} })
}
func (m *dashboard) Init() tea.Cmd { return tea.Batch(m.tick(), m.refresh()) }
func (m *dashboard) selectTarget() (dashTarget, string) {
	t := m.targets[m.host]
	return t, t.projects[m.project]
}
func (m *dashboard) refresh() tea.Cmd {
	if m.cancel != nil {
		m.cancel()
	}
	m.seq++
	m.busy = m.tab != 6
	if !m.busy {
		return nil
	}
	ctx, cancel := context.WithTimeout(m.ctx, 30*time.Second)
	m.cancel = cancel
	t, name := m.selectTarget()
	seq, tab := m.seq, m.tab
	return func() tea.Msg {
		defer cancel()
		lines, err := dashboardRead(ctx, t, name, tab)
		return dashResult{seq, lines, err}
	}
}

func dashboardRead(ctx context.Context, t dashTarget, name string, tab int) ([]string, error) {
	c := t.cfg
	s, e := connect(c, t.path)
	if e != nil {
		return nil, e
	}
	r := rollout{Root: c.Projects[name].Remote}
	switch tab {
	case 0:
		st, e := s.call(ctx, "dashboard", rollout{Roots: makeRequest(c, "").Dirs}, nil)
		if e != nil {
			return nil, e
		}
		lines := []string{fmt.Sprintf("CPU  %.1f%%  ·  %d cores", st.Busy, st.CPUs), fmt.Sprintf("RAM  %d / %d MiB available", st.Memory>>20, st.RAM>>20), fmt.Sprintf("Disk %.1f / %.1f GiB free", float64(st.Free)/(1<<30), float64(st.Disk)/(1<<30)), "", "Last recorded release by directory"}
		return append(lines, st.Report...), nil
	case 1, 2, 3:
		op := operation{Action: []string{"status", "monitor", "logs"}[tab-1], Project: name, Tail: 100}
		var output dashBuffer
		_, e := (&opOptions{}).perform(ctx, c, s, op, dialogue{bufio.NewReader(strings.NewReader("")), &output}, &output)
		return strings.Split(strings.TrimSpace(output.String()), "\n"), e
	case 4:
		st, e := s.call(ctx, "history", r, nil)
		var lines []string
		for _, rec := range st.Records {
			lines = append(lines, fmt.Sprintf("%s  %s  %s  %.12s", time.Unix(rec.Created, 0).UTC().Format("2006-01-02 15:04Z"), rec.Status, rec.Release, rec.Commit))
		}
		return lines, e
	case 5:
		var result observationResult
		e := runObservation(ctx, nil, c, t.path, observation{Action: "alerts", Since: 86400, Limit: 100}, "", false, &result)
		return result.report, e
	}
	return nil, nil
}

// Retain only the newest output. A noisy service must not grow the dashboard indefinitely.
type dashBuffer struct{ bytes.Buffer }

func (b *dashBuffer) Write(p []byte) (int, error) {
	const limit = 128 << 10
	n := len(p)
	if n >= limit {
		b.Reset()
		p = p[n-limit:]
	}
	if excess := b.Len() + len(p) - limit; excess > 0 {
		b.Next(excess)
	}
	b.Buffer.Write(p)
	return n, nil
}
func (b *dashBuffer) WriteString(s string) (int, error) { return b.Write([]byte(s)) }

func (m *dashboard) action() tea.Cmd {
	t, name := m.selectTarget()
	c, err := load(t.path)
	if err != nil || fingerprint(c) != fingerprint(t.cfg) {
		m.note = "Workspace changed. Reopen dashboard to review the new target."
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		m.note = err.Error()
		return nil
	}
	args := []string{"-c", t.path}
	for _, a := range dashboardActions[m.choice].args {
		if a == "%" {
			a = name
		}
		args = append(args, a)
	}
	return tea.ExecProcess(exec.CommandContext(m.ctx, exe, args...), func(err error) tea.Msg { return dashDone{err} })
}

func (m *dashboard) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = v.Width
		m.height = v.Height
	case dashTick:
		if !m.busy && !m.paused && m.tab != 6 {
			return m, tea.Batch(m.tick(), m.refresh())
		}
		return m, m.tick()
	case dashResult:
		if v.seq != m.seq {
			return m, nil
		}
		m.busy = false
		if v.err != nil {
			m.note = "Refresh failed · " + v.err.Error()
			return m, nil
		}
		m.lines = v.lines
		m.updated = time.Now().Format("15:04:05")
		m.note = ""
	case dashDone:
		if v.err == nil && dashboardActions[m.choice].args[0] == "app" {
			t, _ := m.selectTarget()
			if c, e := load(t.path); e == nil {
				t.cfg = c
				t.projects = slices.Sorted(maps.Keys(c.Projects))
				m.targets[m.host] = t
				m.project = 0
			}
		}
		m.note = "Command finished · " + dashboardActions[m.choice].title
		if v.err != nil {
			m.note = "Command stopped · " + v.err.Error()
		}
	case tea.KeyMsg:
		key := v.String()
		if key == "ctrl+c" || key == "q" {
			if m.cancel != nil {
				m.cancel()
			}
			return m, tea.Quit
		}
		if m.confirm {
			m.confirm = false
			if key == "y" && !v.Paste && m.canConfirm() {
				return m, m.action()
			}
			return m, nil
		}
		if key == "r" {
			return m, m.refresh()
		}
		if key == " " {
			m.paused = !m.paused
			return m, nil
		}
		panels := len(dashboardTabs)
		if m.readonly {
			panels--
		}
		switch key {
		case "tab", "right":
			m.tab = (m.tab + 1) % panels
		case "shift+tab", "left":
			m.tab = (m.tab + panels - 1) % panels
		case "1", "2", "3", "4", "5", "6", "7":
			i := int(key[0] - '1')
			if i >= panels {
				return m, nil
			}
			m.tab = i
		case "[", "]":
			step := 1
			if key == "[" {
				step = -1
			}
			m.host = (m.host + len(m.targets) + step) % len(m.targets)
			m.project = 0
		case "j", "k":
			step := 1
			if key == "k" {
				step = -1
			}
			n := len(m.targets[m.host].projects)
			m.project = (m.project + n + step) % n
		case "up", "down", "pgup", "pgdown":
			step := 1
			if strings.HasPrefix(key, "pg") {
				step = max(1, m.height-10)
			}
			if key == "up" || key == "pgup" {
				step = -step
			}
			if m.tab == 6 {
				m.choice = max(0, min(len(dashboardActions)-1, m.choice+step))
			} else {
				if m.tab == 3 {
					step = -step
				}
				m.offset = max(0, min(max(0, len(m.lines)-max(1, m.height-9)), m.offset+step))
			}
			return m, nil
		case "enter":
			if m.tab == 6 && !m.readonly {
				if dashboardActions[m.choice].writes {
					if !m.canConfirm() {
						m.note = "Widen the terminal to review this action"
						return m, nil
					}
					m.confirm = true
					return m, nil
				}
				return m, m.action()
			}
			return m, nil
		default:
			return m, nil
		}
		m.lines = nil
		m.updated = ""
		m.note = ""
		m.offset = 0
		m.choice = 0
		return m, m.refresh()
	}
	return m, nil
}

func dashText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			return -1
		}
		return r
	}, ansi.Strip(s))
}
func (m *dashboard) prompt() string {
	t, name := m.selectTarget()
	return fmt.Sprintf("y confirm · %s · %s on %s@%s:%d", dashboardActions[m.choice].title, name, t.cfg.Server.User, t.cfg.Server.Host, t.cfg.Server.Port)
}
func (m *dashboard) canConfirm() bool {
	return !m.readonly && m.tab == 6 && m.height >= 12 && ansi.StringWidth(m.prompt()) < m.width
}

func (m *dashboard) View() string {
	if m.width < 44 || m.height < 12 {
		return "GoLiveX · resize to 44×12 or larger · q quit"
	}
	t, name := m.selectTarget()
	accent := lipgloss.NewStyle().Foreground(lipgloss.Color("43")).Bold(true)
	muted := lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	warn := lipgloss.NewStyle().Foreground(lipgloss.Color("214")).Bold(true)
	clip := func(s string) string { return ansi.Truncate(s, m.width-1, "…") }
	state := "live"
	if strings.HasPrefix(m.note, "Refresh failed") {
		state = "stale"
	} else if m.paused {
		state = "paused"
	} else if m.busy {
		state = "loading"
	} else if m.tab == 6 {
		state = "actions"
	}
	rows := []string{clip(accent.Render("GoLiveX") + "  " + version + "   " + state + "  " + m.updated),
		clip(fmt.Sprintf("[%d/%d] %s  ·  %s@%s:%d  ·  %s", m.host+1, len(m.targets), t.alias, t.cfg.Server.User, t.cfg.Server.Host, t.cfg.Server.Port, t.cfg.Environment)),
		clip(fmt.Sprintf("[%d/%d] %s  ·  %s", m.project+1, len(t.projects), name, t.cfg.Projects[name].Remote))}
	var tabs []string
	for i, title := range dashboardTabs {
		if i == 6 && m.readonly {
			break
		}
		label := fmt.Sprintf("%d %s", i+1, title)
		if i == m.tab {
			label = accent.Render("[" + label + "]")
		} else {
			label = muted.Render(label)
		}
		tabs = append(tabs, label)
	}
	nav := strings.Join(tabs, "  ")
	if ansi.StringWidth(nav) >= m.width {
		nav = fmt.Sprintf("← %d / %d  %s →", m.tab+1, len(tabs), dashboardTabs[m.tab])
	}
	rows = append(rows, clip(nav), muted.Render(strings.Repeat("─", m.width-1)))
	lines := m.lines
	if m.tab == 6 {
		lines = nil
		for i, a := range dashboardActions {
			prefix := "  "
			if i == m.choice {
				prefix = "› "
			}
			lines = append(lines, prefix+a.title)
		}
	}
	if len(lines) == 0 {
		lines = []string{"No results yet"}
	}
	size := m.height - 9
	start := min(m.offset, max(0, len(lines)-size))
	if m.tab == 3 {
		start = max(0, len(lines)-size-start)
	}
	if m.tab == 6 {
		start = max(0, m.choice-size+1)
	}
	for i := range size {
		line := ""
		if start+i < len(lines) {
			line = clip(dashText(lines[start+i]))
			if m.tab == 6 && start+i == m.choice {
				line = accent.Render(line)
			}
		}
		rows = append(rows, line)
	}
	note := m.note
	if m.confirm {
		note = m.prompt()
	}
	if note == "" && m.tab == 6 {
		note = "↑↓ select   Enter run   CLI approval checks still apply"
	}
	rows = append(rows, warn.Render(clip(dashText(note))), clip("[ ] host   j/k project   ← → tabs   ↑↓ scroll"), clip("r refresh   Space pause   q quit"))
	return strings.Join(rows, "\n")
}
