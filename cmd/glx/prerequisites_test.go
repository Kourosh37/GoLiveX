package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func dialog(input string, out io.Writer) dialogue {
	return dialogue{bufio.NewReader(strings.NewReader(input)), out}
}
func TestInstallRequiresExplicitApproval(t *testing.T) {
	for _, answer := range []string{"", "no\n", "yes", "y\n", "بله\n"} {
		var out bytes.Buffer
		n := 0
		e := dialog(answer, &out).install(t.Context(), []installStep{{[]string{"brew", "install", "git"}, false}}, func(_ context.Context, w io.Writer, s installStep) error {
			if !strings.Contains(out.String(), "Install these system prerequisites now?") {
				t.Fatal("missing confirmation")
			}
			n++
			fmt.Fprintln(w, "live progress")
			return nil
		})
		ok := answer == "y\n" || answer == "بله\n"
		if (e == nil) != ok || (n == 1) != ok || strings.Contains(out.String(), "live progress") != ok {
			t.Fatal(answer, n, e)
		}
	}
}
func TestInstallPlans(t *testing.T) {
	all := toolsNeeded{true, true, true, true, true}
	for _, tc := range []struct{ os, flavor, expect string }{
		{"linux", "ubuntu", "docker-compose-v2"}, {"linux", "docker-ce", "docker-compose-plugin"}, {"linux", "debian", "docker-buildx"}, {"linux", "fedora", "moby-engine"}, {"linux", "arch", "pacman"}, {"darwin", "", "docker-desktop"}, {"windows", "", "Docker.DockerDesktop"},
	} {
		steps, e := installPlan(tc.os, tc.flavor, all)
		if e != nil || !strings.Contains(fmt.Sprint(steps), tc.expect) {
			t.Fatal(tc, steps, e)
		}
	}
	steps, e := installPlan("linux", "ubuntu", toolsNeeded{git: true})
	if e != nil || strings.Contains(fmt.Sprint(steps), "docker") {
		t.Fatal(steps, e)
	}
	if _, e = installPlan("linux", "unknown", all); e == nil {
		t.Fatal("unknown platform")
	}
}
func TestAPTPreflightAndConsent(t *testing.T) {
	sample := "1 upgraded, 1 newly installed, 0 to remove\nAfter this operation, 9 MB of additional disk space will be used.\n'https://PRIVATE/path' tool.deb 1000 hash\n'https://PRIVATE/path2' dep.deb 2000 hash"
	message, e := aptSummary(sample)
	if e != nil || !strings.Contains(message, "3000 bytes") || strings.Contains(message, "PRIVATE") || !strings.Contains(message, "9 MB") {
		t.Fatal(message, e)
	}
	if runtime.GOOS == "windows" {
		return
	}
	dir := t.TempDir()
	script := "#!/bin/sh\ncat <<'EOF'\n" + sample + "\nEOF\n"
	if e = os.WriteFile(filepath.Join(dir, "apt-get"), []byte(strings.Replace(script, "cat ", "/bin/cat ", 1)), 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("PATH", dir)
	steps, _ := installPlan("linux", "ubuntu", toolsNeeded{git: true})
	var log bytes.Buffer
	n := 0
	run := func(_ context.Context, w io.Writer, s installStep) error {
		n++
		if !strings.Contains(log.String(), "3000 bytes") {
			t.Fatal("missing preview")
		}
		return errors.New("simulated failure")
	}
	if dialog("n\n", &log).install(t.Context(), steps, run) == nil || n != 0 {
		t.Fatal("decline ignored")
	}
	if e = dialog("yes\n", &log).install(t.Context(), steps, run); e == nil || e.Error() != "simulated failure" || n != 1 {
		t.Fatal(n, e)
	}
}

func TestMissingDockerInstallEndToEnd(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("APT fixture")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("FAKE_ROOT", dir)
	if flavor := distro(t.Context()); flavor != "ubuntu" && flavor != "debian" {
		t.Skip("APT fixture")
	}
	fake := func(name, code string) {
		t.Helper()
		if e := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+code), 0700); e != nil {
			t.Fatal(e)
		}
	}
	fake("sudo", `shift; exec "$@"`)
	fake("apt-get", `
case " $* " in
 *" --print-uris "*) echo "'https://fixture' docker.deb 4096 hash";exit 0;;
esac
echo "live install fixture"
echo ready > "$FAKE_ROOT/installed"
/bin/cp "$FAKE_ROOT/stub" "$FAKE_ROOT/docker"
/bin/cp "$FAKE_ROOT/stub" "$FAKE_ROOT/dockerd"`)
	fake("stub", `case "$1" in
 context) echo unix:///var/run/docker.sock;;
 info) echo linux;;
 compose) echo 2.40;;
 *) echo version;;
esac`)
	var b bytes.Buffer
	needed := toolsNeeded{docker: true, compose: true, buildx: true}
	if e := dialog("no\n", &b).ensure(t.Context(), needed); !errors.Is(e, errDeclined) {
		t.Fatal(e, b.String())
	}
	if _, e := os.Stat(filepath.Join(dir, "installed")); !os.IsNotExist(e) {
		t.Fatal("installer ran after decline")
	}
	b.Reset()
	if e := dialog("yes\n", &b).ensure(t.Context(), needed); e != nil {
		t.Fatal(e, b.String())
	}
	got := b.String()
	for _, v := range []string{"4096 bytes", "live install fixture", "Ready", "firewall"} {
		if !strings.Contains(got, v) {
			t.Fatal(got)
		}
	}
	if strings.Index(got, "4096 bytes") > strings.Index(got, "[y/N]") {
		t.Fatal("confirmation before estimate")
	}
}
