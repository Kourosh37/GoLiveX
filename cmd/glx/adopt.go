package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

//go:embed remote/adopt.py
var adoptScript string

type legacySource struct {
	Root       string
	Env        bool              `yaml:"env,omitempty"`
	Containers []string          `yaml:"containers,omitempty"`
	Manual     bool              `yaml:"manual,omitempty"`
	Exclude    []string          `yaml:"exclude,omitempty"`
	Data       map[string]string `yaml:"data,omitempty"`
}

var legacyName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
var legacyRoot = regexp.MustCompile(`^/(opt|srv)/[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

func (a legacySource) validate(p project) error {
	if !legacyRoot.MatchString(a.Root) || a.Root == p.Remote || a.Root == "/opt/caddy" {
		return errors.New("use a separate source /opt/NAME or /srv/NAME")
	}
	if a.Manual == (len(a.Containers) > 0) {
		return errors.New("choose exact container names in shutdown order or manual: true for an already stopped external stack")
	}
	if a.Env && p.EnvFile != "" {
		return errors.New("choose server .env import or env_file")
	}
	for _, n := range a.Containers {
		if !legacyName.MatchString(n) {
			return errors.New("expected exact Docker container names")
		}
	}
	for _, src := range a.Exclude {
		if !legacyName.MatchString(strings.TrimPrefix(src, "volume:")) {
			return errors.New("invalid excluded directory or volume")
		}
	}
	for dst, src := range a.Data {
		if !legacyName.MatchString(dst) || !legacyName.MatchString(strings.TrimPrefix(src, "volume:")) {
			return errors.New("map data directory names to legacy data directory names or volume:NAME")
		}
	}
	return nil
}

type adoptionTarget struct {
	Pinned             map[string]string
	External           []string
	Name, Root         string
	Legacy             legacySource
	Required, Generate []string
}
type adoptRequest struct {
	Mode, Expected string
	Targets        []adoptionTarget
}

func (c config) adoptionTargets(file, name string, deps, plan bool) ([]adoptionTarget, error) {
	order, e := c.order(name, deps)
	if e != nil {
		return nil, e
	}
	var dirs map[string]string
	if plan {
		_, dirs, e = c.selectedTargets(file, name, deps)
		if e != nil {
			return nil, e
		}
	}
	owners := map[string]bool{}
	var out []adoptionTarget
	for _, n := range order {
		p := c.Projects[n]
		t := adoptionTarget{Name: n, Root: p.Remote}
		if plan {
			if p.Adopt == nil {
				return nil, fmt.Errorf("%s needs projects.%s.adopt in %s (see docs/adoption.md)", n, n, file)
			}
			t.Legacy = *p.Adopt
			d, stack, err := c.deployment(dirs[n], n, owners)
			if err != nil {
				return nil, err
			}
			for service, svc := range stack.Services {
				if strings.HasPrefix(svc.Image, "sha256:") && !t.Legacy.Manual {
					if t.Pinned == nil {
						t.Pinned = map[string]string{}
					}
					t.Pinned[service] = svc.Image
				}
			}
			for _, network := range stack.Networks {
				if network.External {
					t.External = append(t.External, network.Name)
				}
			}
			slices.Sort(t.External)
			if p.EnvFile == "" {
				t.Required, t.Generate = d.Required, d.Generate
			}
			for dest := range t.Legacy.Data {
				if !stack.mountsData(dest) {
					return nil, fmt.Errorf("%s: ./data/%s has no matching production mount", n, dest)
				}
			}
		}
		out = append(out, t)
	}
	return out, nil
}

func adoptCommand(ctx context.Context, file *string) *cobra.Command {
	parent := command("adopt", "Transfer existing deployments to fresh GLX projects", "adopt scan", nil)
	parent.AddCommand(prepareCommand(ctx, file))
	for mode, desc := range map[string]string{
		"scan":     "List legacy containers, mounts, services and ports",
		"plan":     "Review sources and validate destinations without changes",
		"apply":    "Stage images, stop legacy writers, copy state and deploy",
		"status":   "Read the server handover journal",
		"rollback": "Stop partial GLX releases and return to preserved legacy containers",
		"abort":    "Restore legacy writers before any activation",
		"resume":   "Retry deployment after a completed copy",
	} {
		var deps, offline bool
		cmd := command(mode+" [project]", desc, "adopt "+mode, nil)
		cmd.Args = cobra.MaximumNArgs(1)
		if mode == "scan" {
			cmd.Use = "scan"
			cmd.Args = cobra.NoArgs
		} else {
			cmd.Flags().BoolVar(&deps, "with-deps", false, "Include project dependencies")
		}
		if mode == "apply" || mode == "resume" {
			cmd.Flags().BoolVar(&offline, "server-offline", false, "Use preloaded server dependencies")
		}
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			name := ""
			if len(args) > 0 {
				name = args[0]
			}
			c, e := load(*file)
			if e != nil {
				return e
			}
			s, e := connect(c, *file)
			if e != nil {
				return e
			}
			d := prompts(cmd)
			var req adoptRequest
			if mode != "scan" {
				req.Targets, e = c.adoptionTargets(*file, name, deps, mode == "plan" || mode == "apply")
				if e != nil {
					return e
				}
			}
			call := func(action string) (remoteState, error) {
				req.Mode = action
				st, err := s.call(ctx, "adopt", rollout{Root: c.Server.Host, Adopt: &req}, nil)
				printSnapshot(d, st)
				return st, err
			}
			if mode == "scan" || mode == "plan" || mode == "status" {
				_, e = call(mode)
				return e
			}
			preview := "status"
			if mode == "apply" {
				preview = "plan"
			}
			st, e := call(preview)
			if e != nil {
				return e
			}
			if st.Revision == "" {
				return errors.New("no pending adoption for this group")
			}
			req.Expected = st.Revision
			fmt.Fprintln(d.out, "Verify a separate backup, compatible data formats and stopped external writers. Downtime during copy and activation. Legacy files remain. Traffic and external supervisors require operator review.")
			if mode == "rollback" {
				fmt.Fprintln(d.out, "DANGER: drain traffic now. The legacy stack will not include new writes. Reconcile copied databases and external side effects first.")
			}
			if e = confirmSnapshot(d, strings.ToUpper(mode)+" "+c.Server.Host); e != nil {
				return e
			}
			if mode == "abort" || mode == "rollback" {
				_, e = call(mode)
				return e
			}
			opts := deployOptions{adoptionConfig: fingerprint(c), parallel: 1, strategy: "recreate", withDeps: deps, serverOffline: offline, resume: true, adoption: st.Revision}
			if mode == "apply" {
				if _, e = call("stage"); e != nil {
					return e
				}
				opts.beforeActivate = func() error { _, err := call("copy"); return err }
			} else if _, e = call("retry"); e != nil {
				return e
			}
			if e = deploy(ctx, *file, name, opts, d); e != nil {
				return fmt.Errorf("%w. Check glx adopt status with the same selection before retrying", e)
			}
			_, e = call("finish")
			return e
		}
		parent.AddCommand(cmd)
	}
	return parent
}
