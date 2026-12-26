package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/spf13/cobra"
)

type promotion struct {
	destination string
	source      connection
	root        string
	state       remoteState
}

func (p *promotion) validate(ctx context.Context) error {
	st, e := p.source.call(ctx, "promotion", rollout{Root: p.root}, nil)
	if e != nil {
		return e
	}
	if st.ActiveRelease != p.state.ActiveRelease || st.Active != p.state.Active || !maps.Equal(st.Images, p.state.Images) {
		return errors.New("source release changed. Review promotion again")
	}
	return nil
}
func (p *promotion) archive(ctx context.Context, id, dir string) (artifact, error) {
	reader, writer := io.Pipe()
	defer reader.Close()
	result := make(chan error, 1)
	go func() {
		_, e := p.source.call(ctx, "promotion-export", rollout{Root: p.root, Target: id, Expected: p.state.ActiveRelease, output: writer}, nil)
		writer.CloseWithError(e)
		result <- e
	}()
	a, e := splitArchive(reader, id, dir)
	reader.CloseWithError(e)
	return a, errors.Join(e, <-result)
}
func promoteCommand(ctx context.Context, file *string) *cobra.Command {
	var o deployOptions
	cmd := command("promote PROJECT FROM TO", "Activate the exact healthy source images with destination settings", "promote api staging production --dry-run", nil)
	cmd.Args = cobra.ExactArgs(3)
	f := cmd.Flags()
	f.BoolVar(&o.dry, "dry-run", false, "Inspect source and destination without activation")
	f.BoolVar(&o.serverOffline, "server-offline", false, "Block activation requiring automatic HTTPS")
	f.BoolVar(&o.autoRollback, "auto-rollback", false, "Restore a compatible release after health failure")
	f.BoolVar(&o.require, "require-ci", false, "Require a matching successful local CI run")
	f.BoolVar(&o.jsonOut, "json", false, "Print the destination deployment summary")
	f.StringVar(&o.envFile, "env-file", "", "Destination project runtime environment file")
	f.BoolVar(&o.replaceEnv, "replace-env", false, "Replace conflicting destination environment keys")
	f.StringVar(&o.strategy, "strategy", "recreate", "recreate, blue-green or rolling")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if !slices.Contains([]string{"recreate", "blue-green", "rolling"}, o.strategy) {
			return errors.New("unknown deployment strategy")
		}
		g := fleetFor(*file)
		name := args[0]
		src, source, e := g.profile(args[1])
		if e != nil {
			return e
		}
		dst, target, e := g.profile(args[2])
		if e != nil {
			return e
		}
		if _, ok := src.Projects[name]; !ok {
			return errors.New("missing source project")
		}
		if _, ok := dst.Projects[name]; !ok {
			return errors.New("missing destination project")
		}
		if sameHost(src, dst) && src.Projects[name].Remote == dst.Projects[name].Remote {
			return errors.New("source and destination identify the same deployment")
		}
		s, e := connect(src, source)
		if e != nil {
			return e
		}
		root := src.Projects[name].Remote
		st, e := s.call(ctx, "promotion", rollout{Root: root}, nil)
		if e != nil {
			return e
		}
		o.promotion = &promotion{fingerprint(dst), s, root, st}
		o.parallel = 1
		fmt.Fprintf(cmd.ErrOrStderr(), "Promote %s · %s (%s) release %s → %s (%s) · using destination settings and storage\n", name, args[1], src.Server.Host, st.ActiveRelease, args[2], dst.Server.Host)
		for _, key := range slices.Sorted(maps.Keys(st.Images)) {
			fmt.Fprintln(cmd.ErrOrStderr(), key, st.Images[key])
		}
		dialog := prompts(cmd)
		dialog.out = cmd.ErrOrStderr()
		o.confirm = "PROMOTE " + name + " " + args[1] + " " + args[2]
		return deploy(ctx, target, name, o, dialog)
	}
	return cmd
}

func sameHost(a, b config) bool {
	return strings.EqualFold(a.Server.Host, b.Server.Host) && a.Server.Port == b.Server.Port
}

func checkRequires(ctx context.Context, file string, c config, project string, skip map[string]bool) error {
	for _, ref := range c.Projects[project].Requires {
		if skip[ref] {
			continue
		}
		alias, name, _ := strings.Cut(ref, "/")
		cfg, path, e := fleetFor(file).profile(alias)
		if e != nil {
			return e
		}
		target, ok := cfg.Projects[name]
		if !ok {
			return fmt.Errorf("unknown dependency %s", ref)
		}
		if sameHost(cfg, c) && target.Remote == c.Projects[project].Remote {
			return fmt.Errorf("self dependency %s", ref)
		}
		s, e := connect(cfg, path)
		if e != nil {
			return e
		}
		fmt.Fprintln(os.Stderr, "  verify remote dependency", ref)
		if _, e = s.call(ctx, "dependency", rollout{Root: target.Remote}, nil); e != nil {
			return fmt.Errorf("%s requires %s: %w", project, ref, e)
		}
	}
	return nil
}

type batchHost struct {
	name, file string
	cfg        config
	planned    map[string]string
	skip       map[string]bool
}

func batchGraph(g fleet, aliases []string, selectedProject string, withDeps bool) (config, map[string]*batchHost, error) {
	graph := config{Projects: map[string]project{}}
	hosts := map[string]*batchHost{}
	selected := map[string]bool{}
	for _, alias := range aliases {
		cfg, file, e := g.profile(alias)
		if e != nil {
			return graph, nil, e
		}
		for _, old := range hosts {
			if sameHost(old.cfg, cfg) {
				return graph, nil, fmt.Errorf("%s and %s select the same SSH endpoint", old.name, alias)
			}
		}
		order, e := cfg.order(selectedProject, withDeps)
		if e != nil {
			return graph, nil, e
		}
		hosts[alias] = &batchHost{alias, file, cfg, map[string]string{}, map[string]bool{}}
		for _, name := range order {
			selected[alias+"/"+name] = true
		}
	}
	for alias, host := range hosts {
		deps := map[string]bool{}
		for name, p := range host.cfg.Projects {
			if !selected[alias+"/"+name] {
				continue
			}
			for _, ref := range p.Requires {
				if selected[ref] {
					dep, _, _ := strings.Cut(ref, "/")
					deps[dep] = true
					host.skip[ref] = true
				}
			}
		}
		graph.Projects[alias] = project{Depends: slices.Sorted(maps.Keys(deps))}
	}
	_, err := graph.order("", true)
	return graph, hosts, err
}

func deployFleet(ctx context.Context, file, project string, o deployOptions, cmd *cobra.Command) error {
	if o.hostParallel < 1 || o.hostParallel > 16 {
		return errors.New("--parallel-hosts must be between 1 and 16")
	}
	if o.local || o.envFile != "" || o.replaceEnv {
		return errors.New("use profile-specific env_file and run CI separately before multi-server deployment")
	}
	g := fleetFor(file)
	aliases, e := g.targets(o.targets)
	if e != nil {
		return e
	}
	graph, hosts, e := batchGraph(g, aliases, project, o.withDeps)
	if e != nil {
		return e
	}
	order, _ := graph.order("", true)
	dialog := prompts(cmd)
	dialog.out = cmd.ErrOrStderr()
	var jobs []*job
	var buildLock sync.Mutex
	asJSON := o.jsonOut
	o.jsonOut = false
	o.buildLock = &buildLock
	reports := map[string]string{}
	for _, name := range order {
		host := hosts[name]
		fmt.Fprintf(cmd.ErrOrStderr(), "Preflight %s · %s · %s:%d\n", name, host.cfg.Environment, host.cfg.Server.Host, host.cfg.Server.Port)
		preview := o
		preview.dry = true
		preview.batch = host
		if e := deploy(ctx, host.file, project, preview, dialog); e != nil {
			return fmt.Errorf("preflight %s: %w", name, e)
		}
		jobs = append(jobs, &job{name: name, req: rollout{Release: name}})
		reports[name] = "planned"
	}
	if !o.dry {
		if e := confirmSnapshot(dialog, "DEPLOY "+strings.Join(order, ",")); e != nil {
			return e
		}
		reports, e = runJobs(ctx, graph, jobs, o.hostParallel, func(j *job) error {
			host := hosts[j.name]
			apply := o
			apply.batch = host
			return deploy(ctx, host.file, project, apply, dialog)
		})
	}
	if asJSON {
		return errors.Join(e, json.NewEncoder(cmd.OutOrStdout()).Encode(reports))
	}
	for _, name := range order {
		fmt.Fprintln(cmd.OutOrStdout(), name, "·", reports[name])
	}
	return e
}
