package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

var errDeclined = errors.New("not approved, stopped")

type dialogue struct {
	in  *bufio.Reader
	out io.Writer
}

func prompts(c *cobra.Command) dialogue {
	return dialogue{bufio.NewReader(c.InOrStdin()), c.OutOrStdout()}
}
func (d dialogue) approve(ctx context.Context, question string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	fmt.Fprintf(d.out, "%s [y/N] ", question)
	answer := make(chan bool, 1)
	go func() {
		s, e := d.in.ReadString('\n')
		s = strings.ToLower(strings.TrimSpace(s))
		answer <- e == nil && (s == "y" || s == "yes" || s == "بله")
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case ok := <-answer:
		if !ok {
			return errDeclined
		}
		return nil
	}
}

type toolsNeeded struct{ docker, compose, buildx, git, ssh bool }

func (t toolsNeeded) names() []string {
	var a []string
	for _, v := range []struct {
		missing bool
		name    string
	}{
		{t.docker, "Docker CLI and Engine"}, {t.compose, "Docker Compose v2 plugin"}, {t.buildx, "Buildx plugin"}, {t.git, "Git"}, {t.ssh, "OpenSSH client"},
	} {
		if v.missing {
			a = append(a, v.name)
		}
	}
	return a
}
func missingTools(ctx context.Context, need toolsNeeded) toolsNeeded {
	fails := func(name string, args ...string) bool { _, err := probe(ctx, name, args...); return err != nil }
	if need == (toolsNeeded{ssh: true}) {
		_, err := exec.LookPath("ssh-keygen")
		return toolsNeeded{ssh: err != nil || fails("ssh", "-V")}
	}
	absent := fails("docker", "--version")
	t := toolsNeeded{docker: absent, compose: absent && need.compose, buildx: absent && need.buildx, git: need.git && fails("git", "--version"), ssh: need.ssh && fails("ssh", "-V")}
	if !absent {
		if need.compose {
			version, e := probe(ctx, "docker", "compose", "version", "--short")
			t.compose = e != nil || strings.HasPrefix(strings.TrimPrefix(version, "v"), "1.")
		}
		t.buildx = need.buildx && fails("docker", "buildx", "version")
		if runtime.GOOS == "linux" && os.Getenv("DOCKER_CONTEXT") == "" && os.Getenv("DOCKER_HOST") == "" {
			if endpoint, e := dockerOutput(ctx, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}"); e == nil && endpoint == "unix:///var/run/docker.sock" {
				if _, e = os.Stat("/var/run/docker.sock"); os.IsNotExist(e) {
					if _, e = exec.LookPath("dockerd"); e != nil {
						t.docker = true
					}
				}
			}
		}
	}
	return t
}

type installStep struct {
	args  []string
	admin bool
}

func installPlan(system, flavor string, t toolsNeeded) ([]installStep, error) {
	var steps []installStep
	add := func(admin bool, args ...string) { steps = append(steps, installStep{args, admin}) }
	desktop := t.docker || t.compose || t.buildx
	switch system {
	case "linux":
		var manager []string
		docker, compose, buildx, ssh := "docker.io", "docker-compose-v2", "docker-buildx", "openssh-client"
		switch flavor {
		case "ubuntu", "debian", "linuxmint", "pop", "docker-ce":
			manager = []string{"apt-get", "--no-remove", "--yes", "-o", "Dpkg::Progress-Fancy=1", "install"}
			if flavor == "debian" {
				compose = "docker-compose"
			}
			if flavor == "docker-ce" {
				docker = "docker-ce"
				compose = "docker-compose-plugin"
				buildx = "docker-buildx-plugin"
			}
		case "fedora":
			manager = []string{"dnf", "install"}
			docker = "moby-engine"
			compose = "docker-compose"
			ssh = "openssh-clients"
		case "arch", "manjaro":
			manager = []string{"pacman", "-S", "--needed"}
			docker = "docker"
			compose = "docker-compose"
			ssh = "openssh"
		default:
			return nil, fmt.Errorf("automatic installation is unavailable on %s; install %s with your system package manager and retry", flavor, strings.Join(t.names(), ", "))
		}
		for _, p := range []struct {
			needed bool
			pkg    string
		}{{t.docker, docker}, {t.compose, compose}, {t.buildx, buildx}, {t.git, "git"}, {t.ssh, ssh}} {
			if p.needed {
				manager = append(manager, p.pkg)
			}
		}
		add(true, manager...)
	case "darwin":
		if desktop {
			add(false, "brew", "install", "--cask", "docker-desktop")
		}
		if t.git {
			add(false, "brew", "install", "git")
		}
		if t.ssh {
			add(false, "brew", "install", "openssh")
		}
	case "windows":
		if desktop {
			add(false, "winget", "install", "--exact", "--id", "Docker.DockerDesktop", "--source", "winget", "--interactive")
		}
		if t.git {
			add(false, "winget", "install", "--exact", "--id", "Git.Git", "--source", "winget", "--interactive")
		}
		if t.ssh {
			add(false, "powershell.exe", "-NoProfile", "-Command", "Add-WindowsCapability -Online -Name OpenSSH.Client~~~~0.0.1.0")
		}
	default:
		return nil, errors.New("automatic installation is not supported on this OS")
	}
	return steps, nil
}

func distro(ctx context.Context) string {
	data, _ := os.ReadFile("/etc/os-release")
	flavor := "unknown Linux"
	for _, s := range strings.Split(string(data), "\n") {
		if val, ok := strings.CutPrefix(s, "ID="); ok {
			flavor = strings.Trim(val, "\"'")
		}
	}
	if flavor == "ubuntu" || flavor == "debian" {
		if out, e := probe(ctx, "dpkg-query", "-W", "-f=${Status}", "docker-ce-cli"); e == nil && strings.Contains(out, "install ok installed") {
			return "docker-ce"
		}
	}
	return flavor
}

// APT's print-uris mode resolves transitive packages using existing indexes.
// Do not display repository URLs, which can include private credentials.
func aptSummary(out string) (string, error) {
	var b strings.Builder
	var size int64
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "'") {
			fields := strings.Fields(line)
			if len(fields) < 3 {
				return "", errors.New("incomplete download estimate")
			}
			n, e := strconv.ParseInt(fields[2], 10, 64)
			if e != nil || n < 0 {
				return "", errors.New("invalid package size")
			}
			size += n
			fmt.Fprintf(&b, "  %s · %d bytes\n", fields[1], n)
		} else if strings.Contains(line, "disk space") || strings.Contains(line, "upgraded,") || strings.HasPrefix(line, "Need to get") {
			fmt.Fprintln(&b, line)
		}
	}
	if b.Len() == 0 {
		return "", errors.New("package plan unavailable")
	}
	fmt.Fprintf(&b, "Estimated download from current APT indexes · %d bytes (%.2f MiB)\n", size, float64(size)/(1<<20))
	return b.String(), nil
}
func aptPreview(ctx context.Context, args []string) (string, error) {
	cmd := exec.CommandContext(ctx, "apt-get", append([]string{"-o", "Debug::NoLocking=1", "--print-uris"}, args[1:]...)...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	data, e := cmd.Output()
	if e != nil {
		return "", errors.New("APT cannot resolve these packages without removals. Check configured repositories, package compatibility and indexes")
	}
	return aptSummary(string(data))
}
func systemRun(ctx context.Context, out io.Writer, step installStep) error {
	args := step.args
	if step.admin && os.Geteuid() != 0 {
		args = append([]string{"sudo", "--"}, args...)
	}
	fmt.Fprintln(out, "›", strings.Join(args, " "))
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.WaitDelay = 3 * time.Second
	if e := cmd.Run(); e != nil {
		return fmt.Errorf("%s failed (%w). Some system changes may remain; review the output above", args[0], e)
	}
	return nil
}
func (d dialogue) install(ctx context.Context, steps []installStep, run func(context.Context, io.Writer, installStep) error) error {
	var approved string
	fmt.Fprintln(d.out, "System installation plan · packages and dependencies remain after verification. Administrator approval may be requested.")
	for _, step := range steps {
		fmt.Fprintln(d.out, "  ", strings.Join(step.args, " "))
		if step.args[0] == "apt-get" {
			summary, e := aptPreview(ctx, step.args)
			if e != nil {
				fmt.Fprintln(d.out, e)
				fmt.Fprintln(d.out, "Refreshing APT indexes contacts configured repositories and updates the system package cache. Download size unknown until the refresh starts.")
				if e = d.approve(ctx, "Refresh package indexes and retry the estimate?"); e != nil {
					return e
				}
				if e = run(ctx, d.out, installStep{[]string{"apt-get", "update"}, true}); e != nil {
					return e
				}
				summary, e = aptPreview(ctx, step.args)
				if e != nil {
					return e
				}
			}
			approved = summary
			fmt.Fprint(d.out, summary)
		} else {
			fmt.Fprintln(d.out, "  Download and disk totals unavailable in advance. Follow native installer progress below.")
		}
	}
	fmt.Fprintln(d.out, "Package managers may upgrade dependencies, run system hooks and change PATH. Interruptions can leave a partial installation.")
	if e := d.approve(ctx, "Install these system prerequisites now?"); e != nil {
		return e
	}
	for _, step := range steps {
		if step.args[0] == "apt-get" {
			current, e := aptPreview(ctx, step.args)
			if e != nil || current != approved {
				return errors.New("APT package plan changed after confirmation. Review again before installing")
			}
		}
		if e := run(ctx, d.out, step); e != nil {
			return e
		}
	}
	return nil
}

func (d dialogue) requirements(ctx context.Context, git, ssh bool) error {
	return d.ensure(ctx, toolsNeeded{docker: true, compose: true, buildx: true, git: git, ssh: ssh})
}
func (d dialogue) ensure(ctx context.Context, need toolsNeeded) error {
	t := missingTools(ctx, need)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if t != (toolsNeeded{}) {
		fmt.Fprintln(d.out, "Missing or unusable ·", strings.Join(t.names(), ", "))
		if need == (toolsNeeded{ssh: true}) {
			fmt.Fprintln(d.out, "Password setup requires ssh and ssh-keygen from the OpenSSH client.")
		} else {
			fmt.Fprintln(d.out, "Docker builds the app and runs isolated checks. Git selects source files in a checkout. SSH is only needed for remote commands.")
		}
		if t.docker || t.compose || t.buildx {
			fmt.Fprintln(d.out, "Docker may start a privileged background service at boot, allocate disk for images and cache, create bridges and modify firewall rules.")
			if runtime.GOOS != "linux" {
				fmt.Fprintln(d.out, "Docker Desktop may require license review, virtualization, a restart and first-run setup. Windows may require WSL 2.")
			}
		}
		steps, e := installPlan(runtime.GOOS, distro(ctx), t)
		if e != nil {
			return e
		}
		for _, step := range steps {
			if _, e := exec.LookPath(step.args[0]); e != nil {
				return fmt.Errorf("cannot start installer: %s is missing; install that package manager and retry", step.args[0])
			}
			if step.admin && os.Geteuid() != 0 {
				if _, e := exec.LookPath("sudo"); e != nil {
					return errors.New("sudo is required to install system packages; ask an administrator")
				}
			}
		}
		if e = d.install(ctx, steps, systemRun); e != nil {
			return e
		}
		if after := missingTools(ctx, need); after != (toolsNeeded{}) {
			return fmt.Errorf("still unavailable: %s. Finish installer prompts and reopen the terminal if PATH changed", strings.Join(after.names(), ", "))
		}
	}
	if need == (toolsNeeded{ssh: true}) {
		return nil
	}
	if e := localDocker(ctx); e != nil {
		return fmt.Errorf("choose a local Docker context before verification: %w", e)
	}
	osType, e := probe(ctx, "docker", "info", "--format", "{{.OSType}}")
	if e != nil {
		if strings.Contains(strings.ToLower(osType), "permission denied") {
			return d.access(ctx)
		}
		if os.Getenv("DOCKER_HOST") != "" || os.Getenv("DOCKER_CONTEXT") != "" {
			return errors.New("configured Docker endpoint is unavailable; start its daemon or choose a working local context")
		}
		step := installStep{args: []string{"docker", "desktop", "start"}}
		switch runtime.GOOS {
		case "linux":
			if _, e := os.Stat("/run/systemd/system"); e != nil {
				return errors.New("Docker daemon unavailable and systemd is not running. Start the engine in your environment first")
			}
			step = installStep{[]string{"systemctl", "start", "docker"}, true}
		case "darwin":
			step.args = []string{"open", "-a", "Docker"}
		}
		fmt.Fprintln(d.out, "Docker is installed but its daemon is unavailable. Starting it may restart existing containers, change network rules and consume memory and disk.")
		if e = d.approve(ctx, "Start Docker now?"); e != nil {
			return e
		}
		if e = systemRun(ctx, d.out, step); e != nil {
			return e
		}
		for i := 0; i < 30; i++ {
			osType, e = probe(ctx, "docker", "info", "--format", "{{.OSType}}")
			if e == nil {
				break
			}
			if strings.Contains(strings.ToLower(osType), "permission denied") {
				return d.access(ctx)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
		if e != nil {
			return errors.New("Docker did not become ready; finish Desktop setup or check the daemon logs")
		}
	}
	if osType != "linux" {
		return errors.New("switch Docker to Linux containers before verification")
	}
	fmt.Fprintln(d.out, "✓ Ready ·", strings.Join(need.names(), ", "))
	return nil
}
func (d dialogue) access(ctx context.Context) error {
	if runtime.GOOS != "linux" || os.Geteuid() == 0 || os.Getenv("DOCKER_HOST") != "" || os.Getenv("DOCKER_CONTEXT") != "" {
		return errors.New("permission denied by Docker. Check the selected local socket and account permissions")
	}
	socket, e := dockerOutput(ctx, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
	if e != nil || socket != "unix:///var/run/docker.sock" {
		return errors.New("permission denied by a custom Docker endpoint. Check its socket permissions")
	}
	user, e := probe(ctx, "id", "-un")
	if e != nil || !label.MatchString(user) {
		return errors.New("cannot identify the current account")
	}
	groups, e := probe(ctx, "id", "-nG", user)
	if e != nil || slices.Contains(strings.Fields(groups), "docker") {
		return errors.New("Docker access denied. Sign out and back in to refresh groups, then retry")
	}
	fmt.Fprintf(d.out, "Docker denied access. Adding %s to the docker group permanently grants root-equivalent control of this machine. No download. Rootless Docker is an alternative.\n", user)
	if e = d.approve(ctx, "Grant this account docker group access?"); e != nil {
		return e
	}
	if e = systemRun(ctx, d.out, installStep{[]string{"usermod", "-aG", "docker", user}, true}); e != nil {
		return e
	}
	return errors.New("access configured. Sign out and back in, then rerun verification")
}
func needsGit(targets map[string]string) bool {
	for _, dir := range targets {
		if inGit(dir) {
			return true
		}
	}
	return false
}
func inGit(dir string) bool {
	for {
		if _, e := os.Lstat(filepath.Join(dir, ".git")); !os.IsNotExist(e) {
			return true
		}
		if filepath.Dir(dir) == dir {
			return false
		}
		dir = filepath.Dir(dir)
	}
}
