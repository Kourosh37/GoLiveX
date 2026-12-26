package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Kourosh37/GoLiveX/internal/analyze"
	"github.com/Kourosh37/GoLiveX/internal/ci"
	"github.com/spf13/cobra"
)

type reviewProject struct {
	name, dir, file string
	cfg             config
	report          analyze.Report
	spec            deployment
	stack           production
	specErr         error
}

func loadReview(ctx context.Context, file, name string, explicit bool) (reviewProject, error) {
	p := reviewProject{file: file}
	var e error
	if _, err := os.Stat(file); os.IsNotExist(err) && !explicit && name == "" {
		p.dir, e = os.Getwd()
		p.name = filepath.Base(p.dir)
	} else {
		p.cfg, e = load(file)
		if e != nil {
			return p, e
		}
		targets, err := ciTargets(file, name, true, true)
		if err != nil {
			return p, err
		}
		if len(targets) != 1 {
			return p, errors.New("select one project by name")
		}
		for p.name, p.dir = range targets {
		}
	}
	if e != nil {
		return p, e
	}
	p.report, e = analyze.Scan(ctx, p.dir, false)
	if e != nil {
		return p, e
	}
	work, e := os.MkdirTemp("", "glx-review-")
	if e != nil {
		return p, e
	}
	defer os.RemoveAll(work)
	if _, e = ci.Snapshot(ctx, p.dir, work); e != nil {
		return p, e
	}
	p.spec, p.stack, p.specErr = p.cfg.deployment(work, p.name, map[string]bool{})
	return p, nil
}

func (p reviewProject) remote() (connection, rollout, error) {
	target, ok := p.cfg.Projects[p.name]
	if !ok {
		return connection{}, rollout{}, errors.New("--remote requires a configured project")
	}
	s, e := connect(p.cfg, p.file)
	return s, rollout{Root: target.Remote, Domain: p.cfg.Proxy.Domain, Routes: p.spec.Routes}, e
}

func reviewCommand(ctx context.Context, file *string, action string) *cobra.Command {
	var source string
	var dry, yes, replace, remote bool
	use := "env " + action
	flag := "from"
	help := "Preview and import runtime keys into " + reviewed
	if action == "fix" {
		use = action
		flag = "env-file"
		help = "Review safe production changes in " + reviewed
	}
	if action == "diff" {
		help = "Compare environment key names and changes without showing values"
	}
	cmd := command(action+" [project]", help, use+" api --"+flag+" .env.production", nil)
	cmd.Args = cobra.MaximumNArgs(1)
	cmd.Flags().StringVar(&source, flag, "", "Project-root .env file (required when ambiguous)")
	if action == "diff" {
		cmd.Flags().BoolVar(&remote, "remote", false, "Compare with the configured server over SSH")
	} else {
		cmd.Flags().BoolVar(&dry, "dry-run", false, "Preview without writing")
		cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Approve displayed changes")
		cmd.Flags().BoolVar(&replace, "replace", false, "Allow conflicting values in "+reviewed+" to be replaced")
	}
	cmd.RunE = func(c *cobra.Command, args []string) error {
		p, e := loadReview(ctx, *file, strings.Join(args, ""), c.Flags().Changed("config"))
		if e != nil {
			return e
		}
		if p.specErr != nil {
			return fmt.Errorf("check production deployment files first: %w", p.specErr)
		}
		reviewFile := reviewed
		if p.cfg.Environment != "" {
			reviewFile += "." + p.cfg.Environment
		}
		if source == "" && p.cfg.envPath(p.name) != ".env" {
			source = p.cfg.envPath(p.name)
		}
		srcName, e := selectEnv(p.dir, source, action == "fix")
		if e != nil {
			return e
		}
		if srcName == reviewFile && action == "import" {
			return errors.New("choose a source different from " + reviewFile)
		}
		src, e := readAssignments(p.dir, srcName)
		if e != nil {
			return e
		}
		kinds := buildInputs(p.report, src)
		values, e := runtimeValues(src, kinds, p.spec)
		if e != nil {
			return e
		}
		path := filepath.Join(p.dir, reviewFile)
		dest := reviewFile
		var original string
		exists := true
		if remote {
			s, r, err := p.remote()
			if err != nil {
				return err
			}
			state, err := s.call(ctx, "pull", r, nil)
			if err != nil {
				return err
			}
			original = state.Env
			dest = "server .env"
		} else {
			original, e = privateEnv(path)
			if os.IsNotExist(e) {
				exists = false
			} else if e != nil {
				return e
			}
		}
		old, e := parseAssignments(original, !remote)
		if e != nil {
			return e
		}
		if srcName == reviewFile && !remote && (!exists || !maps.Equal(src, old)) {
			return errors.New("review file changed; retry")
		}
		plan := planEnvironment(values, old, p.spec, p.stack, planOptions{fix: action == "fix", replace: replace || srcName == reviewFile && action == "fix", generate: action != "diff"})
		out := c.OutOrStdout()
		fmt.Fprintf(out, "%s · %s → %s · runtime keys only\n", p.name, srcName, dest)
		for _, k := range slices.Sorted(maps.Keys(src)) {
			if kind := kinds[k]; kind != "" {
				fmt.Fprintln(out, "  skip", k, kind)
			} else if !present(src[k]) {
				fmt.Fprintln(out, "  empty", k)
			}
		}
		for _, change := range plan.changes {
			fmt.Fprintln(out, " ", change)
		}
		for _, k := range slices.Sorted(maps.Keys(old)) {
			if _, ok := src[k]; !ok {
				fmt.Fprintln(out, "  destination only", k)
			}
		}
		if len(plan.missing) > 0 {
			fmt.Fprintln(out, "  missing required:", strings.Join(plan.missing, ", "))
		}
		if action == "diff" {
			return nil
		}
		updated := plan.apply(original)
		if updated == original {
			if !exists {
				fmt.Fprintln(out, "  no runtime values to save")
				return nil
			}
			info, err := os.Lstat(path)
			if err != nil {
				return err
			}
			if info.Mode().Perm() == 0600 {
				return nil
			}
		}
		fmt.Fprintln(out, "  write", reviewFile, "with mode 0600")
		if e = checkEnvIgnored(ctx, p.dir, reviewFile); e != nil {
			return e
		}
		if dry {
			return nil
		}
		if !yes {
			if e = prompts(c).approve(ctx, "Apply these local changes?"); e != nil {
				return e
			}
		}
		return saveEnvironment(ctx, path, updated, original, exists, false, p.spec)
	}
	return cmd
}
