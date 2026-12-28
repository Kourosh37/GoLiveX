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

	"github.com/spf13/cobra"
)

// Subsets always include providers, and never keep edges to excluded consumers.
func projectSubset(c config, names []string) (config, []string, error) {
	order, e := c.order("", true)
	if e != nil {
		return c, nil, e
	}
	if len(names) == 0 {
		return c, order, nil
	}
	keep := map[string]bool{}
	for _, name := range names {
		deps, err := c.order(name, true)
		if err != nil {
			return c, nil, err
		}
		for _, n := range deps {
			keep[n] = true
		}
	}
	c.Projects = maps.Clone(c.Projects)
	for n, p := range c.Projects {
		if !keep[n] {
			delete(c.Projects, n)
			continue
		}
		p.Shares = slices.DeleteFunc(slices.Clone(p.Shares), func(s share) bool { return !keep[s.Consumer] })
		c.Projects[n] = p
	}
	c.Monitoring.Backups = maps.Clone(c.Monitoring.Backups)
	for k := range c.Monitoring.Backups {
		n, _, _ := strings.Cut(k, "/")
		if !keep[n] {
			delete(c.Monitoring.Backups, k)
		}
	}
	return c, slices.DeleteFunc(order, func(n string) bool { return !keep[n] }), c.validate()
}

func remoteRoots(c config, order []string) []string {
	roots := make([]string, 0, len(order))
	for _, n := range order {
		roots = append(roots, c.Projects[n].Remote)
	}
	return roots
}

type destinationFlags struct {
	host, user, key, profile string
	port                     int
}

func (d *destinationFlags) flags(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&d.host, "host", "", "New SSH IP address or hostname")
	f.StringVar(&d.user, "user", "", "SSH user")
	f.IntVar(&d.port, "port", 0, "SSH port")
	f.StringVar(&d.key, "identity", "", "Local SSH identity")
	f.StringVar(&d.profile, "profile", "", "Save as a new server profile")
}
func (d destinationFlags) apply(c *config) error {
	if d.host != "" {
		c.Server.Host = d.host
	}
	if d.user != "" {
		c.Server.User = d.user
	}
	if d.port != 0 {
		c.Server.Port = d.port
	}
	if d.key != "" {
		key := d.key
		if !strings.HasPrefix(key, "~/") {
			var err error
			key, err = filepath.Abs(key)
			if err != nil {
				return err
			}
		}
		c.Server.Identity = key
	}
	return c.validate()
}
func rebaseConfig(c *config, source, target string) error {
	rebase := func(v string) (string, error) {
		if v == "" || filepath.IsAbs(v) || strings.HasPrefix(v, "~/") {
			return v, nil
		}
		a, e := filepath.Abs(filepath.Join(filepath.Dir(source), v))
		if e != nil {
			return "", e
		}
		b, e := filepath.Abs(filepath.Dir(target))
		if e != nil {
			return "", e
		}
		return filepath.Rel(b, a)
	}
	var e error
	if c.Server.Identity, e = rebase(c.Server.Identity); e != nil {
		return e
	}
	for n, p := range c.Projects {
		if p.Path, e = rebase(p.Path); e != nil {
			return e
		}
		c.Projects[n] = p
	}
	return nil
}
func newProfile(file, name string) (string, error) {
	if name == "" || name == "default" {
		return "", errors.New("use --profile with a new non-default name")
	}
	path, e := fleetFor(file).path(name)
	if e != nil {
		return "", e
	}
	if _, e = os.Lstat(path); !os.IsNotExist(e) {
		return "", errors.New("choose an unused profile name")
	}
	return path, nil
}
func changeIP(ctx context.Context, file *string) *cobra.Command {
	var dst destinationFlags
	var names []string
	var dry bool
	cmd := command("set-ip [HOST]", "Update SSH settings locally or create a profile for selected projects", "server set-ip 192.0.2.10 --projects api,worker --profile east", nil)
	cmd.Aliases = []string{"change-ip"}
	cmd.Args = cobra.MaximumNArgs(1)
	dst.flags(cmd)
	cmd.Flags().StringSliceVar(&names, "projects", nil, "Select projects and their dependencies for a new profile")
	cmd.Flags().BoolVar(&dry, "dry-run", false, "Print the change without saving")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) > 0 {
			if dst.host != "" {
				return errors.New("pass HOST or --host once")
			}
			dst.host = args[0]
		}
		if dst.host == "" && dst.port == 0 && dst.key == "" && dst.user == "" {
			return errors.New("provide a host or SSH settings")
		}
		if len(names) > 0 && dst.profile == "" {
			return errors.New("use --profile for a subset to keep other projects on the original server")
		}
		src, e := load(*file)
		if e != nil {
			return e
		}
		original := fingerprint(src)
		c, order, e := projectSubset(src, names)
		if e != nil {
			return e
		}
		path := *file
		if dst.profile != "" {
			path, e = newProfile(*file, dst.profile)
			if e != nil {
				return e
			}
			if e = rebaseConfig(&c, *file, path); e != nil {
				return e
			}
		}
		if e = dst.apply(&c); e != nil {
			return e
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s → %s@%s:%d · %s · %v · local SSH settings only\n", src.Server.Host, c.Server.User, c.Server.Host, c.Server.Port, path, order)
		if dry {
			return nil
		}
		if dst.profile != "" {
			if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
				return e
			}
			return create(path, c)
		}
		return rewriteConfig(ctx, path, func(tmp string) error {
			current, err := load(tmp)
			if err != nil {
				return err
			}
			if fingerprint(current) != original {
				return errors.New("configuration changed")
			}
			b, err := encode(c)
			if err != nil {
				return err
			}
			return os.WriteFile(tmp, b, 0600)
		})
	}
	return cmd
}

func uninstallProjects(ctx context.Context, file *string) *cobra.Command {
	var dry, all bool
	cmd := command("uninstall [PROJECT...]", "Remove managed containers and routes on the server, retaining project files and data", "project uninstall worker api --dry-run", nil)
	cmd.Flags().BoolVar(&dry, "dry-run", false, "Inspect without stopping services")
	cmd.Flags().BoolVar(&all, "all", false, "Uninstall all active projects in the selected workspace")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if (len(args) == 0) != all {
			return errors.New("choose project names or --all")
		}
		c, e := load(*file)
		if e != nil {
			return e
		}
		order, e := c.order("", true)
		if e != nil {
			return e
		}
		for _, n := range args {
			if _, ok := c.Projects[n]; !ok {
				return fmt.Errorf("unknown project %s", n)
			}
		}
		if !all {
			for _, n := range order {
				if !slices.Contains(args, n) {
					for _, dep := range c.deps(n) {
						if slices.Contains(args, dep) {
							return fmt.Errorf("include dependent project %s", n)
						}
					}
				}
			}
			order = slices.DeleteFunc(order, func(n string) bool { return !slices.Contains(args, n) })
		}
		slices.Reverse(order)
		s, e := connect(c, *file)
		if e != nil {
			return e
		}
		r := rollout{Roots: remoteRoots(c, order), Domain: c.Proxy.Domain, Dry: true, Force: all}
		st, e := s.call(ctx, "project-uninstall", r, nil)
		if e != nil {
			return e
		}
		d := prompts(cmd)
		printSnapshot(d, st)
		if dry || len(st.Report) == 0 {
			return nil
		}
		fmt.Fprintln(d.out, "Remove these containers and routes. Keep data, environment, volumes and local projects.")
		if e = confirmSnapshot(d, c.Server.Host); e != nil {
			return e
		}
		r.Dry = false
		r.Expected = st.Revision
		_, e = s.call(ctx, "project-uninstall", r, nil)
		return e
	}
	return cmd
}
