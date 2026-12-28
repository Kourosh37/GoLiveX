package main

import (
	"bytes"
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
	"sync"
	"time"

	"github.com/Kourosh37/GoLiveX/internal/acquire"
	"github.com/Kourosh37/GoLiveX/internal/ci"
	"github.com/Kourosh37/GoLiveX/internal/console"
	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"
)

//go:embed remote/deploy.py
var deployScript string

//go:embed remote/operations.py
var operationsScript string

type deployOptions struct {
	account        *hubAccount
	adoptionConfig string
	adoption       string
	beforeActivate func() error

	targets                             []string
	hostParallel                        int
	promotion                           *promotion
	confirm                             string
	batch                               *batchHost
	buildLock                           *sync.Mutex
	serverOffline                       bool
	autoRollback, jsonOut               bool
	strategy                            string
	resume                              bool
	parallel                            int
	withDeps                            bool
	envFile                             string
	replaceEnv                          bool
	dry, force, offline, local, require bool
}
type remoteState struct {
	NeedsAccount, Runner, HubReserved         bool
	Instances                                 []hubRequest
	Findings                                  []securityFinding
	Observations                              []json.RawMessage
	Commit                                    string
	BackupID, Filename, Checksum              string
	Metadata                                  json.RawMessage
	Ubuntu                                    string
	Layers                                    []string
	ArchiveBytes                              int64
	Records                                   []releaseInfo
	Report                                    []string
	Manifest                                  map[string]string
	Keys                                      []string
	ActiveRelease, MigrationID, Compatibility string
	Missing                                   map[string]bool
	Loaded                                    bool
	Cache                                     cacheReport
	Certs                                     map[string]certStatus
	Clock                                     int64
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
	Chunks      []imageChunk
	ID, Sum     string
	Size, Bytes int64
}
type rollout struct {
	Recovery                                                      *recoverySpec           `json:",omitempty"`
	Account                                                       *hubAccount             `json:",omitempty"`
	Hub                                                           *hubRequest             `json:",omitempty"`
	ExternalNetworks                                              []string                `json:",omitempty"`
	Adopt                                                         *adoptRequest           `json:",omitempty"`
	Adoption                                                      string                  `json:",omitempty"`
	Security                                                      *securityRequest        `json:",omitempty"`
	Observation                                                   *observation            `json:",omitempty"`
	Snapshot                                                      *snapshotRequest        `json:",omitempty"`
	ProjectName                                                   string                  `json:",omitempty"`
	Ops                                                           *operation              `json:",omitempty"`
	Databases                                                     map[string]databaseSpec `json:",omitempty"`
	output                                                        io.Writer
	Bundle                                                        []bundleFile
	AutoRollback, UndoMigration                                   bool
	Strategy, Commit, MigrationID, Compatibility, Target, Preview string
	Manifest                                                      map[string]string `json:",omitempty"`
	Keep                                                          int
	Transferred                                                   int64
	Days                                                          int
	Dry                                                           bool
	Cert                                                          *certPayload `json:",omitempty"`
	Access                                                        *accessRequest
	Workspace                                                     []string
	NetworkOwners                                                 map[string]string
	Roots                                                         []string
	Layout                                                        string
	Bindings                                                      map[string]string
	EnvStamp                                                      *string
	EnvKeys                                                       []string
	EnvPatch                                                      assignments
	ReplaceEnv                                                    bool
	Root, Domain, Source, Release, Expected, Compose, Env         string
	Required, Generate                                            []string
	Routes, Checks                                                []endpoint
	Migration                                                     *migration
	Images                                                        map[string]string
	Upload                                                        artifact
	Offline, Force                                                bool
}
type job struct {
	promotion       *promotion
	cachedOnly      bool
	manifest        map[string]string
	commit          string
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
	var script string
	upload := action == "missing" || action == "chunks" || action == "assemble"
	if upload {
		script = transferHelper()
	} else {
		script = hostScript + "\n" + deployScript + "\n"
		if action == "adopt" {
			script += adoptScript
		} else if action == "observe" {
			script += observationScript
		} else if action == "security" {
			script += securityScript
		} else {
			script += operationsScript + "\n" + snapshotScript
		}
		if r.Recovery != nil {
			script += "\n" + recoveryScript
		}
		script += "\nserve()\n"
	}
	bootstrap := fmt.Sprintf("import sys;helper=sys.stdin.buffer.read(%d);exec(helper)", len(script))
	if upload {
		bootstrap = fmt.Sprintf("import gzip,sys;exec(gzip.decompress(sys.stdin.buffer.read(%d)))", len(script))
	}
	command := "python3 -I -c '" + bootstrap + "'"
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
	var sending *console.Progress
	if body != nil {
		name := "backup"
		var size int64
		if r.Recovery != nil {
			size = r.Recovery.Size
		} else if r.Snapshot != nil {
			size = r.Snapshot.Size
		} else if r.Ops != nil {
			size = r.Ops.Size
		} else if action == "bundle" {
			name = "offline bundle"
			for _, file := range r.Bundle {
				size += file.Size
			}
		}
		if size > 0 {
			sending = console.Start(os.Stderr, "Sending "+name)
			defer sending.Close()
			body = io.TeeReader(body, &uploadProgress{meter: sending, name: name, total: size, start: time.Now()})
		}
	}
	if body == nil {
		body = strings.NewReader("")
	}
	timeout := 30 * time.Minute
	if r.Recovery != nil || r.Adopt != nil || r.Snapshot != nil || r.Ops != nil && r.Ops.Follow {
		timeout = 24 * time.Hour
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh", append(s.args, command)...)
	if r.Ops != nil && r.Ops.Local {
		bootstrap = "local_mode=True;" + bootstrap
		cmd = exec.CommandContext(ctx, "python3", "-I", "-c", bootstrap)
	}
	cmd.Stdin = io.MultiReader(strings.NewReader(script), bytes.NewReader(append(payload, '\n')), body)
	cmd.WaitDelay = 2 * time.Second
	stdout, e := cmd.StdoutPipe()
	if e != nil {
		return result, e
	}
	if e = cmd.Start(); e != nil {
		return result, e
	}
	var response struct {
		Error, Step, Line string
		TransferTotal     int64
		Data              []byte
		State             remoteState
	}
	var meter *console.Progress
	if r.output == nil && action != "chunks" && action != "bundle" {
		label := strings.ReplaceAll(action, "-", " ")
		switch action {
		case "missing":
			label = "checking cached layers"
		case "assemble":
			label = "loading image"
		case "hub-image":
			label = "resolving image"
		case "activate":
			label = "activating release"
		}
		meter = console.Start(os.Stderr, "Server · "+label)
		defer meter.Close()
	}
	var remoteLayers layerProgress
	var receiving *downloadMeter
	decoder := json.NewDecoder(stdout)
	start := time.Now()
	for {
		response.Step, response.Line, response.Data = "", "", nil
		if e = decoder.Decode(&response); e != nil || response.Step == "" && response.Line == "" && response.Data == nil {
			break
		}
		if response.Data != nil || response.Line != "" {
			if r.output == nil {
				cancel()
				cmd.Wait()
				return result, errors.New("unexpected stream")
			}
			binary := response.Data != nil
			if binary && receiving == nil {
				receiving = &downloadMeter{meter: console.Start(os.Stderr, "Downloading"), total: response.TransferTotal}
				defer receiving.meter.Close()
			}
			if response.Line != "" {
				response.Data = []byte(response.Line)
			}
			if _, err := r.output.Write(response.Data); err != nil {
				cancel()
				cmd.Wait()
				return result, err
			}
			if binary {
				receiving.Write(response.Data)
			}
			continue
		}
		if action == "hub-image" {
			if response.Step == "Downloading image" {
				remoteLayers = layerProgress{}
			} else if remoteLayers != nil {
				remoteLayers.display(meter, response.Step)
				continue
			}
		}
		if sending != nil || receiving != nil {
			continue
		}
		if meter != nil {
			meter.Set(response.Step, 0, 0)
			continue
		}
		fmt.Fprintf(os.Stderr, "%s · %s · %s elapsed\n", r.Root, response.Step, time.Since(start).Round(time.Millisecond))
	}
	_, _ = io.Copy(io.Discard, stdout)
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if waitErr != nil {
		if r.Ops != nil && r.Ops.Local {
			return result, fmt.Errorf("local database transfer needs Python 3 and Docker Compose: %w", waitErr)
		}
		return result, fmt.Errorf("%s failed on %s: check SSH, sudo and Python (%w)", action, r.Root, waitErr)
	}
	if e != nil {
		return result, errors.New("invalid deployment response")
	}
	if response.Error != "" {
		return result, errors.New(response.Error)
	}
	if receiving != nil {
		receiving.finish(true)
	}
	sending.Finish(true)
	meter.Finish(true)
	return response.State, nil
}

func deployCommand(ctx context.Context, file *string) *cobra.Command {
	var o deployOptions
	cmd := command("deploy [project]", "Build and activate Compose projects over SSH", "deploy --dry-run\n  glx deploy api --require-ci", nil)
	cmd.Args = cobra.MaximumNArgs(1)
	cmd.Flags().StringSliceVar(&o.targets, "targets", nil, "Comma-separated server names or @environment")
	cmd.Flags().IntVar(&o.hostParallel, "parallel-hosts", 2, "Maximum simultaneous server deployments (1–16)")
	for _, f := range []struct {
		v         *bool
		key, help string
	}{
		{&o.dry, "dry-run", "Inspect without building or applying"},
		{&o.serverOffline, "server-offline", "Permit local image builds and downloads while requiring offline server activation"},
		{&o.offline, "offline", "Require cached images and skip network-dependent builds"},
		{&o.force, "force", "Recreate unchanged services"},
		{&o.local, "local-ci", "Run full local checks first"},
		{&o.require, "require-ci", "Require a matching successful full run"},
	} {
		cmd.Flags().BoolVar(f.v, f.key, false, f.help)
	}
	cmd.Flags().BoolVar(&o.autoRollback, "auto-rollback", false, "Recover a compatible previous release on health failure")
	cmd.Flags().StringVar(&o.strategy, "strategy", "recreate", "recreate, blue-green or rolling (stateless routed services)")
	cmd.Flags().BoolVar(&o.jsonOut, "json", false, "Print a structured deployment summary")
	cmd.Flags().BoolVar(&o.resume, "resume", false, "Replan and reuse verified chunks (automatic on every deployment)")
	cmd.Flags().BoolVar(&o.withDeps, "with-deps", false, "Include dependencies of the selected project")
	cmd.Flags().IntVar(&o.parallel, "parallel", 1, "Maximum concurrent independent activations (1-16)")
	cmd.Flags().StringVar(&o.envFile, "env-file", "", "Merge runtime values from a project .env file during activation")
	cmd.Flags().BoolVar(&o.replaceEnv, "replace-env", false, "Allow replacement of conflicting server values from --env-file")
	cmd.MarkFlagsMutuallyExclusive("local-ci", "require-ci")
	cmd.MarkFlagsMutuallyExclusive("local-ci", "dry-run")
	cmd.RunE = func(c *cobra.Command, args []string) error {
		if !slices.Contains([]string{"recreate", "blue-green", "rolling"}, o.strategy) {
			return errors.New("unknown deployment strategy")
		}
		if o.jsonOut && o.local {
			return errors.New("--json requires running local CI separately with --require-ci")
		}
		if o.parallel < 1 || o.parallel > 16 {
			return errors.New("--parallel must be 1–16")
		}
		if c.Flags().Changed("targets") {
			return deployFleet(ctx, *file, strings.Join(args, ""), o, c)
		}
		if c.Flags().Changed("parallel-hosts") {
			return errors.New("--parallel-hosts requires --targets")
		}
		d := prompts(c)
		d.out = c.ErrOrStderr()
		return deploy(ctx, *file, strings.Join(args, ""), o, d)
	}
	return cmd
}

func deploy(ctx context.Context, file, project string, o deployOptions, dialog dialogue) error {
	c, e := load(file)
	if e != nil {
		return e
	}
	if o.adoptionConfig != "" && fingerprint(c) != o.adoptionConfig {
		return errors.New("workspace changed during adoption")
	}
	order, targets, e := c.selectedTargets(file, project, o.withDeps)
	if e != nil {
		return e
	}
	if c.Security.ProtectSecrets {
		if issues := keyFindings(ctx, c, file); len(issues) > 0 {
			return fmt.Errorf("%s: %s", issues[0].Target, issues[0].Advice)
		}
	}
	if o.promotion != nil && o.promotion.destination != fingerprint(c) {
		return errors.New("promotion destination changed. Review the profile again")
	}
	if o.batch != nil && fingerprint(c) != fingerprint(o.batch.cfg) {
		return errors.New("profile changed after preflight")
	}
	if o.promotion == nil && o.batch == nil && strings.EqualFold(c.Environment, "production") {
		o.confirm = "DEPLOY " + c.Server.Host
	}
	if o.replaceEnv && o.envFile == "" && (len(order) != 1 || c.Projects[order[0]].EnvFile == "") {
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
	if !o.dry && !o.offline && !o.jsonOut && o.batch == nil {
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
		snap := console.Start(os.Stderr, "Collecting inputs · "+j.name)
		hash, manifest, e := ci.DeploymentSnapshot(ctx, j.dir, j.work)
		snap.Finish(e == nil)
		if e != nil {
			return e
		}
		j.manifest = manifest
		j.promotion = o.promotion
		if o.promotion != nil {
			if hash != o.promotion.state.Active {
				return errors.New("local project does not match the healthy source release. Check out the exact deployed inputs")
			}
			j.commit = o.promotion.state.Commit
		}
		j.cachedOnly = o.offline
		j.spec, j.stack, e = c.deployment(j.work, name, owners)
		if e != nil {
			return fmt.Errorf("%s: %w", name, e)
		}
		if e = enforceSecurity(ctx, c.Security, name, j.dir, j.stack); e != nil {
			return e
		}
		d := j.spec
		j.req = rollout{Adoption: o.adoption, ProjectName: name, Databases: d.Databases, Workspace: makeRequest(c, "").Dirs, Root: c.Projects[name].Remote, Domain: c.Proxy.Domain, Source: hash, Release: rand.Text(), Required: d.Required, Generate: d.Generate, Migration: d.Migrations, Routes: d.Routes, Checks: d.Checks, Offline: o.offline || o.serverOffline, Force: o.force, Images: map[string]string{}}
		for _, n := range order {
			j.req.Roots = append(j.req.Roots, c.Projects[n].Remote)
		}
		if e = j.topology(c); e != nil {
			return fmt.Errorf("%s: %w", name, e)
		}
		if e = j.releasePlan(ctx, o); e != nil {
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
	certs, err := planCerts(ctx, c, file, s, jobs)
	if err != nil {
		return err
	}
	var taken map[string]string
	for _, j := range jobs {
		var skip map[string]bool
		if o.batch != nil && o.dry {
			skip = o.batch.skip
		}
		if e = checkRequires(ctx, file, c, j.name, skip); e != nil {
			return e
		}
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
		envOpts := o
		if envOpts.envFile == "" {
			envOpts.envFile = c.Projects[j.name].EnvFile
		}
		if envOpts.envFile != "" {
			fmt.Fprintln(os.Stderr, "  runtime environment", envOpts.envFile)
			if e = deployEnvironment(ctx, j, s, envOpts); e != nil {
				return e
			}
		}
		j.state, e = s.call(ctx, "inspect", j.req, nil)
		if e != nil {
			return fmt.Errorf("%s: %w", j.name, e)
		}
	}
	for _, j := range jobs {
		if c.Projects[j.name].Adopt != nil && o.adoption == "" && j.state.Active == "" && !o.dry {
			return fmt.Errorf("%s has a legacy source. Use glx adopt apply for the first release", j.name)
		}
	}
	if e = allocatePorts(jobs, taken); e != nil {
		return e
	}
	for _, j := range jobs {
		hubPorts(j)
		if e = j.validateCompose(ctx); e != nil {
			return fmt.Errorf("%s: %w", j.name, e)
		}
		if e = j.layout(); e != nil {
			return e
		}
		if j.req.Strategy != "recreate" && j.state.Active != "" {
			a := (reviewProject{name: j.name, cfg: c, stack: j.stack}).estimate()
			if !j.state.Healthy || j.state.Compatibility != j.req.Compatibility || len(j.patch) > 0 || int64(a.MemoryMiB) > j.state.Memory>>20 || int64(a.DiskMiB) > j.state.Free>>20 {
				return errors.New("parallel replacement needs compatible routes, unchanged environment and adequate staging capacity")
			}
		}
		if o.batch != nil {
			token := fingerprint([]any{j.req.Source, j.req.Layout, j.state.Revision, j.patch})
			if o.dry {
				o.batch.planned[j.name] = token
			} else if o.batch.planned[j.name] != token {
				return errors.New("project, environment or server changed after preflight")
			}
		}
		if o.offline {
			for name, svc := range j.stack.Services {
				if publicImage(svc.Image) && !knownID(svc.Image, j.state.Platform, j.state.Images[name]) {
					id, err := remoteCached(ctx, s, svc.Image, j.state.Platform)
					if err != nil {
						return err
					}
					if id != "" {
						if j.state.Images == nil {
							j.state.Images = map[string]string{}
						}
						j.state.Images[name] = id
					}
				}
			}
		}
		if e = j.plan(ctx, o); e != nil {
			return fmt.Errorf("%s: %w", j.name, e)
		}
		changes := len(j.refs)
		if j.promotion != nil {
			for n, id := range j.req.Images {
				if j.state.Images[n] != id {
					changes++
				}
			}
		}
		compact := !o.dry && console.Interactive(os.Stderr)
		if compact {
			fmt.Fprintf(os.Stderr, "%s  %s · %s · %d image changes\n", console.Color(os.Stderr, "1;96", j.name), j.action, c.Server.Host, changes)
		} else {
			fmt.Fprintf(os.Stderr, "%s · %s · %s:%s · %s · source %.12s · %d bytes free · estimated %d images to change (compressed size unknown)\n", j.name, j.action, c.Server.Host, j.req.Root, j.state.Platform, j.req.Source, j.state.Free, changes)
		}
		if o.dry && changes > 0 {
			j.transferEstimate(ctx)
		}
		a := (reviewProject{name: j.name, cfg: c, stack: j.stack}).estimate()
		if !compact {
			fmt.Fprintf(os.Stderr, "  demand estimate · %.2f CPUs · %d MiB RAM · %d MiB disk · %s\n", a.CPUs, a.MemoryMiB, a.DiskMiB, a.Basis)
		}
		if int64(a.DiskMiB) > j.state.Free>>20 || j.state.Memory > 0 && int64(a.MemoryMiB) > j.state.Memory>>20 {
			fmt.Fprintln(os.Stderr, "  warning · estimate exceeds available resources")
		}
		if !compact {
			fmt.Fprintln(os.Stderr, "  dependencies", c.deps(j.name), "· private network · data", j.req.Root+"/data", "· existing secrets preserved unless replacement approved")
		}
		for _, name := range slices.Sorted(maps.Keys(j.stack.Services)) {
			svc := j.stack.Services[name]
			for _, port := range svc.Ports {
				fmt.Fprintln(os.Stderr, "  publish", name, port)
			}
			if compact {
				continue
			}
			for _, mount := range svc.Volumes {
				fmt.Fprintln(os.Stderr, "  persistent", name, mount)
			}
		}
		for _, route := range j.req.Routes {
			fmt.Fprintf(os.Stderr, "  %s%s → %s:%d\n", route.Domain, route.Path, route.Service, route.Port)
		}
		if !compact {
			for _, network := range slices.Sorted(maps.Keys(j.networks)) {
				fmt.Fprintln(os.Stderr, "  network", network)
			}
		}
		if len(j.req.Routes) > 0 {
			fmt.Fprintln(os.Stderr, "  Caddy · HTTPS policy", c.Proxy.HTTPS)
		}
		for _, alias := range slices.Sorted(maps.Keys(j.req.Databases)) {
			b := j.req.Databases[alias].Backup
			if b.Enabled && (b.Before.Deploy || b.Before.Migration) {
				fmt.Fprintf(os.Stderr, "  Database %s · backup before deploy=%t migration=%t encryption=%t\n", alias, b.Before.Deploy, b.Before.Migration, b.Encryption)
			}
		}
		if j.req.Migration != nil {
			if j.state.MigrationID == j.req.MigrationID {
				fmt.Fprintln(os.Stderr, "  Migration inputs unchanged · skip")
			} else {
				fmt.Fprintln(os.Stderr, "  Migration inputs changed · verify backup and compatibility before activation")
			}
		}
		if !compact || j.req.AutoRollback || j.req.Strategy != "recreate" {
			fmt.Fprintln(os.Stderr, "  Strategy", j.req.Strategy, "· automatic recovery requested", j.req.AutoRollback)
		}
	}
	if o.dry {
		if o.jsonOut {
			return deployJSON(jobs, nil)
		}
		return nil
	}
	if o.confirm != "" {
		if e = confirmSnapshot(dialog, o.confirm); e != nil {
			return e
		}
	}
	var required int64
	for _, j := range jobs {
		if j.action == "no-op" {
			continue
		}
		if o.buildLock != nil {
			o.buildLock.Lock()
		}
		e = j.prepare(ctx, s, o.resume)
		if o.buildLock != nil {
			o.buildLock.Unlock()
		}
		if e != nil {
			return fmt.Errorf("%s preparation failed before activation: %w", j.name, e)
		}
		for _, a := range j.uploads {
			required += a.Size*2 + a.Bytes
		}
		if required > j.state.Free {
			return errors.New("combined staging and extraction exceed available disk")
		}
	}
	if o.promotion != nil && len(certs) > 0 {
		if e = o.promotion.validate(ctx); e != nil {
			return e
		}
	}
	for _, cert := range certs {
		if _, e = s.call(ctx, "cert-install", rollout{Cert: cert}, nil); e != nil {
			return e
		}
	}
	if o.beforeActivate != nil {
		// Stage every image while legacy writers are still available.
		for _, j := range jobs {
			for _, a := range j.uploads {
				if e = j.upload(ctx, s, a); e != nil {
					return e
				}
			}
			j.uploads = nil
		}
		for _, j := range jobs {
			preview := j.req
			preview.EnvPatch = j.patch
			if _, e = s.call(ctx, "adopt-validate", preview, nil); e != nil {
				return fmt.Errorf("%s: %w", j.name, e)
			}
		}
		if e = o.beforeActivate(); e != nil {
			return e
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
		return j.apply(ctx, s, file, c, o.account)
	})
	if o.jsonOut {
		if e = deployJSON(jobs, results); e != nil {
			return e
		}
	}
	if !console.Interactive(os.Stderr) {
		fmt.Fprintln(os.Stderr, "Deployment summary")
	}
	for _, j := range jobs {
		fmt.Fprintf(os.Stderr, "%s  %s · %s sent\n", console.Color(os.Stderr, "1;96", j.name), results[j.name], transferSize(j.req.Transferred))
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
func buildReference(platform, name, source string) string {
	return fmt.Sprintf("glx-build-%x:%s", sha256.Sum256([]byte(platform+":"+name)), source)
}
func (j *job) plan(ctx context.Context, o deployOptions) error {
	st := j.state
	if st.Platform != "linux/amd64" && st.Platform != "linux/arm64" {
		return errors.New("unsupported host platform")
	}
	if st.Runner {
		for _, service := range []string{"runner", "web"} {
			pin := catalog["forgejo"].Images[service].Image
			if j.stack.Services[service].Image != pin || (j.promotion != nil && !knownID(pin, st.Platform, j.promotion.state.Images[service])) {
				return errors.New("Forgejo runner requires the pinned Hub services")
			}
		}
	}
	j.req.Expected = st.Revision
	same := st.Active == j.req.Source && st.Healthy && len(j.patch) == 0 && st.Layout == j.req.Layout
	if j.promotion != nil {
		source := j.promotion.state
		if st.Platform != source.Platform || len(source.Images) != len(j.stack.Services) {
			return errors.New("source platform or services differ from destination")
		}
		for name := range j.stack.Services {
			id := source.Images[name]
			if !strings.HasPrefix(id, "sha256:") || !hashName.MatchString(strings.TrimPrefix(id, "sha256:")) {
				return fmt.Errorf("missing verified source image for %s", name)
			}
			j.req.Images[name] = id
			if st.Images[name] != id {
				same = false
			}
		}
	}
	for name, v := range j.stack.Services {
		if j.promotion != nil {
			continue
		}
		ref := v.Image
		_, build := j.spec.Builds[name]
		if build {
			ref = buildReference(st.Platform, name, j.req.Source)
		}
		if strings.HasPrefix(ref, "sha256:") && hashName.MatchString(strings.TrimPrefix(ref, "sha256:")) {
			j.req.Images[name] = ref
			if st.Images[name] != ref {
				same = false
			}
			continue
		}
		id := imageID(ctx, ref, st.Platform)
		if id == "" && !build && strings.Contains(ref, "@sha256:") {
			id, _ = acquire.Resolve(ctx, acquire.Docker, ref, st.Platform, publicImage(ref), true)
			if id == "" && o.offline && st.Images[name] != "" && knownID(ref, st.Platform, st.Images[name]) {
				id = st.Images[name]
			}
		}
		if id != "" && publicImage(ref) && !knownID(ref, st.Platform, id) {
			return fmt.Errorf("unexpected image identity for %s", ref)
		}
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
	if j.action != "no-op" && (o.offline || o.serverOffline) && slices.ContainsFunc(j.req.Routes, func(r endpoint) bool { return r.TLS == "" || r.TLS == "auto" }) {
		return errors.New("offline: routed activation requires TLS network access")
	}
	return ctx.Err()
}

func (j *job) transferEstimate(ctx context.Context) {
	if j.promotion != nil {
		fmt.Fprintf(os.Stderr, "  %d source images · transfer size pending destination inventory\n", len(j.req.Images))
		return
	}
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
	fmt.Fprintf(os.Stderr, "  local image sizes · %d bytes uncompressed · %d unknown · remote reuse and compression pending\n", known, unknown)
}

func (j *job) prepare(ctx context.Context, s connection, resume bool) error {
	built := map[buildSpec]string{}
	for _, name := range slices.Sorted(maps.Keys(j.refs)) {
		ref := j.refs[name]
		if b, build := j.spec.Builds[name]; build && !j.cachedOnly {
			if prior := built[b]; prior != "" {
				if _, e := dockerOutput(ctx, "image", "tag", prior, ref); e != nil {
					return e
				}
				j.req.Images[name] = prior
				continue
			}
			if err := prepareBaseImages(ctx, filepath.Join(j.work, b.Context, b.Dockerfile), j.state.Platform); err != nil {
				return err
			}
			args := []string{"buildx", "build", "--builder", "default", "--load", "--platform", j.state.Platform, "-t", ref, "-f", filepath.Join(j.work, b.Context, b.Dockerfile)}
			if os.Getenv("GLX_PUBLIC_PACKAGES") == "1" {
				args = append(args, "--build-arg", "GLX_PUBLIC_PACKAGES=1")
			}
			if b.Target != "" {
				args = append(args, "--target", b.Target)
			}
			meter := console.Start(os.Stderr, "Building · "+j.name+" / "+name)
			if meter == nil {
				fmt.Fprintln(os.Stderr, "Building", j.name, name, j.state.Platform)
			}
			if meter != nil {
				args = append(args, "--progress=rawjson")
			}
			build := exec.CommandContext(ctx, "docker", append(args, filepath.Join(j.work, b.Context))...)
			if meter != nil {
				build.Stderr = &buildProgress{meter: meter, out: io.Discard, done: map[string]bool{}}
			}
			e := build.Run()
			meter.Finish(e == nil && ctx.Err() == nil)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if e != nil {
				return fmt.Errorf("check BuildKit and %s support: %w", j.state.Platform, e)
			}
		} else if j.req.Images[name] != "" {
			continue
		} else {
			public := publicImage(ref)
			sources := acquire.Sources(ref, public, j.state.Platform)
			if public {
				cached, e := s.call(ctx, "hub-image", rollout{Hub: &hubRequest{Sources: sources, Child: acquire.PlatformDigest(ref, j.state.Platform)}, Offline: true}, nil)
				if e != nil {
					return e
				}
				if id := cached.Images["image"]; knownID(ref, j.state.Platform, id) {
					j.req.Images[name] = id
					continue
				}
			}
			id, e := resolveImage(ctx, os.Stderr, "Resolving image · "+name, ref, j.state.Platform, public, j.cachedOnly)
			if e != nil && public && !j.req.Offline {
				remote, err := s.call(ctx, "hub-image", rollout{Hub: &hubRequest{Sources: sources, Child: acquire.PlatformDigest(ref, j.state.Platform)}}, nil)
				if err == nil && knownID(ref, j.state.Platform, remote.Images["image"]) {
					id = remote.Images["image"]
					e = nil
				}
			}
			if e != nil {
				return e
			}
			if public && !knownID(ref, j.state.Platform, id) {
				return fmt.Errorf("unexpected image identity for %s", ref)
			}
			j.req.Images[name] = id
			continue
		}
		id := imageID(ctx, ref, j.state.Platform)
		if id == "" {
			return fmt.Errorf("missing target image %s", ref)
		}
		j.req.Images[name] = id
		if b, ok := j.spec.Builds[name]; ok {
			built[b] = id
		}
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
		pinned := strings.HasPrefix(v.Image, "sha256:")
		v.Image = "glx-runtime:" + strings.TrimPrefix(id, "sha256:")
		j.stack.Services[name] = v
		if seen[id] {
			continue
		}
		if pinned && j.promotion == nil {
			return fmt.Errorf("pinned server image missing for %s. Restore it or review the image reference", name)
		}
		seen[id] = true
		dir, e := cacheDir()
		if e != nil {
			return e
		}
		var a artifact
		packing := console.Start(os.Stderr, "Packing · "+j.name+" / "+name)
		if j.promotion != nil {
			a, e = j.promotion.archive(ctx, id, dir)
		} else {
			a, e = cachedArchive(ctx, id, dir, resume)
		}
		packing.Finish(e == nil)
		if e != nil {
			return e
		}
		space += a.Size*2 + a.Bytes
		if space > inventory.Free {
			return errors.New("insufficient target disk space")
		}
		if packing == nil {
			fmt.Fprintf(os.Stderr, "%s · %s · measured %d compressed bytes\n", j.name, name, a.Bytes)
		}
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
	if j.req.Strategy != "recreate" && j.state.Active != "" {
		for _, route := range j.req.Routes {
			v := j.stack.Services[route.Service]
			v.Networks["edge"] = map[string]any{"aliases": []string{previewAlias(j.req.Root, j.req.Release, route.Service)}}
		}
		buf, err := yaml.Marshal(doc)
		if err != nil {
			return err
		}
		j.req.Preview = string(buf)
	}
	return nil
}

type uploadProgress struct {
	meter    *console.Progress
	name     string
	start    time.Time
	total, n int64
}

func (p *uploadProgress) Write(b []byte) (int, error) {
	p.n += int64(len(b))
	if p.meter != nil {
		p.meter.Bytes(fmt.Sprintf("Sending · %s · %.1f MiB/s", p.name, float64(p.n)/(1<<20)/max(0.001, time.Since(p.start).Seconds())), transferSize(p.n)+" / "+transferSize(p.total), p.n, p.total)
	} else if p.n == p.total {
		fmt.Fprintf(os.Stderr, "%s · %s / %s sent\n", p.name, transferSize(p.n), transferSize(p.total))
	}
	return len(b), nil
}
func (j *job) apply(ctx context.Context, s connection, file string, c config, account *hubAccount) error {
	for _, a := range j.uploads {
		if err := j.upload(ctx, s, a); err != nil {
			return err
		}
	}
	req := j.req
	if err := checkRequires(ctx, file, c, j.name, nil); err != nil {
		return err
	}
	if j.promotion != nil {
		if err := j.promotion.validate(ctx); err != nil {
			return err
		}
	}
	if account != nil && account.Instance == j.name {
		req.Account = account
	}
	req.EnvPatch = j.patch
	req.Manifest = j.manifest
	req.Commit = j.commit
	_, e := s.call(ctx, "activate", req, nil)
	return e
}

func remoteCached(ctx context.Context, s connection, ref, platform string) (string, error) {
	sources := acquire.Sources(ref, true, platform)
	if child := acquire.PlatformDigest(ref, platform); child != "" {
		sources = append(sources, child)
	}
	for _, app := range catalog {
		for _, i := range app.Images {
			if i.Image == ref {
				sources = append(sources, i.Digest)
				if platform == "linux/amd64" {
					sources = append(sources, i.Amd64)
				} else {
					sources = append(sources, i.Arm64)
				}
			}
		}
	}
	st, e := s.call(ctx, "hub-image", rollout{Hub: &hubRequest{Sources: sources, Child: acquire.PlatformDigest(ref, platform)}, Offline: true}, nil)
	if e != nil {
		return "", e
	}
	id := st.Images["image"]
	if !knownID(ref, platform, id) {
		return "", nil
	}
	return id, nil
}
