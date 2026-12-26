package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Kourosh37/GoLiveX/internal/ci"
	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"
)

//go:embed remote/deploy.py
var deployScript string

type deployOptions struct {
	parallel                            int
	withDeps                            bool
	envFile                             string
	replaceEnv                          bool
	dry, force, offline, local, require bool
}
type remoteState struct {
	hostInventory
	Layout                          string
	Bindings                        map[string]string
	CPUs                            int
	Memory                          int64
	Private                         bool
	Present                         []string
	EnvStamp                        string
	Platform, Revision, Active, Env string
	Healthy                         bool
	Free                            int64
	Images                          map[string]string
}
type artifact struct {
	ID, Sum     string
	Size, Bytes int64
}
type rollout struct {
	Access                                                *accessRequest
	Workspace                                             []string
	NetworkOwners                                         map[string]string
	Roots                                                 []string
	Layout                                                string
	Bindings                                              map[string]string
	EnvStamp                                              *string
	EnvKeys                                               []string
	EnvPatch                                              assignments
	ReplaceEnv                                            bool
	Root, Domain, Source, Release, Expected, Compose, Env string
	Required, Generate                                    []string
	Routes, Checks                                        []endpoint
	Migration                                             *migration
	Images                                                map[string]string
	Upload                                                artifact
	Offline, Force                                        bool
}
type job struct {
	networks        map[string]any
	patch           assignments
	name, dir, work string
	spec            deployment
	stack           production
	req             rollout
	state           remoteState
	action          string
	refs            map[string]string
	uploads         []artifact
}
type connection struct {
	args []string
	user string
}

func connect(c config, file string) (connection, error) {
	a, e := sshArgs(c, file, false)
	return connection{a, c.Server.User}, e
}

// Frame helper and request separately from binary image data. No secrets in argv.
func (s connection) call(ctx context.Context, action string, r rollout, body io.Reader) (remoteState, error) {
	var result remoteState
	script := hostScript + "\n" + deployScript + "\nserve()\n"
	command := fmt.Sprintf("python3 -I -c 'import sys;exec(sys.stdin.buffer.read(%d))'", len(script))
	if s.user != "root" {
		command = "sudo -n " + command
	}
	payload, e := json.Marshal(struct {
		Action string
		rollout
	}{action, r})
	if e != nil {
		return result, e
	}
	if body == nil {
		body = strings.NewReader("")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh", append(s.args, command)...)
	cmd.Stdin = io.MultiReader(strings.NewReader(script), bytes.NewReader(append(payload, '\n')), body)
	cmd.WaitDelay = 2 * time.Second
	out, e := cmd.Output()
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if e != nil {
		return result, fmt.Errorf("%s failed on %s: check SSH, sudo and Python (%w)", action, r.Root, e)
	}
	var response struct {
		Error string
		State remoteState
	}
	if e = json.Unmarshal(out, &response); e != nil {
		return result, errors.New("invalid deployment response")
	}
	if response.Error != "" {
		return result, errors.New(response.Error)
	}
	return response.State, nil
}

func deployCommand(ctx context.Context, file *string) *cobra.Command {
	var o deployOptions
	cmd := command("deploy [project]", "Build and activate Compose projects over SSH", "deploy --dry-run\n  glx deploy api --require-ci", nil)
	cmd.Args = cobra.MaximumNArgs(1)
	for _, f := range []struct {
		v         *bool
		key, help string
	}{
		{&o.dry, "dry-run", "Inspect without building or applying"},
		{&o.offline, "offline", "Require cached images and skip network-dependent builds"},
		{&o.force, "force", "Recreate unchanged services"},
		{&o.local, "local-ci", "Run full local checks first"},
		{&o.require, "require-ci", "Require a matching successful full run"},
	} {
		cmd.Flags().BoolVar(f.v, f.key, false, f.help)
	}
	cmd.Flags().BoolVar(&o.withDeps, "with-deps", false, "Include dependencies of the selected project")
	cmd.Flags().IntVar(&o.parallel, "parallel", 1, "Maximum concurrent independent activations (1-16)")
	cmd.Flags().StringVar(&o.envFile, "env-file", "", "Merge runtime values from a project .env file during activation")
	cmd.Flags().BoolVar(&o.replaceEnv, "replace-env", false, "Allow replacement of conflicting server values from --env-file")
	cmd.MarkFlagsMutuallyExclusive("local-ci", "require-ci")
	cmd.MarkFlagsMutuallyExclusive("local-ci", "dry-run")
	cmd.RunE = func(c *cobra.Command, args []string) error {
		if o.parallel < 1 || o.parallel > 16 {
			return errors.New("--parallel must be 1–16")
		}
		return deploy(ctx, *file, strings.Join(args, ""), o, prompts(c))
	}
	return cmd
}

func deploy(ctx context.Context, file, project string, o deployOptions, dialog dialogue) error {
	c, e := load(file)
	if e != nil {
		return e
	}
	order, targets, e := c.selectedTargets(file, project, o.withDeps)
	if e != nil {
		return e
	}
	if o.replaceEnv && o.envFile == "" {
		return errors.New("--replace-env requires --env-file")
	}
	if o.envFile != "" {
		if len(targets) != 1 {
			return errors.New("--env-file requires one project")
		}
		if !candidateEnv(o.envFile) {
			return errors.New("expected project-root .env or .env.NAME")
		}
	}
	if !o.dry && !o.offline {
		if e = dialog.requirements(ctx, needsGit(targets), true); e != nil {
			return e
		}
	}
	temp, e := os.MkdirTemp("", "glx-deploy-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(temp)
	var jobs []*job
	owners := map[string]bool{}
	for _, name := range order {
		j := &job{name: name, dir: targets[name], work: filepath.Join(temp, name), refs: map[string]string{}}
		hash, e := ci.Snapshot(ctx, j.dir, j.work)
		if e != nil {
			return e
		}
		j.spec, j.stack, e = c.deployment(j.work, name, owners)
		if e != nil {
			return fmt.Errorf("%s: %w", name, e)
		}
		d := j.spec
		j.req = rollout{Workspace: makeRequest(c, "").Dirs, Root: c.Projects[name].Remote, Domain: c.Proxy.Domain, Source: hash, Release: rand.Text(), Required: d.Required, Generate: d.Generate, Migration: d.Migrations, Routes: d.Routes, Checks: d.Checks, Offline: o.offline, Force: o.force, Images: map[string]string{}}
		for _, n := range order {
			j.req.Roots = append(j.req.Roots, c.Projects[n].Remote)
		}
		if e = j.topology(c); e != nil {
			return fmt.Errorf("%s: %w", name, e)
		}
		jobs = append(jobs, j)
	}
	for _, j := range jobs {
		if o.local {
			if e = ci.Run(ctx, j.name, j.dir, ci.Options{Full: true, Offline: o.offline}); e != nil {
				return e
			}
		}
		if o.local || o.require {
			if e = ci.RequireFull(ctx, j.dir, j.work, j.req.Source, o.offline); e != nil {
				return fmt.Errorf("%s: %w", j.name, e)
			}
		}
	}
	s, e := connect(c, file)
	if e != nil {
		return e
	}
	if e = localDocker(ctx); e != nil {
		return e
	}
	var taken map[string]string
	for _, j := range jobs {
		deps, _ := c.order(j.name, true)
		for _, dep := range deps {
			if _, included := targets[dep]; !included {
				if _, e = s.call(ctx, "dependency", rollout{Root: c.Projects[dep].Remote}, nil); e != nil {
					return fmt.Errorf("%s requires %s: %w", j.name, dep, e)
				}
			}
		}
	}
	if hasPublishedPorts(jobs) {
		st, err := s.call(ctx, "ports", rollout{Roots: makeRequest(c, "").Dirs}, nil)
		if err != nil {
			return err
		}
		taken = st.Ports
	}
	for _, j := range jobs {
		if o.envFile != "" {
			if e = deployEnvironment(ctx, j, s, o); e != nil {
				return e
			}
		}
		j.state, e = s.call(ctx, "inspect", j.req, nil)
		if e != nil {
			return fmt.Errorf("%s: %w", j.name, e)
		}
	}
	if e = allocatePorts(jobs, taken); e != nil {
		return e
	}
	for _, j := range jobs {
		if e = j.validateCompose(ctx); e != nil {
			return fmt.Errorf("%s: %w", j.name, e)
		}
		if e = j.layout(); e != nil {
			return e
		}
		if e = j.plan(ctx, o); e != nil {
			return fmt.Errorf("%s: %w", j.name, e)
		}
		fmt.Printf("%s · %s · %s:%s · %s · source %.12s · %d bytes free · estimated %d images to change (compressed size unknown)\n", j.name, j.action, c.Server.Host, j.req.Root, j.state.Platform, j.req.Source, j.state.Free, len(j.refs))
		if o.dry && len(j.refs) > 0 {
			j.transferEstimate(ctx)
		}
		a := (reviewProject{name: j.name, cfg: c, stack: j.stack}).estimate()
		fmt.Printf("  demand estimate · %.2f CPUs · %d MiB RAM · %d MiB disk · %s\n", a.CPUs, a.MemoryMiB, a.DiskMiB, a.Basis)
		if int64(a.DiskMiB) > j.state.Free>>20 || j.state.Memory > 0 && int64(a.MemoryMiB) > j.state.Memory>>20 {
			fmt.Println("  warning · estimate exceeds available resources")
		}
		fmt.Println("  dependencies", c.deps(j.name), "· private network · data", j.req.Root+"/data", "· existing secrets preserved unless replacement approved")
		for _, name := range slices.Sorted(maps.Keys(j.stack.Services)) {
			svc := j.stack.Services[name]
			for _, port := range svc.Ports {
				fmt.Println("  publish", name, port)
			}
			for _, mount := range svc.Volumes {
				fmt.Println("  persistent", name, mount)
			}
		}
		for _, route := range j.req.Routes {
			fmt.Printf("  %s%s → %s:%d\n", route.Domain, route.Path, route.Service, route.Port)
		}
		for _, network := range slices.Sorted(maps.Keys(j.networks)) {
			fmt.Println("  network", network)
		}
		if len(j.req.Routes) > 0 {
			fmt.Println("  Caddy · automatic TLS may require public network access")
		}
		if j.req.Migration != nil {
			fmt.Println("  Migration configured · verify backup and compatibility before activation")
		}
	}
	if o.dry {
		return nil
	}
	var required int64
	for _, j := range jobs {
		if j.action == "no-op" {
			continue
		}
		if e = j.prepare(ctx, s, temp); e != nil {
			return fmt.Errorf("%s preparation failed before activation: %w", j.name, e)
		}
		for _, a := range j.uploads {
			required += a.Size*2 + a.Bytes
		}
		if required > j.state.Free {
			return errors.New("combined staging and extraction exceed available disk")
		}
	}
	results, err := runJobs(ctx, c, jobs, o.parallel, func(j *job) error {
		for _, dep := range c.deps(j.name) {
			if _, err := s.call(ctx, "dependency", rollout{Root: c.Projects[dep].Remote}, nil); err != nil {
				return fmt.Errorf("dependency %s: %w", dep, err)
			}
		}
		if j.action == "no-op" {
			return nil
		}
		return j.apply(ctx, s, temp)
	})
	fmt.Println("Deployment summary")
	for _, j := range jobs {
		fmt.Println(" ", j.name, results[j.name])
	}
	return err
}

// Validate each project without reading a workstation .env or resolving image tags.
func (j *job) validateCompose(ctx context.Context) error {
	services := maps.Clone(j.stack.Services)
	for name, s := range services {
		if s.Image == "" {
			s.Image = "glx-runtime:preview"
		}
		services[name] = s
	}
	doc := map[string]any{"services": services}
	if len(j.networks) > 0 {
		doc["networks"] = j.networks
	}
	data, e := yaml.Marshal(doc)
	if e != nil {
		return e
	}
	cmd := exec.CommandContext(ctx, "docker", "compose", "-p", "glxpreview", "-f", "-", "config", "--quiet", "--no-interpolate", "--no-env-resolution")
	cmd.Dir = j.work
	cmd.Stdin = bytes.NewReader(data)
	for _, pair := range os.Environ() {
		if !strings.HasPrefix(pair, "COMPOSE_") {
			cmd.Env = append(cmd.Env, pair)
		}
	}
	cmd.Env = append(cmd.Env, "COMPOSE_DISABLE_ENV_FILE=1")
	if e = cmd.Run(); e != nil {
		return fmt.Errorf("check production Compose and local Compose v2 support: %w", e)
	}
	return nil
}

func dockerOutput(ctx context.Context, args ...string) (string, error) {
	b, e := exec.CommandContext(ctx, "docker", args...).Output()
	if e != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("docker %s: %w", args[0], e)
	}
	return strings.TrimSpace(string(b)), nil
}
func localDocker(ctx context.Context) error {
	socket, e := dockerOutput(ctx, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
	if e != nil {
		return e
	}
	if h := os.Getenv("DOCKER_HOST"); h != "" && os.Getenv("DOCKER_CONTEXT") == "" {
		socket = h
	}
	if !strings.HasPrefix(socket, "unix://") && !strings.HasPrefix(socket, "npipe://") {
		return errors.New("deployment requires a local Docker socket")
	}
	return nil
}
func imageID(ctx context.Context, ref, platform string) string {
	id, e := dockerOutput(ctx, "image", "inspect", "--format", "{{.Os}}/{{.Architecture}} {{.Id}}", ref)
	if e != nil || !strings.HasPrefix(id, platform+" ") {
		return ""
	}
	return strings.TrimPrefix(id, platform+" ")
}
func (j *job) plan(ctx context.Context, o deployOptions) error {
	st := j.state
	if st.Platform != "linux/amd64" && st.Platform != "linux/arm64" {
		return errors.New("unsupported host platform")
	}
	j.req.Expected = st.Revision
	same := st.Active == j.req.Source && st.Healthy && len(j.patch) == 0 && st.Layout == j.req.Layout
	for name, v := range j.stack.Services {
		ref := v.Image
		_, build := j.spec.Builds[name]
		if build {
			ref = fmt.Sprintf("glx-build-%x:%s", sha256.Sum256([]byte(st.Platform+":"+name)), j.req.Source)
		}
		id := imageID(ctx, ref, st.Platform)
		if id == "" && o.offline {
			return fmt.Errorf("offline: missing %s image %s", st.Platform, ref)
		}
		if id == "" || id != st.Images[name] || build && o.force && !o.offline {
			j.refs[name] = ref
			same = false
		}
		j.req.Images[name] = id
	}
	if !o.offline {
		for name := range j.refs {
			if _, build := j.spec.Builds[name]; !build {
				continue
			}
			info, e := dockerOutput(ctx, "buildx", "inspect", "default")
			if e != nil || !strings.Contains(info, st.Platform) {
				return fmt.Errorf("default BuildKit builder needs %s support", st.Platform)
			}
			break
		}
	}
	j.action = planAction(st.Active != "", same, o.force)
	if j.action != "no-op" && o.offline && len(j.req.Routes) > 0 {
		return errors.New("offline: routed activation requires TLS network access")
	}
	return ctx.Err()
}

func (j *job) transferEstimate(ctx context.Context) {
	var known int64
	unknown := 0
	seen := map[string]bool{}
	for name := range j.refs {
		id := j.req.Images[name]
		if id == "" {
			unknown++
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		size, e := dockerOutput(ctx, "image", "inspect", "--format", "{{.Size}}", id)
		n, err := strconv.ParseInt(size, 10, 64)
		if e != nil || err != nil {
			unknown++
			continue
		}
		known += n
	}
	fmt.Printf("  local image sizes · %d bytes uncompressed · %d unknown · remote reuse and compression pending\n", known, unknown)
}

func (j *job) prepare(ctx context.Context, s connection, temp string) error {
	for _, name := range slices.Sorted(maps.Keys(j.refs)) {
		ref := j.refs[name]
		if b, build := j.spec.Builds[name]; build && !j.req.Offline {
			args := []string{"buildx", "build", "--builder", "default", "--load", "--platform", j.state.Platform, "-t", ref, "-f", filepath.Join(j.work, b.Context, b.Dockerfile)}
			if b.Target != "" {
				args = append(args, "--target", b.Target)
			}
			fmt.Println("Building", j.name, name, j.state.Platform)
			if _, e := dockerOutput(ctx, append(args, filepath.Join(j.work, b.Context))...); e != nil {
				return fmt.Errorf("check BuildKit and %s support: %w", j.state.Platform, e)
			}
		} else if j.req.Images[name] != "" {
			continue
		} else {
			if _, e := dockerOutput(ctx, "pull", "--platform", j.state.Platform, ref); e != nil {
				return e
			}
		}
		id := imageID(ctx, ref, j.state.Platform)
		if id == "" {
			return fmt.Errorf("missing target image %s", ref)
		}
		j.req.Images[name] = id
	}
	// Include locally cached target images from older releases and other projects.
	inventory, e := s.call(ctx, "inventory", j.req, nil)
	if e != nil {
		return e
	}
	seen := map[string]bool{}
	for _, id := range inventory.Images {
		seen[id] = true
	}
	var space int64
	for name, id := range j.req.Images {
		v := j.stack.Services[name]
		v.Image = "glx-runtime:" + strings.TrimPrefix(id, "sha256:")
		j.stack.Services[name] = v
		if seen[id] {
			continue
		}
		seen[id] = true
		a, e := packImage(ctx, id, temp)
		if e != nil {
			return e
		}
		space += a.Size*2 + a.Bytes
		if space > inventory.Free {
			return errors.New("insufficient target disk space")
		}
		fmt.Printf("%s · %s · measured %d compressed bytes\n", j.name, name, a.Bytes)
		j.uploads = append(j.uploads, a)
	}
	doc := map[string]any{"services": j.stack.Services}
	if len(j.networks) > 0 {
		doc["networks"] = j.networks
	}
	data, e := yaml.Marshal(doc)
	if e != nil {
		return e
	}
	j.req.Compose = string(data)
	return nil
}

func archiveName(temp, id string) string {
	return filepath.Join(temp, strings.TrimPrefix(id, "sha256:")+".gz")
}

type counter int64

func (n *counter) Write(p []byte) (int, error) { *n += counter(len(p)); return len(p), nil }
func packImage(ctx context.Context, id, temp string) (artifact, error) {
	a := artifact{ID: id}
	f, e := os.Create(archiveName(temp, id))
	if e != nil {
		return a, e
	}
	h := sha256.New()
	z := gzip.NewWriter(io.MultiWriter(f, h))
	var size counter
	cmd := exec.CommandContext(ctx, "docker", "image", "save", id)
	cmd.Stdout = io.MultiWriter(z, &size)
	if e = errors.Join(cmd.Run(), z.Close(), f.Close()); e != nil {
		return a, fmt.Errorf("save image: %w", e)
	}
	info, e := os.Stat(f.Name())
	if e != nil {
		return a, e
	}
	a.Sum = fmt.Sprintf("%x", h.Sum(nil))
	a.Bytes = info.Size()
	a.Size = int64(size)
	return a, nil
}

type uploadProgress struct {
	start, last time.Time
	total, n    int64
}

func (p *uploadProgress) Write(b []byte) (int, error) {
	p.n += int64(len(b))
	if time.Since(p.last) > time.Second || p.n == p.total {
		elapsed := time.Since(p.start)
		speed := float64(p.n) / elapsed.Seconds()
		fmt.Fprintf(os.Stderr, "%d/%d bytes · %.1f MiB/s · ETA %.1fs · elapsed %s\n", p.n, p.total, speed/(1<<20), float64(p.total-p.n)/speed, elapsed.Round(time.Millisecond))
		p.last = time.Now()
	}
	return len(b), nil
}
func (j *job) apply(ctx context.Context, s connection, temp string) error {
	for _, a := range j.uploads {
		r := j.req
		r.Upload = a
		var err error
		for attempt := 0; attempt < 3; attempt++ {
			if attempt > 0 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Second << attempt):
				}
			}
			f, e := os.Open(archiveName(temp, a.ID))
			if e != nil {
				return e
			}
			_, err = s.call(ctx, "upload", r, io.TeeReader(f, &uploadProgress{start: time.Now(), total: a.Bytes}))
			f.Close()
			if err == nil {
				break
			}
		}
		if err != nil {
			return err
		}
	}
	req := j.req
	req.EnvPatch = j.patch
	_, e := s.call(ctx, "activate", req, nil)
	return e
}
