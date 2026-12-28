package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
)

type fleet struct{ base, dir string }

func fleetFor(file string) fleet {
	dir := filepath.Dir(file)
	if filepath.Base(dir) == "servers" && filepath.Base(filepath.Dir(dir)) == ".golivex" {
		return fleet{filepath.Join(dir, "..", "..", "golivex.yaml"), dir}
	}
	return fleet{file, filepath.Join(dir, ".golivex", "servers")}
}
func (g fleet) path(alias string) (string, error) {
	if alias == "default" {
		return g.base, nil
	}
	if !label.MatchString(alias) {
		return "", errors.New("invalid server alias")
	}
	return filepath.Join(g.dir, alias+".yaml"), nil
}
func (g fleet) profile(alias string) (config, string, error) {
	file, e := g.path(alias)
	if e != nil {
		return config{}, "", e
	}
	if alias != "default" {
		st, e := os.Lstat(file)
		if e != nil {
			return config{}, "", e
		}
		if !st.Mode().IsRegular() {
			return config{}, "", errors.New("server profiles must be regular files")
		}
	}
	c, e := load(file)
	return c, file, e
}
func (g fleet) names() ([]string, error) {
	var names []string
	entries, e := os.ReadDir(g.dir)
	if e != nil && !os.IsNotExist(e) {
		return nil, e
	}
	for _, entry := range entries {
		alias, ok := strings.CutSuffix(entry.Name(), ".yaml")
		if ok && label.MatchString(alias) && alias != "default" {
			names = append(names, alias)
		}
	}
	return names, nil
}
func (g fleet) current() (string, error) {
	path := filepath.Join(g.dir, "current")
	text, e := os.ReadFile(path)
	if os.IsNotExist(e) {
		return "default", nil
	}
	if e != nil {
		return "", e
	}
	alias := strings.TrimSpace(string(text))
	if !label.MatchString(alias) {
		return "", errors.New("invalid active profile. Run glx server use default")
	}
	return alias, nil
}
func (g fleet) use(alias string) error {
	if _, _, e := g.profile(alias); e != nil {
		return e
	}
	if e := os.MkdirAll(g.dir, 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(g.dir, ".current-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	_, e = fmt.Fprintln(f, alias)
	if e = errors.Join(e, f.Close()); e != nil {
		return e
	}
	return os.Rename(f.Name(), filepath.Join(g.dir, "current"))
}
func (g fleet) environment(env string) ([]string, error) {
	if !label.MatchString(env) {
		return nil, errors.New("invalid environment")
	}
	names, e := g.names()
	if e != nil {
		return nil, e
	}
	var matches []string
	for _, n := range names {
		c, _, e := g.profile(n)
		if e != nil {
			return nil, e
		}
		if c.Environment == env || c.Environment == "" && n == env {
			matches = append(matches, n)
		}
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("no servers for environment %s", env)
	}
	return matches, nil
}
func (c config) envPath(project string) string {
	if name := c.Projects[project].EnvFile; name != "" {
		return name
	}
	if c.Environment != "" {
		return ".env." + c.Environment
	}
	return ".env"
}
func (g fleet) targets(names []string) ([]string, error) {
	var result []string
	for _, name := range names {
		if strings.HasPrefix(name, "@") {
			group, e := g.environment(name[1:])
			if e != nil {
				return nil, e
			}
			result = append(result, group...)
		} else {
			result = append(result, name)
		}
	}
	slices.Sort(result)
	if len(result) == 0 || len(slices.Compact(slices.Clone(result))) != len(result) {
		return nil, errors.New("select distinct server profiles")
	}
	return result, nil
}

func addFleet(root *cobra.Command, ctx context.Context, file *string) {
	var server, env string
	root.PersistentFlags().StringVar(&server, "server", "", "Server profile for this invocation")
	root.PersistentFlags().StringVar(&env, "env", "", "Select an environment with one server")
	root.MarkFlagsMutuallyExclusive("server", "env")

	parent, _, _ := root.Find([]string{"server"})
	parent.AddCommand(serverArchive(ctx, file, "backup"), serverArchive(ctx, file, "restore"), serverArchive(ctx, file, "verify"), changeIP(ctx, file), serverAdd(file), serverCompare(ctx, file), fleetStatus(ctx, file, false))
	for _, action := range []string{"list", "current", "use", "remove", "edit"} {
		cmd := command(action, "Manage local server profiles", "server "+action, nil)
		if action == "use" || action == "remove" || action == "edit" {
			cmd.Use += " NAME"
			cmd.Args = cobra.ExactArgs(1)
		}
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			g := fleetFor(*file)
			out := cmd.OutOrStdout()
			if action == "use" {
				if e := g.use(args[0]); e != nil {
					return e
				}
				fmt.Fprintln(out, "Selected", args[0])
				return nil
			}
			current, err := g.current()
			if err != nil {
				return err
			}
			if action == "current" {
				fmt.Fprintln(out, current)
				return nil
			}
			if action == "list" {
				names, e := g.names()
				if e != nil {
					return e
				}
				if _, err := os.Stat(g.base); err == nil {
					names = append([]string{"default"}, names...)
				}
				for _, name := range names {
					c, _, err := g.profile(name)
					if err != nil {
						return err
					}
					mark := " "
					if name == current {
						mark = "*"
					}
					fmt.Fprintf(out, "%s %s · %s · %s@%s:%d · %d projects\n", mark, name, c.Environment, c.Server.User, c.Server.Host, c.Server.Port, len(c.Projects))
				}
				return nil
			}
			name := args[0]
			path, e := g.path(name)
			if e != nil {
				return e
			}
			if action == "edit" {
				return edit(ctx, path)
			}
			if name == "default" || name == current {
				return errors.New("cannot remove default or current profile. Select another server first")
			}
			names, e := g.names()
			if e != nil {
				return e
			}
			if _, err := os.Stat(g.base); err == nil {
				names = append(names, "default")
			}
			for _, n := range names {
				if n == name {
					continue
				}
				c, _, err := g.profile(n)
				if err != nil {
					return err
				}
				for _, p := range c.Projects {
					for _, ref := range p.Requires {
						if strings.HasPrefix(ref, name+"/") {
							return fmt.Errorf("profile referenced by %s", n)
						}
					}
				}
			}
			if e = prompts(cmd).approve(ctx, "Delete only the local profile "+path+"?"); e != nil {
				return e
			}
			return os.Remove(path)
		}
		parent.AddCommand(cmd)
	}
	root.AddCommand(promoteCommand(ctx, file))
	status, _, _ := root.Find([]string{"server", "status"})
	wrapAll(status, fleetStatus(ctx, file, false))
	monitor, _, _ := root.Find([]string{"monitor"})
	wrapAll(monitor, fleetStatus(ctx, file, true))
	root.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		explicit := cmd.Flags().Changed("server") || cmd.Flags().Changed("env")
		if cmd.Parent() != nil && (cmd.Parent().Name() == "app" || cmd.Parent().Name() == "pack") {
			if cmd.DisableFlagParsing || !explicit && slices.Contains([]string{"list", "info", "search", "prepare"}, cmd.Name()) {
				return nil
			}
		}
		all, _ := cmd.Flags().GetBool("all")
		multi := cmd.Flags().Changed("targets") || all && (cmd == status || cmd == monitor || cmd.Parent() != nil && (cmd.Parent().Name() == "observe" || cmd.Parent().Name() == "security"))
		admin := cmd.Parent() == parent && slices.Contains([]string{"add", "edit", "list", "current", "use", "remove", "compare", "overview", "restore", "verify"}, cmd.Name()) || cmd.Name() == "promote"
		if multi || admin {
			if explicit {
				return errors.New("this operation selects profiles explicitly. Omit --server and --env")
			}
			return nil
		}
		if cmd.Flags().Changed("config") {
			if explicit {
				return errors.New("choose --config, --server or --env")
			}
			return nil
		}
		if cmd.Parent() == root && slices.Contains([]string{"mirrors", "version", "init", "update", "uninstall", "analyze", "dockerize", "scan", "help"}, cmd.Name()) {
			if explicit {
				return errors.New("this local command does not use a server profile")
			}
			return nil
		}
		g := fleetFor(*file)
		alias := server
		var err error
		if cmd.Flags().Changed("env") {
			matches, e := g.environment(env)
			if e != nil {
				return e
			}
			if len(matches) != 1 {
				return fmt.Errorf("environment %s has several servers %v. Use --server or deploy --targets @%s", env, matches, env)
			}
			alias = matches[0]
		} else if !explicit {
			alias, err = g.current()
			if err != nil {
				return err
			}
			if alias == "default" {
				return nil
			}
		}
		c, path, err := g.profile(alias)
		if err != nil {
			return fmt.Errorf("server %q: %w", alias, err)
		}
		*file = path
		cmd.Flags().Lookup("config").Changed = true
		fmt.Fprintf(cmd.ErrOrStderr(), "Target %s · %s · %s@%s:%d\n", alias, c.Environment, c.Server.User, c.Server.Host, c.Server.Port)
		return nil
	}
}

func serverAdd(file *string) *cobra.Command {
	var from, host, user, identity, environment, domain string
	var port int
	var envFiles []string
	cmd := command("add NAME", "Register an independent workspace profile", "server add production --host prod.example.com --env-file api=.env.production", nil)
	cmd.Args = cobra.ExactArgs(1)
	f := cmd.Flags()
	f.StringVar(&from, "from", "", "Copy an existing workspace YAML")
	f.StringVar(&host, "host", "", "SSH hostname or address")
	f.StringVar(&user, "user", "", "SSH user")
	f.IntVar(&port, "port", 0, "SSH port")
	f.StringVar(&identity, "identity", "", "SSH key path")
	f.StringVar(&environment, "environment", "", "Environment group (default NAME)")
	f.StringVar(&domain, "domain", "", "Default Caddy domain")
	f.StringSliceVar(&envFiles, "env-file", nil, "PROJECT=.env.NAME for deployment")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		g := fleetFor(*file)
		name := args[0]
		path, err := g.path(name)
		if err != nil || name == "default" {
			return errors.New("use a non-reserved server alias")
		}
		source := from
		if source == "" {
			source = *file
		}
		c, err := load(source)
		if err != nil {
			return err
		}
		if environment == "" {
			environment = name
		}
		c.Environment = environment
		if host != "" {
			c.Server.Host = host
		}
		if user != "" {
			c.Server.User = user
		}
		if f.Changed("port") {
			c.Server.Port = port
		}
		if domain != "" {
			c.Proxy.Type = "caddy"
			c.Proxy.Domain = domain
			if c.Proxy.HTTPS == "" {
				c.Proxy.HTTPS = "auto"
			}
		}
		rebase := func(base, value string) (string, error) {
			if filepath.IsAbs(value) || strings.HasPrefix(value, "~/") {
				return value, nil
			}
			abs, e := filepath.Abs(filepath.Join(base, value))
			if e != nil {
				return "", e
			}
			dest, e := filepath.Abs(g.dir)
			if e != nil {
				return "", e
			}
			return filepath.Rel(dest, abs)
		}
		if identity != "" {
			c.Server.Identity, err = rebase(".", identity)
		} else if c.Server.Identity != "" {
			c.Server.Identity, err = rebase(filepath.Dir(source), c.Server.Identity)
		}
		if err != nil {
			return err
		}
		for n, p := range c.Projects {
			p.Path, err = rebase(filepath.Dir(source), p.Path)
			if err != nil {
				return err
			}
			if from == "" {
				p.EnvFile = ""
			}
			c.Projects[n] = p
		}
		for _, raw := range envFiles {
			n, value, ok := strings.Cut(raw, "=")
			p, found := c.Projects[n]
			if !ok || !found || !candidateEnv(value) {
				return errors.New("use --env-file PROJECT=.env.NAME")
			}
			p.EnvFile = value
			c.Projects[n] = p
		}
		for i := range c.Proxy.Certificates {
			cert := &c.Proxy.Certificates[i]
			for _, field := range []*string{&cert.Cert, &cert.Key, &cert.CA, &cert.Chain} {
				if *field != "" {
					*field = filepath.Join("certs", name, *field)
				}
			}
		}
		if err = c.validate(); err != nil {
			return err
		}
		if err = os.MkdirAll(g.dir, 0700); err != nil {
			return err
		}
		if err = create(path, c); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Registered %s · %s@%s:%d · %s\n", name, c.Server.User, c.Server.Host, c.Server.Port, path)
		if len(c.Proxy.Certificates) > 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "Place manual certificate files under", filepath.Join(g.dir, "certs", name), "and run glx cert validate --server", name)
		}
		return nil
	}
	return cmd
}

func serverCompare(ctx context.Context, file *string) *cobra.Command {
	var remote bool
	cmd := command("compare LEFT RIGHT [PROJECT]", "Compare topology and environment keys without disclosing values", "server compare staging production api --remote", nil)
	cmd.Aliases = []string{"diff"}
	cmd.Args = cobra.RangeArgs(2, 3)
	cmd.Flags().BoolVar(&remote, "remote", false, "Compare active release IDs, image IDs and remote key names")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		g := fleetFor(*file)
		a, fa, e := g.profile(args[0])
		if e != nil {
			return e
		}
		b, fb, e := g.profile(args[1])
		if e != nil {
			return e
		}
		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "%s (%s:%d) → %s (%s:%d)\n", args[0], a.Server.Host, a.Server.Port, args[1], b.Server.Host, b.Server.Port)
		if fingerprint(a.Proxy) != fingerprint(b.Proxy) {
			fmt.Fprintf(out, "Proxy %s %s → %s %s\n", a.Proxy.Domain, a.Proxy.HTTPS, b.Proxy.Domain, b.Proxy.HTTPS)
		}
		both := maps.Clone(a.Projects)
		maps.Copy(both, b.Projects)
		names := slices.Sorted(maps.Keys(both))
		if len(args) == 3 {
			if _, ok := both[args[2]]; !ok {
				return errors.New("unknown project")
			}
			names = args[2:]
		}
		for _, n := range names {
			x, ax := a.Projects[n]
			y, by := b.Projects[n]
			if !ax || !by {
				fmt.Fprintf(out, "%s · present only on %s\n", n, map[bool]string{true: args[0], false: args[1]}[ax])
				continue
			}
			fmt.Fprintf(out, "%s · %s → %s · env %s → %s\n", n, x.Remote, y.Remote, a.envPath(n), b.envPath(n))
			if fingerprint(x) != fingerprint(y) {
				fmt.Fprintf(out, "  project configuration differs · domain %s → %s · dependencies %v → %v\n", x.Domain, y.Domain, a.deps(n), b.deps(n))
				if !slices.Equal(x.Requires, y.Requires) {
					fmt.Fprintf(out, "  remote dependencies %v → %v\n", x.Requires, y.Requires)
				}
			}
			var sets [2]assignments
			for i, f := range []string{fa, fb} {
				c := []config{a, b}[i]
				sets[i] = assignments{}
				if remote {
					s, err := connect(c, f)
					if err != nil {
						return err
					}
					st, err := s.call(ctx, "profile-info", rollout{Root: c.Projects[n].Remote}, nil)
					if err != nil {
						return err
					}
					fmt.Fprintf(out, "  %s · release %s · source %.12s · images %v\n", args[i], st.ActiveRelease, st.Active, st.Images)
					for _, key := range st.Keys {
						sets[i][key] = ""
					}
				} else {
					dirs, err := ciTargets(f, n, true, true)
					if err != nil {
						return err
					}
					values, err := readAssignments(dirs[n], c.envPath(n))
					if err != nil && !os.IsNotExist(err) {
						return err
					}
					if os.IsNotExist(err) {
						fmt.Fprintf(out, "  %s · missing %s\n", args[i], c.envPath(n))
					} else {
						sets[i] = values
					}
				}
			}
			all := maps.Clone(sets[0])
			maps.Copy(all, sets[1])
			for _, key := range slices.Sorted(maps.Keys(all)) {
				l, lok := sets[0][key]
				r, rok := sets[1][key]
				switch {
				case !lok:
					fmt.Fprintln(out, "  +", key)
				case !rok:
					fmt.Fprintln(out, "  -", key)
				case l != r:
					fmt.Fprintln(out, "  changed", key)
				}
			}
		}
		return nil
	}
	return cmd
}

func wrapAll(cmd, all *cobra.Command) {
	var enabled bool
	cmd.Flags().BoolVar(&enabled, "all", false, "Show all registered servers")
	var jsonOut bool
	if cmd.Flags().Lookup("json") == nil {
		cmd.Flags().BoolVar(&jsonOut, "json", false, "Print JSON records")
	}
	run, args := cmd.RunE, cmd.Args
	cmd.Args = func(c *cobra.Command, a []string) error {
		if enabled {
			return cobra.NoArgs(c, a)
		}
		return args(c, a)
	}
	cmd.RunE = func(c *cobra.Command, a []string) error {
		if enabled {
			return all.RunE(c, a)
		}
		if jsonOut {
			return errors.New("--json requires --all")
		}
		return run(c, a)
	}
}

type hostReport struct {
	Name, Environment, Host string
	CPUs                    int
	Busy                    float64
	FreeRAM, FreeDisk       int64
	Running, Total          int
	Error                   string `json:",omitempty"`
}

func fleetStatus(ctx context.Context, file *string, monitor bool) *cobra.Command {
	cmd := command("overview", "Inspect all registered hosts", "server overview --json", nil)
	cmd.Flags().Bool("json", false, "Print JSON records")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		g := fleetFor(*file)
		names, err := g.names()
		if err != nil {
			return err
		}
		if len(names) == 0 {
			return errors.New("register servers with glx server add first")
		}
		follow, _ := cmd.Flags().GetBool("follow")
		asJSON, _ := cmd.Flags().GetBool("json")
		for {
			reports := make([]hostReport, len(names))
			var wg sync.WaitGroup
			limit := make(chan struct{}, 6)
			for i, n := range names {
				wg.Go(func() {
					limit <- struct{}{}
					defer func() { <-limit }()
					r := &reports[i]
					r.Name = n
					cfg, path, e := g.profile(n)
					if e != nil {
						r.Error = e.Error()
						return
					}
					r.Host = cfg.Server.Host
					r.Environment = cfg.Environment
					s, e := connect(cfg, path)
					if e != nil {
						r.Error = e.Error()
						return
					}
					st, e := s.call(ctx, "scan", rollout{Roots: makeRequest(cfg, "").Dirs}, nil)
					if e != nil {
						r.Error = e.Error()
						return
					}
					r.CPUs = st.CPUs
					r.Busy = st.Busy
					r.FreeRAM = st.Memory
					r.FreeDisk = st.Free
					r.Total = len(st.Containers)
					for _, ctr := range st.Containers {
						if ctr.Status == "running" {
							r.Running++
						}
					}
					if st.NoDocker {
						r.Error = "Docker unavailable"
					}
				})
			}
			wg.Wait()
			if err := renderHosts(cmd.OutOrStdout(), reports, asJSON); err != nil && !follow {
				return err
			}
			if !follow || !monitor {
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(3 * time.Second):
			}
		}
	}
	return cmd
}
func renderHosts(out io.Writer, rows []hostReport, asJSON bool) error {
	var failures []error
	for _, r := range rows {
		if r.Error != "" {
			failures = append(failures, fmt.Errorf("%s: %s", r.Name, r.Error))
		}
		if !asJSON {
			fmt.Fprintf(out, "%s · %s · %s · CPU %.1f%% (%d) · free RAM %d MiB · free disk %d MiB · running %d/%d %s\n", r.Name, r.Environment, r.Host, r.Busy, r.CPUs, r.FreeRAM>>20, r.FreeDisk>>20, r.Running, r.Total, r.Error)
		}
	}
	if asJSON {
		if e := json.NewEncoder(out).Encode(rows); e != nil {
			return e
		}
	}
	return errors.Join(failures...)
}
