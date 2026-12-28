package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Kourosh37/GoLiveX/internal/analyze"
	"github.com/Kourosh37/GoLiveX/internal/console"
	"github.com/Kourosh37/GoLiveX/internal/dockerize"
	"github.com/spf13/cobra"
)

type generation struct {
	dockerize.Options
	dry, yes, force, verify, network bool
	timeout                          time.Duration
}

func dockerizeCommand(ctx context.Context) *cobra.Command {
	var g generation
	c := command("dockerize [directory]", "Plan and generate Docker and deployment files", "dockerize --dry-run\n  glx dockerize ./backend --port 8080 --health /health --verify", nil)
	c.Args = cobra.MaximumNArgs(1)
	f := c.Flags()
	f.BoolVar(&g.dry, "dry-run", false, "Preview the generated files without writing or starting Docker")
	f.BoolVarP(&g.yes, "yes", "y", false, "Approve project file changes only")
	f.BoolVar(&g.force, "force", false, "Allow replacement of the displayed conflicting files")
	f.BoolVar(&g.Dev, "dev", false, "Also generate a local development Compose file")
	f.BoolVar(&g.Postgres, "postgres", false, "Add managed PostgreSQL and provide DATABASE_URL")
	f.BoolVar(&g.Redis, "redis", false, "Add managed Redis and provide REDIS_URL")
	f.StringVar(&g.Runtime, "runtime", "", "Choose node, go, python, static, dotnet, java, php, ruby, rust or deno")
	f.StringVar(&g.Version, "version", "", "Override the runtime version, for example 3.12")
	f.StringVar(&g.Start, "start", "", "Override runtime command with literal arguments")
	f.IntVar(&g.Port, "port", 0, "Internal HTTP port")
	f.StringVar(&g.Health, "health", "", "Readiness path for GET requests")
	f.StringVar(&g.Storage, "storage", "", "Durable application directory under /app/")
	f.BoolVar(&g.verify, "verify", false, "Build and check trusted sources with disposable services before writing")
	f.BoolVar(&g.network, "allow-build-network", false, "Allow build steps to access the network for dependencies")
	f.DurationVar(&g.timeout, "timeout", 10*time.Minute, "Verification deadline")
	c.MarkFlagsMutuallyExclusive("dry-run", "verify")
	c.RunE = func(c *cobra.Command, args []string) error {
		if g.network && !g.verify {
			return errors.New("--allow-build-network requires --verify")
		}
		if g.timeout <= 0 {
			return errors.New("use a positive verification timeout")
		}
		dir := "."
		if len(args) > 0 {
			dir = args[0]
		}
		return generate(ctx, dir, g, prompts(c))
	}
	return c
}

func generate(ctx context.Context, dir string, g generation, d dialogue) error {
	dir, e := filepath.Abs(dir)
	if e != nil {
		return e
	}
	dir, e = filepath.EvalSymlinks(dir)
	if e != nil {
		return e
	}
	scan := console.Start(d.out, "Inspecting project")
	r, e := analyze.Scan(ctx, dir, false)
	scan.Finish(e == nil)
	if e != nil {
		return e
	}
	files := map[string]bool{}
	entries, e := os.ReadDir(dir)
	if e != nil {
		return e
	}
	for _, entry := range entries {
		if entry.IsDir() {
			files[entry.Name()+"/"] = true
		} else if entry.Type().IsRegular() {
			files[entry.Name()] = true
		}
	}
	if len(r.Projects) > 0 {
		for _, fact := range r.Projects[0].Facts {
			if fact.Name == "wsgi.py" {
				for _, file := range fact.Evidence {
					files[file] = true
				}
			}
		}
	}
	p, e := dockerize.New(r, files, g.Options)
	if e != nil {
		return e
	}
	fmt.Fprintf(d.out, "%s · %s · HTTP %d%s · %s\n", console.Color(d.out, "1;96", "GoLiveX"), p.Runtime, p.Port, p.Health, dir)
	for _, note := range p.Notes {
		fmt.Fprintln(d.out, console.Color(d.out, "33", "!"), note)
	}
	changes, e := preview(dir, p.Files, d.out, g.dry)
	if e != nil {
		return e
	}
	stage, e := os.MkdirTemp("", "glx-recipe-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(stage)
	for name, text := range p.Files {
		if e = os.WriteFile(filepath.Join(stage, name), []byte(text), 0600); e != nil {
			return e
		}
	}
	_, stack, e := parseDeploy(stage, "", map[string]bool{})
	if e != nil {
		return fmt.Errorf("generated configuration rejected: %w", e)
	}
	if g.dry {
		fmt.Fprintln(d.out, "✓ Deployment schema valid")
	}
	if g.verify {
		fmt.Fprintln(d.out, "Verification runs trusted project code. Docker keeps images and build cache.")
		if g.network {
			fmt.Fprintln(d.out, "Build commands may download dependencies and send data externally. Download size depends on the package manager.")
		}
	}
	if g.dry {
		return nil
	}
	if len(changes) > 0 {
		for _, v := range changes {
			if v.before != nil && !g.force {
				return fmt.Errorf("%s differs. Original preserved. Review with --dry-run and use --force to allow replacement", v.name)
			}
		}
		if !g.yes {
			if e = d.approve(ctx, "Apply the displayed file changes?"); e != nil {
				return e
			}
		}
	}
	if g.verify {
		if e = d.requirements(ctx, inGit(dir), false); e != nil {
			return e
		}
		if e = verifyDocker(ctx, dir, p, stack, g, d); e != nil {
			return e
		}
	}
	if len(changes) > 0 {
		if e = writeChanges(ctx, dir, changes); e != nil {
			return e
		}
		fmt.Fprintf(d.out, console.Color(d.out, "1;92", "✓")+" Wrote %d files. Review generated settings and supply runtime keys before deploying.\n", len(changes))
	}
	if !g.verify {
		if _, lookupErr := exec.LookPath("docker"); lookupErr != nil {
			fmt.Fprintln(d.out, "Docker CLI not found. The files are ready, but building and running them requires a local Docker engine.")
			if e = d.approve(ctx, "Review local installation options now?"); e == nil {
				return d.requirements(ctx, inGit(dir), false)
			} else if !errors.Is(e, errDeclined) {
				return e
			}
			fmt.Fprintln(d.out, "Installation skipped. Run glx doctor --install when ready.")
		}
	}
	return nil
}

type fileChange struct {
	name          string
	before, after []byte
}

func existing(file string) ([]byte, error) {
	info, e := os.Lstat(file)
	if os.IsNotExist(e) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, fmt.Errorf("refusing non-regular or oversized destination %s", file)
	}
	return os.ReadFile(file)
}
func preview(dir string, files map[string]string, out io.Writer, full bool) ([]fileChange, error) {
	var changes []fileChange
	var create, replace []string
	for _, name := range slices.Sorted(maps.Keys(files)) {
		old, e := existing(filepath.Join(dir, name))
		if e != nil {
			return nil, e
		}
		next := []byte(files[name])
		if bytes.Equal(old, next) {
			continue
		}
		changes = append(changes, fileChange{name, old, next})
		if !full {
			if old == nil {
				create = append(create, name)
			} else {
				replace = append(replace, name)
			}
			continue
		}
		if old == nil {
			fmt.Fprintln(out, "--- /dev/null")
		} else {
			fmt.Fprintf(out, "--- %s\n- [existing contents hidden · %d bytes]\n", name, len(old))
		}
		fmt.Fprintln(out, "+++", name)
		for _, line := range strings.Split(strings.TrimSuffix(files[name], "\n"), "\n") {
			fmt.Fprintln(out, "+"+line)
		}
	}
	if len(create) > 0 {
		fmt.Fprintln(out, console.Color(out, "36", "Create"), strings.Join(create, ", "))
	}
	if len(replace) > 0 {
		fmt.Fprintln(out, console.Color(out, "33", "Replace"), strings.Join(replace, ", "))
	}
	if len(changes) == 0 {
		fmt.Fprintln(out, "✓ No file changes")
	}
	return changes, nil
}

// Keep old inodes in a private directory on the same filesystem until all
// replacements succeed. Never truncate an existing or concurrently created file.
func writeChanges(ctx context.Context, dir string, changes []fileChange) (err error) {
	stage, e := os.MkdirTemp(dir, ".glx-write-")
	if e != nil {
		return e
	}
	var moved, written []string
	defer func() {
		if err != nil {
			var rollback error
			for _, n := range written {
				rollback = errors.Join(rollback, os.Remove(filepath.Join(dir, n)))
			}
			for _, n := range moved {
				rollback = errors.Join(rollback, os.Link(filepath.Join(stage, "old-"+n), filepath.Join(dir, n)))
			}
			if rollback != nil {
				err = errors.Join(err, fmt.Errorf("recover originals from %s: %w", stage, rollback))
				return
			}
		}
		err = errors.Join(err, os.RemoveAll(stage))
	}()
	for _, v := range changes {
		if e = os.WriteFile(filepath.Join(stage, v.name), v.after, 0600); e != nil {
			return e
		}
	}
	for _, v := range changes {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		dst := filepath.Join(dir, v.name)
		old, e := existing(dst)
		if e != nil {
			return e
		}
		if (old == nil) != (v.before == nil) || !bytes.Equal(old, v.before) {
			return fmt.Errorf("%s changed since preview; retry", v.name)
		}
		if old != nil {
			if e = os.Rename(dst, filepath.Join(stage, "old-"+v.name)); e != nil {
				return e
			}
			moved = append(moved, v.name)
		}
		if e = os.Link(filepath.Join(stage, v.name), dst); e != nil {
			return e
		}
		written = append(written, v.name)
	}
	return nil
}
