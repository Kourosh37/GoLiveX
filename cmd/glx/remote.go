package main

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Kourosh37/GoLiveX/internal/acquire"
	"github.com/Kourosh37/GoLiveX/internal/console"
	"github.com/spf13/cobra"
)

//go:embed remote/host.py
var hostScript string

func identityPath(c config, file string) (string, error) {
	key := c.Server.Identity
	if key == "" {
		return "", nil
	}
	if strings.HasPrefix(key, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, key[2:]), nil
	}
	if !filepath.IsAbs(key) {
		key = filepath.Join(filepath.Dir(file), key)
	}
	return key, nil
}

func sshBase(c config, hostCheck string) []string {
	return []string{"-F", "none", "-o", "StrictHostKeyChecking=" + hostCheck, "-o", "UpdateHostKeys=no", "-o", "ForwardAgent=no", "-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=20", "-o", "ServerAliveCountMax=3", "-p", strconv.Itoa(c.Server.Port), "-l", c.Server.User}
}

func sshArgs(c config, file string, interactive bool) ([]string, error) {
	args := sshBase(c, "yes")
	if interactive {
		args = append(args, "-t")
	} else {
		args = append(args, "-T", "-o", "BatchMode=yes")
	}
	key, err := identityPath(c, file)
	if err != nil {
		return nil, err
	}
	if key != "" {
		info, err := os.Stat(key)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("server.identity must be a regular file")
		}
		args = append(args, "-i", key, "-o", "IdentitiesOnly=yes")
	}
	return append(args, "--", c.Server.Host), nil
}

const caddyPinned = "library/caddy@sha256:003a97808e781aa9f7e75cc2f43d34d461099031faf5e20faefb9f61126836f0"

type request struct {
	CaddySources                   []string
	UbuntuMirrors                  []string
	Offline                        bool
	HTTPS                          string
	Action, Domain, Timezone, Swap string
	Docker, Rotation               bool
	Dirs, Approved                 []string
}

func makeRequest(c config, action string) request {
	opts := c.Server.Setup
	r := request{CaddySources: acquire.Sources(caddyPinned, true), UbuntuMirrors: acquire.Bases("ubuntu"), HTTPS: c.Proxy.HTTPS, Action: action, Domain: c.Proxy.Domain, Timezone: opts.Timezone, Swap: opts.Swap, Docker: opts.Docker == nil || *opts.Docker, Rotation: opts.LogRotation == nil || *opts.LogRotation}
	if r.Timezone == "" {
		r.Timezone = "UTC"
	}
	if r.Swap == "" {
		r.Swap = "auto"
	}
	for _, p := range c.Projects {
		r.Dirs = append(r.Dirs, p.Remote)
	}
	sort.Strings(r.Dirs)
	return r
}

// Setup streams numbered steps from the approved plan. Keep diagnostics on stderr.
type setupProgress struct {
	meter   *console.Progress
	pending string
	steps   []string
}

func (p *setupProgress) Write(data []byte) (int, error) {
	p.pending += string(data)
	for {
		line, rest, found := strings.Cut(p.pending, "\n")
		if !found {
			break
		}
		p.pending = rest
		var i, total int
		if _, e := fmt.Sscanf(line, "[%d/%d]", &i, &total); e == nil && total == len(p.steps) && i > 0 && i <= total {
			p.meter.Set(p.steps[i-1], int64(i-1), int64(total))
		} else if strings.HasPrefix(line, "  ✓") {
			continue
		} else if line != "✓ Server ready" {
			p.meter.Close()
			fmt.Fprintln(os.Stdout, line)
		}
	}
	return len(data), nil
}

func executeHost(ctx context.Context, args []string, user string, req request, w io.Writer) error {
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	run := "python3 -I -"
	if user != "root" {
		run = "sudo -n " + run
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh", append(args, run)...)
	cmd.Stdin = io.MultiReader(strings.NewReader(hostScript), strings.NewReader("\nmain('"+base64.StdEncoding.EncodeToString(data)+"')\n"))
	cmd.Stdout = w
	cmd.Stderr = os.Stderr
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%s failed on %s (%w) — check SSH trust, Python 3 and sudo -n", req.Action, args[len(args)-1], err)
	}
	return nil
}

func runRemote(ctx context.Context, file, action string, dry, yes bool, offline ...bool) error {
	return runHostAction(ctx, file, action, dry, yes, len(offline) > 0 && offline[0], false)
}
func runHostAction(ctx context.Context, file, action string, dry, yes, offline, hub bool) error {
	c, err := load(file)
	if err != nil {
		return err
	}
	if strings.HasPrefix(action, "proxy ") && c.Proxy.Type != "caddy" {
		return errors.New("configure proxy.type: caddy first")
	}
	args, err := sshArgs(c, file, action == "ssh")
	if err != nil {
		return err
	}
	if action == "ssh" {
		cmd := exec.CommandContext(ctx, "ssh", args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		return cmd.Run()
	}
	req := makeRequest(c, action)
	req.Offline = offline
	if hub {
		req.Rotation = false
		req.Dirs = []string{}
	}
	fmt.Printf("GoLiveX · %s · %s@%s:%d\n", action, c.Server.User, c.Server.Host, c.Server.Port)
	if action != "setup" {
		return executeHost(ctx, args, c.Server.User, req, os.Stdout)
	}
	var buf bytes.Buffer
	scan := console.Start(os.Stdout, "Inspecting server")
	err = executeHost(ctx, args, c.Server.User, req, &buf)
	scan.Finish(err == nil)
	if err != nil {
		return err
	}
	var plan struct {
		System string
		Steps  []string
	}
	if err := json.Unmarshal(buf.Bytes(), &plan); err != nil || plan.System == "" || plan.Steps == nil {
		return errors.New("invalid inspection report")
	}
	fmt.Println(plan.System)
	for _, step := range plan.Steps {
		fmt.Println("  +", step)
	}
	if len(plan.Steps) == 0 {
		fmt.Println("✓ Server ready · No changes")
		return nil
	}
	if dry {
		fmt.Println("Dry run · No changes applied")
		return nil
	}
	if !yes {
		fmt.Printf("Apply %d changes to %s? [y/N] ", len(plan.Steps), c.Server.Host)
		ch := make(chan string, 1)
		go func() {
			s, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			ch <- strings.ToLower(strings.TrimSpace(s))
		}()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case s := <-ch:
			if s != "yes" && s != "y" {
				if hub {
					return errDeclined
				}
				fmt.Println("Cancelled")
				return nil
			}
		}
	}
	req.Action = "apply"
	req.Approved = plan.Steps
	if meter := console.Start(os.Stdout, "Preparing server"); meter != nil {
		err = executeHost(ctx, args, c.Server.User, req, &setupProgress{meter: meter, steps: plan.Steps})
		meter.Finish(err == nil)
		if err == nil {
			fmt.Println(console.Color(os.Stdout, "1;92", "✓ Server ready"))
		}
		return err
	}
	return executeHost(ctx, args, c.Server.User, req, os.Stdout)
}

func addRemoteCommands(root *cobra.Command, ctx context.Context, file *string) {
	var dry, yes, offline bool
	setup := command("setup", "Inspect and prepare an Ubuntu host", "setup --dry-run\n  glx setup", func() error { return runRemote(ctx, *file, "setup", dry, yes, offline) })
	setup.Flags().BoolVar(&offline, "offline", false, "Require preinstalled packages and cached Caddy image")
	setup.Flags().BoolVar(&dry, "dry-run", false, "Inspect and print planned changes only")
	setup.Flags().BoolVarP(&yes, "yes", "y", false, "Apply the displayed plan without prompting")
	setup.MarkFlagsMutuallyExclusive("yes", "dry-run")
	root.AddCommand(setup)
	for _, group := range []struct {
		name, desc string
		actions    [][2]string
	}{
		{"server", "Inspect or connect to a server", [][2]string{{"info", "Show platform and capacity"}, {"status", "Show utilization and container health"}, {"security", "Audit host settings without changing them"}, {"ssh", "Open an interactive SSH shell"}}},
		{"proxy", "Manage the Caddy proxy", [][2]string{{"status", "Show Caddy service state"}, {"logs", "Show the last 100 log lines"}, {"validate", "Validate the mounted Caddyfile"}, {"reload", "Validate and gracefully reload Caddy"}}},
	} {
		parent := command(group.name, group.desc, group.name+" status", nil)
		for _, item := range group.actions {
			example := group.name + " " + item[0]
			action := item[0]
			if group.name == "proxy" {
				action = example
			}
			parent.AddCommand(command(item[0], item[1], example, func() error { return runRemote(ctx, *file, action, false, false) }))
		}
		if group.name == "server" {
			parent.AddCommand(inventoryCommand(ctx, file, "scan"), inventoryCommand(ctx, file, "capacity"))
		}
		root.AddCommand(parent)
	}
}
