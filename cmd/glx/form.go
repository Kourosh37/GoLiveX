package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/x/term"
)

func initialize(ctx context.Context, file string) error {
	if _, err := os.Lstat(file); err == nil {
		return fmt.Errorf("%s exists; use glx config edit", file)
	} else if !os.IsNotExist(err) {
		return err
	}
	if !term.IsTerminal(os.Stdin.Fd()) {
		return errors.New("glx init requires an interactive terminal")
	}
	dir, err := filepath.Abs(filepath.Dir(file))
	if err != nil {
		return err
	}
	c := config{Version: 1, Name: filepath.Base(dir), Projects: map[string]project{}}
	if !label.MatchString(c.Name) {
		c.Name = ""
	}
	c.Server.User = "deploy"
	port := "22"
	var bootstrap bool
	run := func(fields ...huh.Field) error {
		groups := make([]*huh.Group, len(fields))
		for i, f := range fields {
			groups[i] = huh.NewGroup(f)
		}
		theme := huh.ThemeCharm()
		theme.Focused.Title = theme.Focused.Title.Foreground(mint)
		theme.Focused.SelectSelector = theme.Focused.SelectSelector.Foreground(mint)
		return huh.NewForm(groups...).WithTheme(theme).RunWithContext(ctx)
	}
	input := func(title string, value *string) *huh.Input { return huh.NewInput().Title(title).Value(value) }
	simple := func(s string) error {
		if !label.MatchString(s) {
			return errors.New("Use a short name like my-app")
		}
		return nil
	}
	if err = run(input("Project group", &c.Name).Validate(simple),
		input("SSH host", &c.Server.Host).Validate(checkHost),
		input("SSH username", &c.Server.User).Validate(simple),
		input("SSH port", &port).Validate(func(s string) error {
			n, e := strconv.Atoi(s)
			if e != nil || n < 1 || n > 65535 {
				return errors.New("Use 1–65535")
			}
			return nil
		}),
		huh.NewSelect[bool]().Title("SSH authentication").Options(
			huh.NewOption("Existing SSH key or agent", false),
			huh.NewOption("First login with password · set up a dedicated key", true),
		).Value(&bootstrap)); err != nil {
		return err
	}
	c.Server.Port, _ = strconv.Atoi(port)
	if !bootstrap {
		if err = run(input("SSH key path (optional, blank for default keys or agent)", &c.Server.Identity)); err != nil {
			return err
		}
	}
	if err = run(huh.NewSelect[string]().Title("Reverse proxy").Options(huh.NewOption("Caddy", "caddy"), huh.NewOption("None", "none")).Value(&c.Proxy.Type)); err != nil {
		return err
	}
	if c.Proxy.Type == "caddy" {
		c.Proxy.HTTPS = "auto"
		if err = run(input("Public domain", &c.Proxy.Domain).Validate(func(s string) error {
			if !hostname(s) || !strings.Contains(s, ".") {
				return errors.New("Enter app.example.com without https://")
			}
			return nil
		})); err != nil {
			return err
		}
	}
	for {
		name := ""
		if len(c.Projects) == 0 {
			name = c.Name
		}
		if err = run(input("Service name", &name).Validate(func(s string) error {
			if _, ok := c.Projects[s]; ok {
				return errors.New("Already added")
			}
			return simple(s)
		})); err != nil {
			return err
		}
		p := project{Path: ".", Remote: "/opt/" + name}
		more := false
		if err = run(input("Local directory relative to configuration", &p.Path).Validate(func(s string) error {
			if strings.TrimSpace(s) == "" {
				return errors.New("Enter a directory")
			}
			return nil
		}),
			input("Remote directory", &p.Remote).Validate(func(s string) error {
				for _, other := range c.Projects {
					if other.Remote == s {
						return errors.New("Already assigned")
					}
				}
				if !remoteDir.MatchString(s) || s == "/opt/caddy" {
					return errors.New("Choose a directory such as /opt/api")
				}
				return nil
			}),
			huh.NewConfirm().Title("Add another service?").Value(&more)); err != nil {
			return err
		}
		c.Projects[name] = p
		if !more {
			break
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if bootstrap {
		if err = c.validate(); err != nil {
			return err
		}
		c.Server.Identity = bootstrapIdentity(c)
		fmt.Printf("Target %s@%s:%d\nDedicated OpenSSH identity · %s\n", c.Server.User, c.Server.Host, c.Server.Port, c.Server.Identity)
		fmt.Println("Create an Ed25519 key without a passphrase or reuse the existing pair. The private key stays on this computer.")
		fmt.Println("OpenSSH may save a verified host fingerprint in known_hosts. Only the public key is added to the account's authorized_keys.")
		var approved bool
		if err = run(huh.NewConfirm().Title("Set up key access and verify the connection?").Affirmative("Continue").Negative("Cancel").Value(&approved)); err != nil {
			return err
		}
		if !approved {
			return errDeclined
		}
		d := dialogue{bufio.NewReader(os.Stdin), os.Stdout}
		if err = d.ensure(ctx, toolsNeeded{ssh: true}); err != nil {
			return err
		}
		if err = bootstrapSSH(ctx, c, file, os.Stdout); err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
	}
	if err = create(file, c); err == nil {
		fmt.Printf("✓ Created %s · %d service(s)\n", file, len(c.Projects))
		fmt.Println("Already deployed here? Run glx adopt scan before setup. Use fresh GLX remote directories.")
	}
	return err
}

func edit(ctx context.Context, file string) error {
	return rewriteConfig(ctx, file, func(name string) error { return launchEditor(ctx, name) })
}
func rewriteConfig(ctx context.Context, file string, change func(string) error) error {
	abs, err := filepath.Abs(file)
	if err != nil {
		return err
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return errors.New("edit requires a regular configuration file up to 1 MiB")
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(abs), ".glx-*.yaml")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	_, err = tmp.Write(data)
	e := tmp.Close()
	if err != nil {
		return err
	}
	if e != nil {
		return e
	}
	if err = change(name); err != nil {
		return err
	}
	if _, err = load(name); err != nil {
		return fmt.Errorf("original unchanged: %w", err)
	}
	current, err := os.Lstat(abs)
	if err != nil {
		return err
	}
	if !os.SameFile(info, current) || !current.ModTime().Equal(info.ModTime()) {
		return errors.New("configuration changed during editing; retry")
	}
	if err = os.Chmod(name, info.Mode().Perm()); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return os.Rename(name, abs)
}

func launchEditor(ctx context.Context, name string) error {
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "vi"
		if runtime.GOOS == "windows" {
			editor = "notepad.exe"
		}
	}
	args := []string{editor}
	if _, err := exec.LookPath(editor); err != nil {
		args = strings.Fields(editor)
	}
	if len(args) == 0 {
		return errors.New("set EDITOR to an executable")
	}
	cmd := exec.CommandContext(ctx, args[0], append(args[1:], name)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return err
	}
	return nil
}
