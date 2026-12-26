package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/Kourosh37/GoLiveX/internal/ci"
	"github.com/spf13/cobra"
)

func ciTargets(file, project string, explicit, init bool) (map[string]string, error) {
	targets := map[string]string{}
	_, local := os.Stat(ci.File)
	_, workspace := os.Stat(file)
	if !explicit && project == "" && (local == nil || os.IsNotExist(workspace)) {
		cwd, e := os.Getwd()
		if e != nil {
			return nil, e
		}
		targets[filepath.Base(cwd)] = cwd
	} else {
		cfg, e := load(file)
		if e != nil {
			return nil, e
		}
		for name, p := range cfg.Projects {
			if project != "" && name != project {
				continue
			}
			dir := p.Path
			if !filepath.IsAbs(dir) {
				dir = filepath.Join(filepath.Dir(file), dir)
			}
			targets[name] = dir
		}
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("unknown project %q", project)
	}
	seen := map[string]bool{}
	for name, dir := range targets {
		abs, e := filepath.Abs(dir)
		if e != nil {
			return nil, e
		}
		abs, e = filepath.EvalSymlinks(abs)
		if e != nil {
			return nil, e
		}
		if seen[abs] {
			return nil, fmt.Errorf("duplicate CI directory %s", abs)
		}
		seen[abs] = true
		targets[name] = abs
		if !init {
			if _, e = os.Stat(filepath.Join(abs, ci.File)); e != nil {
				return nil, fmt.Errorf("%s: run glx ci init first: %w", name, e)
			}
		}
	}
	return targets, nil
}

func ciCommand(ctx context.Context, file *string) *cobra.Command {
	var o ci.Options
	var id string
	cmd := command("ci [project]", "Run isolated local Docker checks", "ci init\n  glx ci\n  glx ci backend --offline\n  glx ci --step lint", nil)
	handler := func(action string) func(*cobra.Command, []string) error {
		return func(c *cobra.Command, args []string) error {
			project := ""
			if len(args) > 0 {
				project = args[0]
			}
			targets, e := ciTargets(*file, project, c.Flags().Changed("config"), action == "init")
			if e != nil {
				return e
			}
			if action == "run" && !o.Dry && !o.Offline {
				need := toolsNeeded{docker: true, git: needsGit(targets)}
				for _, dir := range targets {
					data, err := os.ReadFile(filepath.Join(dir, ci.File))
					if err != nil {
						return err
					}
					pipeline, err := ci.Parse(data)
					if err != nil {
						return err
					}
					need.compose = need.compose || pipeline.Compose != ""
					need.buildx = need.buildx || pipeline.Dockerfile != ""
				}
				if e = prompts(c).ensure(ctx, need); e != nil {
					return e
				}
			}
			names := make([]string, 0, len(targets))
			for k := range targets {
				names = append(names, k)
			}
			sort.Strings(names)
			var wg sync.WaitGroup
			slots := make(chan struct{}, 2)
			errs := make([]error, len(names))
			for i, name := range names {
				if ctx.Err() != nil {
					break
				}
				dir := targets[name]
				slots <- struct{}{}
				wg.Add(1)
				run := func() {
					defer wg.Done()
					defer func() { <-slots }()
					var err error
					switch action {
					case "run":
						err = ci.Run(ctx, name, dir, o)
					case "init":
						err = ci.Init(dir)
						if err == nil {
							fmt.Println("✓ Created", filepath.Join(dir, ci.File), "· review steps before running")
						}
					default:
						fmt.Println("CI ·", name)
						err = ci.Show(ctx, dir, action, id)
					}
					if err != nil {
						errs[i] = fmt.Errorf("%s: %w", name, err)
					}
				}
				if o.Parallel {
					go run()
				} else {
					run()
				}
			}
			wg.Wait()
			return errors.Join(errs...)
		}
	}
	cmd.Args = cobra.MaximumNArgs(1)
	cmd.RunE = handler("run")
	f := cmd.Flags()
	f.BoolVar(&o.Full, "full", false, "Run every stage (default)")
	f.BoolVar(&o.Offline, "offline", false, "Require local images and isolate the network")
	f.BoolVar(&o.Verbose, "verbose", false, "Show sanitized output for successful steps too")
	f.BoolVar(&o.Retry, "retry", false, "Retry failures and prerequisites on unchanged source")
	f.BoolVar(&o.NoCache, "no-cache", false, "Disable dependency volumes and Docker build cache")
	f.BoolVar(&o.Parallel, "parallel", false, "Run up to two projects concurrently")
	f.BoolVar(&o.Dry, "dry-run", false, "List selected checks without running Docker")
	f.BoolVar(&o.Smart, "smart", false, "Reuse an identical successful full run")
	f.StringVar(&o.Stage, "stage", "", "Run through this stage")
	f.StringVar(&o.Step, "step", "", "Run a step and its prerequisites")
	cmd.MarkFlagsMutuallyExclusive("full", "retry", "smart")
	for _, flag := range []string{"stage", "step"} {
		cmd.MarkFlagsMutuallyExclusive(flag, "full", "smart", "retry")
	}
	cmd.MarkFlagsMutuallyExclusive("no-cache", "smart")
	for _, item := range [][2]string{{"init", "Generate a starter pipeline"}, {"history", "List the latest 50 runs"}, {"status", "Compare the last run to current source"}, {"logs", "Show sanitized logs"}} {
		sub := command(item[0]+" [project]", item[1], "ci "+item[0], nil)
		sub.Args = cobra.MaximumNArgs(1)
		sub.RunE = handler(item[0])
		if item[0] == "logs" {
			sub.Flags().StringVar(&id, "id", "", "Run ID (defaults to latest)")
		}
		cmd.AddCommand(sub)
	}
	return cmd
}
