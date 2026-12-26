package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Kourosh37/GoLiveX/internal/ci"
	"github.com/spf13/cobra"
)

func envCommand(ctx context.Context, file *string) *cobra.Command {
	parent := command("env", "Manage a project's .env explicitly", "env init api", nil)
	for _, action := range []string{"init", "edit", "validate", "push", "pull"} {
		var force bool
		cmd := command(action+" project", action+" project environment", "env "+action+" api", nil)
		cmd.Args = cobra.ExactArgs(1)
		if action == "push" || action == "pull" {
			cmd.Flags().BoolVar(&force, "force", false, "Replace a conflicting destination")
		}
		cmd.RunE = func(_ *cobra.Command, args []string) error {
			if err := manageEnv(ctx, *file, args[0], action, force); err != nil {
				return err
			}
			fmt.Println("✓", args[0], "environment", action)
			return nil
		}
		parent.AddCommand(cmd)
	}
	return parent
}
func validateEnv(text string, d deployment) error {
	seen := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		if v := strings.TrimSpace(line); v == "" || strings.HasPrefix(v, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		_, dup := seen[key]
		if !ok || !envName.MatchString(key) || dup {
			return errors.New("invalid or duplicate .env assignment")
		}
		v := strings.TrimSpace(value)
		seen[key] = v != "" && v != "''" && v != "\"\""
	}
	for _, key := range append(append([]string{}, d.Required...), d.Generate...) {
		if !seen[key] {
			return fmt.Errorf("missing .env key %s", key)
		}
	}
	return nil
}
func privateEnv(path string) (string, error) {
	info, e := os.Lstat(path)
	if e != nil {
		return "", e
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("expected regular .env file")
	}
	b, e := os.ReadFile(path)
	return string(b), e
}
func manageEnv(ctx context.Context, file, name, action string, force bool) error {
	c, e := load(file)
	if e != nil {
		return e
	}
	targets, e := ciTargets(file, name, true, true)
	if e != nil {
		return e
	}
	dir := targets[name]
	work, e := os.MkdirTemp("", "glx-env-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(work)
	if _, e = ci.Snapshot(ctx, dir, work); e != nil {
		return e
	}
	d, _, e := parseDeploy(work, c.Proxy.Domain, map[string]bool{})
	if e != nil {
		return e
	}
	path := filepath.Join(dir, ".env")
	original, e := privateEnv(path)
	exists := e == nil
	if e != nil && (!os.IsNotExist(e) || action != "init" && action != "pull") {
		return e
	}
	text := original
	if action == "validate" {
		return validateEnv(text, d)
	}
	if action == "init" {
		if exists {
			return errors.New(".env already exists")
		}
		for _, key := range d.Required {
			text += key + "=\n"
		}
		for _, key := range d.Generate {
			text += key + "=" + rand.Text() + rand.Text() + "\n"
		}
	}
	if action == "pull" || action == "push" {
		if action == "push" {
			if e = validateEnv(text, d); e != nil {
				return e
			}
		}
		s, e := connect(c, file)
		if e != nil {
			return e
		}
		r := rollout{Root: c.Projects[name].Remote, Required: d.Required, Generate: d.Generate, Force: force}
		if action == "push" {
			r.Env = text
		}
		st, e := s.call(ctx, action, r, nil)
		if e != nil || action == "push" {
			return e
		}
		text = st.Env
		if exists && !force && original != text {
			return errors.New("local .env exists; use --force")
		}
		if e = validateEnv(text, d); e != nil {
			return e
		}
	}
	// Fail closed inside Git, including repositories nested below a workspace.
	git := exec.CommandContext(ctx, "git", "-C", dir, "check-ignore", "-q", "--", ".env")
	if git.Run() != nil {
		for p := dir; ; p = filepath.Dir(p) {
			if _, e = os.Lstat(filepath.Join(p, ".git")); !os.IsNotExist(e) {
				return errors.New("exclude .env from Git and untrack it first")
			}
			if filepath.Dir(p) == p {
				break
			}
		}
	}
	f, e := os.CreateTemp(dir, ".env.glx-*")
	if e != nil {
		return e
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, e = f.WriteString(text)
	if e = errors.Join(e, f.Close()); e != nil {
		return e
	}
	if action == "edit" {
		if e = launchEditor(ctx, tmp); e != nil {
			return e
		}
		text, e = privateEnv(tmp)
		if e != nil {
			return e
		}
		if e = validateEnv(text, d); e != nil {
			return e
		}
	}
	if e = os.Chmod(tmp, 0600); e != nil {
		return e
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !exists {
		return os.Link(tmp, path)
	}
	current, e := privateEnv(path)
	if e != nil || current != original {
		return errors.New("local .env changed; retry")
	}
	return os.Rename(tmp, path)
}
