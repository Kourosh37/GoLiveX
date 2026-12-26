package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type finding struct {
	Area     string `json:"area"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}
type readiness struct {
	Project  string    `json:"project"`
	Blockers int       `json:"blockers"`
	Findings []finding `json:"findings"`
}

func (r *readiness) add(area, severity, message string) {
	if severity == "blocker" {
		r.Blockers++
	}
	r.Findings = append(r.Findings, finding{area, severity, message})
}

func checkCommand(ctx context.Context, file *string) *cobra.Command {
	var source string
	var remote, jsonOut bool
	c := command("check [project]", "Check production readiness without deploying", "check api --env-file .env.production --json", nil)
	c.Args = cobra.MaximumNArgs(1)
	c.Flags().StringVar(&source, "env-file", "", "Project-root file to check")
	c.Flags().BoolVar(&remote, "remote", false, "Inspect the configured host and compare runtime keys via SSH")
	c.Flags().BoolVar(&jsonOut, "json", false, "Print a value-free JSON report")
	c.RunE = func(c *cobra.Command, args []string) error {
		names := []string{strings.Join(args, "")}
		if len(args) == 0 {
			if cfg, err := load(*file); err == nil {
				names, _ = cfg.order("", true)
				if len(names) > 1 && source != "" {
					return errors.New("--env-file requires one project")
				}
			}
		}
		var reports []readiness
		var jobs []*job
		owners := map[string]bool{}
		var taken map[string]string
		var workspace config
		for _, name := range names {
			p, e := loadReview(ctx, *file, name, c.Flags().Changed("config"))
			if e != nil {
				return e
			}
			workspace = p.cfg
			r := p.check(ctx, source, remote)
			if p.specErr == nil {
				for _, route := range p.spec.Routes {
					key := route.Domain + route.Path
					if owners[key] {
						r.add("routing", "blocker", "Duplicate route "+key)
					}
					owners[key] = true
				}
				j := &job{name: p.name, spec: p.spec, stack: p.stack, req: rollout{Root: p.cfg.Projects[p.name].Remote, Routes: p.spec.Routes}}
				if e = j.topology(p.cfg); e != nil {
					r.add("routing", "blocker", e.Error())
				}
				jobs = append(jobs, j)
			}
			reports = append(reports, r)
		}
		if len(jobs) > 0 {
			if remote && hasPublishedPorts(jobs) {
				s, err := connect(workspace, *file)
				if err == nil {
					var st remoteState
					st, err = s.call(ctx, "ports", rollout{Roots: makeRequest(workspace, "").Dirs}, nil)
					taken = st.Ports
					for _, j := range jobs {
						j.state.Bindings = st.Bindings
					}
				}
				if err != nil {
					reports[0].add("routing", "blocker", "Cannot inspect host ports")
				}
			}
			if err := allocatePorts(jobs, taken); err != nil {
				reports[0].add("routing", "blocker", err.Error())
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		out := c.OutOrStdout()
		if jsonOut {
			var result any = reports
			if len(reports) == 1 {
				result = reports[0]
			}
			if e := json.NewEncoder(out).Encode(result); e != nil {
				return e
			}
		} else {
			for _, r := range reports {
				fmt.Fprintf(out, "%s · %d production blockers\n", r.Project, r.Blockers)
				for _, f := range r.Findings {
					fmt.Fprintf(out, "  %-12s %-8s %s\n", f.Area, f.Severity, f.Message)
				}
			}
		}
		if slices.ContainsFunc(reports, func(r readiness) bool { return r.Blockers > 0 }) {
			return errors.New("production readiness checks failed")
		}
		return nil
	}
	return c
}

func (p reviewProject) check(ctx context.Context, source string, remote bool) readiness {
	r := readiness{Project: p.name}
	if p.report.Incomplete {
		r.add("startup", "unknown", "Analysis incomplete. Review skipped inputs.")
	}
	for _, project := range p.report.Projects {
		for _, issue := range project.Issues {
			area := "startup"
			switch issue.Code {
			case "env-required", "env-unresolved", "env-syntax", "env-duplicate", "loopback-env":
				continue
			case "development-mode":
				if strings.HasPrefix(filepath.Base(issue.File), ".env") {
					continue
				}
			case "public-secret", "env-git", "env-context", "sensitive-build-input":
				area = "environment"
			case "migration-plan":
				area = "migrations"
			case "persistence", "source-mount":
				area = "storage"
			case "container-root", "docker-socket", "container-isolation":
				area = "permissions"
			case "health-missing":
				continue
			case "loopback-bind":
				area = "routing"
			case "compose-missing", "dockerfile-missing", "deploy-missing", "ignore-missing", "env-in-image", "deploy-compose", "compose-build", "build-file", "image-mapping", "floating-image":
				area = "docker"
			}
			r.add(area, issue.Severity, filepath.Join(project.Root, issue.File)+" · "+issue.Advice)
		}
	}
	if p.cfg.Proxy.HTTPS == "manual" {
		seen := map[string]bool{}
		for _, rt := range p.spec.Routes {
			if seen[rt.Slot] {
				continue
			}
			seen[rt.Slot] = true
			sp, _ := p.cfg.certFor(rt.Domain)
			cert, e := sp.load(ctx, p.file)
			if e != nil {
				r.add("routing", "blocker", "Invalid manual TLS for "+rt.Domain+". Run glx cert validate.")
			} else {
				level := "info"
				if time.Until(time.Unix(cert.Expires, 0)) < 30*24*time.Hour {
					level = "warning"
				}
				r.add("routing", level, certSummary(cert.certStatus))
			}
		}
	}
	if p.specErr != nil {
		r.add("startup", "blocker", "Check glx-deploy.yaml, production Compose, build paths and configured routes. Failed deployment validation.")
	}
	if len(p.spec.Checks) == 0 {
		r.add("startup", "warning", "No HTTP readiness checks configured.")
	}
	probe, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if localDocker(probe) != nil {
		r.add("docker", "blocker", "Local Docker socket unavailable. Run glx doctor --install.")
	} else {
		if _, e := dockerOutput(probe, "info", "--format", "{{.ServerVersion}}"); e != nil {
			r.add("docker", "blocker", "Check Docker daemon and socket access.")
		}
		if _, e := dockerOutput(probe, "compose", "version"); e != nil {
			r.add("docker", "blocker", "Install Docker Compose v2 with glx doctor --install.")
		}
		if len(p.spec.Builds) > 0 {
			if _, e := dockerOutput(probe, "buildx", "version"); e != nil {
				r.add("docker", "blocker", "Install Buildx for local builds.")
			}
		}
	}
	if p.spec.Migrations != nil {
		r.add("migrations", "warning", "Back up persistent data and confirm schema compatibility before migration.")
	}
	if len(p.spec.Routes) == 0 {
		r.add("routing", "unknown", "No managed public route. Confirm internal-only access or an external proxy.")
	}
	for _, name := range slices.Sorted(maps.Keys(p.stack.Services)) {
		svc := p.stack.Services[name]
		if len(svc.Volumes) > 0 {
			r.add("storage", "warning", name+" · confirm backups for persistent data.")
			r.add("permissions", "unknown", name+" · verify runtime UID write access on the host.")
		}
	}
	existing := assignments{}
	if !remote {
		r.add("capacity", "unknown", "Use --remote to measure available host resources.")
	} else if p.specErr != nil {
		r.add("capacity", "unknown", "Fix deployment configuration before host inspection.")
	} else {
		s, req, e := p.remote()
		var state remoteState
		if e == nil {
			state, e = s.call(ctx, "readiness", req, nil)
		}
		if e != nil {
			r.add("capacity", "blocker", "Host inspection failed. Check SSH, setup, Docker, pending releases and Caddy.")
		} else {
			r.add("capacity", "info", fmt.Sprintf("%d CPUs, %d bytes available RAM, %d bytes free disk. Verify workload demand.", state.CPUs, state.Memory, state.Free))
			if state.Free < 1<<30 || state.Memory < 256<<20 {
				r.add("capacity", "warning", "Less than 1 GiB free disk or 256 MiB available RAM.")
			}
			if !state.Private {
				r.add("permissions", "warning", "Restrict server .env permissions to 0600.")
			}
			for _, key := range state.Present {
				existing[key] = "present"
			}
		}
	}
	p.checkEnvironment(ctx, source, existing, &r)
	for _, area := range []string{"startup", "docker", "environment", "migrations", "storage", "permissions", "routing", "capacity"} {
		if !slices.ContainsFunc(r.Findings, func(f finding) bool { return f.Area == area }) {
			r.add(area, "info", "No issues detected in available checks.")
		}
	}
	return r
}

func (p reviewProject) checkEnvironment(ctx context.Context, source string, existing assignments, r *readiness) {
	if source == "" && p.cfg.envPath(p.name) != ".env" {
		source = p.cfg.envPath(p.name)
	}
	name, e := selectEnv(p.dir, source, true)
	if e != nil {
		r.add("environment", "blocker", e.Error()+". Use --env-file.")
		return
	}
	src, e := readAssignments(p.dir, name)
	if e != nil {
		r.add("environment", "blocker", "Check file type, quoting, duplicate assignments and tool variables in "+name)
		return
	}
	if name != "" {
		if info, e := os.Lstat(filepath.Join(p.dir, name)); e == nil && runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
			r.add("permissions", "warning", "Restrict "+name+" permissions to 0600.")
		}
		if e = checkEnvIgnored(ctx, p.dir, name); e != nil {
			r.add("permissions", "blocker", e.Error())
		}
	}
	kinds := buildInputs(p.report, src)
	values, e := runtimeValues(src, kinds, p.spec)
	if e != nil {
		r.add("environment", "blocker", e.Error())
		return
	}
	for _, k := range slices.Sorted(maps.Keys(src)) {
		if kind := kinds[k]; kind != "" {
			r.add("environment", "warning", k+" · "+kind+" input excluded from runtime. Verify build provisioning.")
		}
	}
	for _, change := range planEnvironment(values, existing, p.spec, p.stack, planOptions{}).changes {
		if change.Action == "generate on server" {
			r.add("environment", "info", change.String())
		} else if change.Reason != "" {
			r.add("environment", "warning", change.Key+" · "+change.Reason)
		}
	}
	for _, key := range p.spec.Required {
		if !present(values[key]) && existing[key] == "" {
			r.add("environment", "blocker", "Missing "+key+". Supply it or check server keys with --remote.")
		}
	}
	provided := map[string]bool{}
	for _, k := range p.spec.Required {
		provided[k] = true
	}
	for _, k := range p.spec.Generate {
		provided[k] = true
	}
	for _, svc := range p.stack.Services {
		for k, v := range svc.Environment {
			if v != "" && !strings.Contains(v, "${"+k) {
				provided[k] = true
			}
		}
	}
	for _, project := range p.report.Projects {
		required, defaults := map[string]bool{}, map[string]bool{}
		for _, f := range project.Facts {
			switch f.Kind {
			case "required reference":
				required[f.Name] = true
			case "possible default":
				defaults[f.Name] = true
			}
		}
		for _, f := range project.Facts {
			k := f.Name
			if f.Kind != "reference" || provided[k] || existing[k] != "" || present(values[k]) || kinds[k] != "" {
				continue
			}
			if required[k] {
				r.add("environment", "blocker", project.Root+" · missing required reference "+k+".")
			} else if !defaults[k] {
				r.add("environment", "unknown", "Confirm a default or provider for "+k+".")
			}
		}
	}
}
