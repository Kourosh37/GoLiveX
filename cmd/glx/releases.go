package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Kourosh37/GoLiveX/internal/ci"
	"github.com/spf13/cobra"
)

type releaseInfo struct {
	Release, Source, Commit, Status, Migration, Previous, Strategy, Health string
	Images                                                                 map[string]string
	Created, Duration, Transferred                                         int64
}

func fingerprint(value any) string {
	data, _ := json.Marshal(value)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
func previewAlias(root, release, service string) string {
	return fmt.Sprintf("glx-%.20x", sha256.Sum256([]byte(root+"/"+release+"/"+service)))
}
func (j *job) releasePlan(ctx context.Context, o deployOptions) error {
	if b, e := exec.CommandContext(ctx, "git", "-C", j.dir, "rev-parse", "--verify", "HEAD").Output(); e == nil && j.promotion == nil {
		j.commit = strings.TrimSpace(string(b))
	}
	j.req.AutoRollback = o.autoRollback
	j.req.Strategy = o.strategy
	if j.req.Strategy == "" {
		j.req.Strategy = "recreate"
	}
	layout := map[string]any{}
	for name, s := range j.stack.Services {
		layout[name] = []any{s.Volumes, s.Ports, s.Networks}
		if j.req.Strategy != "recreate" {
			routed := slices.ContainsFunc(j.req.Routes, func(r endpoint) bool { return r.Service == name })
			checked := slices.ContainsFunc(j.req.Checks, func(r endpoint) bool { return r.Service == name })
			if !routed || !checked || len(s.Ports)+len(s.Volumes)+len(s.Depends)+len(j.stack.Networks)+len(j.req.NetworkOwners) > 0 || j.spec.Migrations != nil {
				return errors.New("blue-green and rolling require independent, stateless, routed services with HTTP checks, no published ports, shared networks or migrations")
			}
		}
	}
	j.req.Compatibility = fingerprint([]any{layout, j.req.Routes, j.req.Required, j.req.Generate})
	if m := j.spec.Migrations; m != nil {
		files := map[string]string{}
		for _, p := range m.Paths {
			found := false
			for name, h := range j.manifest {
				if name == p || strings.HasPrefix(name, p+"/") {
					files[name] = h
					found = true
				}
			}
			if !found {
				return fmt.Errorf("migration path %s has no captured files", p)
			}
		}
		if len(m.Paths) == 0 {
			files = j.manifest
		}
		j.req.MigrationID = fingerprint([]any{m, files})
	}
	return nil
}
func deployJSON(jobs []*job, results map[string]string) error {
	type summary struct {
		Project, Action, Result, Strategy string
		Bytes                             int64
		Ports                             map[string]string
		Routes                            []endpoint
	}
	var rows []summary
	for _, j := range jobs {
		rows = append(rows, summary{j.name, j.action, results[j.name], j.req.Strategy, j.req.Transferred, j.req.Bindings, j.req.Routes})
	}
	return json.NewEncoder(os.Stdout).Encode(rows)
}

func addReleaseCommands(root *cobra.Command, ctx context.Context, file *string) {
	releases := command("releases [project]", "Show release history", "releases api", nil)
	release := command("release", "Inspect a deployment", "release info api ID", nil)
	recovery := command("recovery", "Review or recover interrupted activations", "recovery status", nil)
	cache := command("cache", "Inspect verified image chunks", "cache status", nil)
	root.AddCommand(releases, release, recovery, cache)
	for _, op := range []struct {
		parent            *cobra.Command
		action, use, desc string
		write             bool
	}{
		{nil, "history", "", "", false}, {release, "info", "info project id", "Inspect release metadata", false},
		{releases, "prune", "prune project", "Remove old release records while retaining rollback candidates", true},
		{root, "rollback", "rollback project", "Restore a compatible release using local host images", true},
		{root, "diff", "diff project", "Compare captured inputs with the active deployment", false},
		{recovery, "status", "status [project]", "Inspect interrupted activations", false},
		{recovery, "resume", "resume project", "Resume after a completed migration or container failure", true},
		{recovery, "abort", "abort project", "Restore the compatible prior release", true},
		{cache, "cache-status", "status", "Show transfer cache usage", false}, {cache, "cache-clean", "clean", "Remove eligible transfer chunks", true},
	} {
		cmd := releases
		if op.parent != nil {
			cmd = command(op.use, op.desc, op.use, nil)
			op.parent.AddCommand(cmd)
		}
		var dry, yes, remote, asJSON, undo bool
		var target, env string
		var keep, limit, days int
		isCache := op.parent == cache
		switch {
		case isCache:
			cmd.Args = cobra.NoArgs
			cmd.Flags().BoolVar(&remote, "remote", false, "Use the server cache")
			if op.write {
				cmd.Flags().IntVar(&days, "older-than", 7, "Minimum age in days")
			}
		case op.action == "history" || op.action == "status":
			cmd.Args = cobra.MaximumNArgs(1)
			cmd.Flags().IntVar(&limit, "limit", 20, "Maximum number per project")
		case op.action == "info":
			cmd.Args = cobra.ExactArgs(2)
		default:
			cmd.Args = cobra.ExactArgs(1)
		}
		if op.action == "diff" {
			cmd.Flags().StringVar(&env, "env-file", "", "Compare runtime values by key name")
		}
		if op.action == "rollback" {
			cmd.Flags().StringVar(&target, "to", "", "Exact release ID")
			cmd.Flags().BoolVar(&undo, "migration-rollback", false, "Run reviewed rollback command for the latest migration")
		}
		if op.action == "prune" {
			cmd.Flags().IntVar(&keep, "keep", 5, "Retain at least this many latest releases")
		}
		if op.write {
			cmd.Flags().BoolVar(&dry, "dry-run", false, "Preview only")
			cmd.Flags().BoolVar(&yes, "yes", false, "Approve displayed operations")
		}
		cmd.Flags().BoolVar(&asJSON, "json", false, "Print structured results")
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			if days < 0 || days > 36500 || limit < 0 || keep < 0 {
				return errors.New("invalid retention or limit")
			}
			out := cmd.OutOrStdout()
			if op.action == "info" {
				target = args[1]
			}
			if target != "" && !label.MatchString(target) {
				return errors.New("invalid release ID")
			}
			var c config
			var s connection
			var err error
			names := []string{""}
			if !isCache || remote {
				c, err = load(*file)
				if err != nil {
					return err
				}
				s, err = connect(c, *file)
				if err != nil {
					return err
				}
				if !isCache {
					name := ""
					if len(args) > 0 {
						name = args[0]
					}
					names, err = c.order(name, false)
					if err != nil {
						return err
					}
				}
			}
			results := map[string]any{}
			for _, n := range names {
				r := rollout{Root: c.Projects[n].Remote, Domain: c.Proxy.Domain, Target: target, Dry: true, Days: days, Keep: keep, UndoMigration: undo}
				if undo {
					p, e := loadReview(ctx, *file, n, true)
					if e != nil {
						return e
					}
					if p.specErr != nil {
						return p.specErr
					}
					r.Migration = p.spec.Migrations
					if r.Migration == nil || r.Migration.Rollback == "" {
						return errors.New("configure migrations.rollback in the active source first")
					}
				}
				run := func() (remoteState, error) {
					if isCache && !remote {
						data, e := localCache(op.write && !r.Dry, days)
						return remoteState{Cache: data}, e
					}
					return s.call(ctx, op.action, r, nil)
				}
				st, e := run()
				if e != nil {
					return e
				}
				if op.action == "diff" {
					if e = sourceDiff(ctx, *file, n, c, s, env, &st); e != nil {
						return e
					}
				}
				if limit > 0 && len(st.Records) > limit {
					st.Records = st.Records[:limit]
				}
				if isCache {
					st.Report = []string{fmt.Sprintf("%d cached chunks · %d bytes", st.Cache.Count, st.Cache.Bytes)}
				}
				results[n] = map[string]any{"releases": st.Records, "report": st.Report, "cache": st.Cache}
				if !asJSON || op.write && !dry {
					w := out
					if asJSON {
						w = cmd.ErrOrStderr()
					}
					for _, line := range st.Report {
						fmt.Fprintln(w, n, line)
					}
					for _, v := range st.Records {
						fmt.Fprintf(w, "%s %s · %s · %.12s · %s · migration %s · %d bytes · %d ms · %s\n", n, v.Release, v.Status, v.Commit, v.Health, v.Migration, v.Transferred, v.Duration, time.Unix(v.Created, 0).UTC().Format(time.RFC3339))
						if op.action == "info" {
							fmt.Fprintln(w, "source", v.Source, "images", v.Images, "previous", v.Previous, "strategy", v.Strategy)
						}
					}
				}
				if op.write && !dry {
					if !yes {
						if e = prompts(cmd).approve(ctx, "Apply the displayed "+op.action+" operation?"); e != nil {
							return e
						}
					}
					if undo {
						if e = prompts(cmd).approve(ctx, "Database changes may destroy data. Verified a backup and approve the migration rollback?"); e != nil {
							return e
						}
					}
					r.Expected = st.Revision
					r.Dry = false
					if _, e = run(); e != nil {
						return e
					}
					if !asJSON {
						fmt.Fprintln(out, "✓", op.action, "completed")
					}
				}
			}
			if asJSON {
				return json.NewEncoder(out).Encode(results)
			}
			return nil
		}
	}
}

func sourceDiff(ctx context.Context, file, name string, c config, s connection, env string, st *remoteState) error {
	paths, e := ciTargets(file, name, true, true)
	if e != nil {
		return e
	}
	dir := paths[name]
	work, e := os.MkdirTemp("", "glx-diff-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(work)
	hash, m, e := ci.DeploymentSnapshot(ctx, dir, work)
	if e != nil {
		return e
	}
	d, p, e := c.deployment(work, name, map[string]bool{})
	if e != nil {
		return e
	}
	j := job{name: name, dir: dir, spec: d, stack: p, manifest: m, req: rollout{Root: c.Projects[name].Remote, Routes: d.Routes, Checks: d.Checks, Required: d.Required, Generate: d.Generate}}
	if e = j.topology(c); e != nil {
		return e
	}
	if e = j.releasePlan(ctx, deployOptions{}); e != nil {
		return e
	}
	st.Report = append(st.Report, fmt.Sprintf("source changed: %t · routing/storage/ports or environment contract changed: %t", hash != st.Active, j.req.Compatibility != st.Compatibility))
	if st.Manifest == nil {
		st.Report = append(st.Report, "previous file manifest unavailable")
	} else {
		for _, k := range slices.Sorted(maps.Keys(m)) {
			if old, ok := st.Manifest[k]; !ok {
				st.Report = append(st.Report, fmt.Sprintf("added %q", k))
			} else if old != m[k] {
				st.Report = append(st.Report, fmt.Sprintf("modified %q", k))
			}
		}
		for _, k := range slices.Sorted(maps.Keys(st.Manifest)) {
			if _, ok := m[k]; !ok {
				st.Report = append(st.Report, fmt.Sprintf("deleted %q", k))
			}
		}
	}
	if env != "" {
		if !candidateEnv(env) {
			return errors.New("expected project-root environment file")
		}
		values, e := readAssignments(dir, env)
		if e != nil {
			return e
		}
		remote, e := s.call(ctx, "pull", j.req, nil)
		if e != nil {
			return e
		}
		old, e := parseAssignments(remote.Env, false)
		if e != nil {
			return e
		}
		for _, k := range slices.Sorted(maps.Keys(values)) {
			if values[k] != old[k] {
				st.Report = append(st.Report, "environment differs: "+k)
			}
		}
	}
	st.Report = append(st.Report, fmt.Sprintf("migration inputs changed: %t · pending database operations unknown", j.req.MigrationID != st.MigrationID))
	if localDocker(ctx) != nil {
		st.Report = append(st.Report, "Docker unavailable · layers and upload unknown")
		return nil
	}
	for _, service := range slices.Sorted(maps.Keys(p.Services)) {
		ref := p.Services[service].Image
		if ref == "" {
			ref = buildReference(st.Platform, service, hash)
		}
		id := imageID(ctx, ref, st.Platform)
		if id == "" {
			st.Report = append(st.Report, service+" · new image unavailable locally · layers and upload unknown")
			continue
		}
		if id == st.Images[service] {
			st.Report = append(st.Report, service+" · same image ID")
			continue
		}
		text, err := dockerOutput(ctx, "image", "inspect", "--format", "{{json .RootFS.Layers}}", id)
		var layers []string
		if err != nil || json.Unmarshal([]byte(text), &layers) != nil {
			st.Report = append(st.Report, service+" · layers unknown")
			continue
		}
		count := 0
		for _, l := range layers {
			if slices.Contains(st.Layers, l) {
				count++
			}
		}
		estimate := "compressed upload unknown"
		if dir, err := cacheDir(); err == nil {
			if data, err := os.ReadFile(filepath.Join(dir, "image-"+fingerprint(id))); err == nil {
				var a artifact
				if json.Unmarshal(data, &a) == nil && a.ID == id {
					probe, err := s.call(ctx, "estimate", rollout{Upload: a}, nil)
					if err != nil {
						return err
					}
					estimate = fmt.Sprintf("estimated upload %d bytes", probe.ArchiveBytes)
				}
			}
		}
		st.Report = append(st.Report, fmt.Sprintf("%s · %d/%d layers match the active stack · %s", service, count, len(layers), estimate))
	}
	return nil
}
