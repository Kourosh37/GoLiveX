package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

//go:embed remote/security.py
var securityScript string

type securityPolicy struct {
	RequireIsolation bool `yaml:"require_isolation,omitempty"`
	ProtectSecrets   bool `yaml:"protect_secrets,omitempty"`
}
type securityRequest struct {
	SSHFrom             string
	Action, Scope, User string
	Port                int
	TCP                 []int
	Projects            map[string]string
}
type securityFinding struct{ Level, Target, Check, Advice string }

var secretKey = regexp.MustCompile(`(?i)(pass(word|wd)?|token|secret|private[_-]?key|api[_-]?key|access[_-]?key|database_url|redis_url|dsn)$`)
var containerUser = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*(:[a-zA-Z0-9_][a-zA-Z0-9_.-]*)?$`)

func validateIsolation(s runtimeService) error {
	if s.User != "" && !containerUser.MatchString(s.User) {
		return errors.New("expected user or user:group")
	}
	for _, opt := range s.SecurityOpt {
		if opt != "no-new-privileges:true" {
			return errors.New("only no-new-privileges:true is supported")
		}
	}
	if len(s.SecurityOpt) > 1 || len(s.CapDrop) > 1 || len(s.CapDrop) == 1 && s.CapDrop[0] != "ALL" {
		return errors.New("use cap_drop: [ALL] and at most one security_opt")
	}
	if s.Pids < 0 || s.Pids > 4194304 {
		return errors.New("pids_limit must be positive and at most 4194304")
	}
	return nil
}
func isolationGaps(s runtimeService) []string {
	var gaps []string
	user, _, _ := strings.Cut(s.User, ":")
	if strings.Trim(user, "0") == "" || user == "root" {
		gaps = append(gaps, "non-root user")
	}
	if !s.ReadOnly {
		gaps = append(gaps, "read_only")
	}
	if !slices.Contains(s.CapDrop, "ALL") {
		gaps = append(gaps, "cap_drop ALL")
	}
	if !slices.Contains(s.SecurityOpt, "no-new-privileges:true") {
		gaps = append(gaps, "no-new-privileges")
	}
	if s.Pids < 1 {
		gaps = append(gaps, "pids_limit")
	}
	return gaps
}
func projectSecurity(ctx context.Context, name, dir string, stack production) []securityFinding {
	var rows []securityFinding
	add := func(level, target, code, msg string) { rows = append(rows, securityFinding{level, target, code, msg}) }
	entries, err := os.ReadDir(dir)
	if err != nil {
		add("error", name, "secret-files", "Cannot inspect project directory")
	}
	for _, entry := range entries {
		file := entry.Name()
		if !candidateEnv(file) && !strings.HasSuffix(file, ".key") && file != "id_rsa" && file != "id_ed25519" {
			continue
		}
		info, e := entry.Info()
		if e != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			add("error", name, "secret-files", "Use a private regular file (0600) for "+file)
		}
		if checkEnvIgnored(ctx, dir, file) != nil {
			add("error", name, "secret-files", "Untrack and exclude "+file+" from Git")
		}
	}
	for _, service := range slices.Sorted(maps.Keys(stack.Services)) {
		s := stack.Services[service]
		target := name + "/" + service
		if gaps := isolationGaps(s); len(gaps) > 0 {
			add("warning", target, "isolation", "Review "+strings.Join(gaps, ", "))
		}
		for _, key := range slices.Sorted(maps.Keys(s.Environment)) {
			if secretKey.MatchString(key) && s.Environment[key] != "" {
				if !envName.MatchString(key) {
					key = "[invalid key]"
				}
				add("error", target, "inline-secret", "Remove literal "+key+" from Compose and rotate exposed credentials")
			}
		}
		for _, raw := range s.Ports {
			b, e := parseBinding(raw)
			if e == nil && b.address == "0.0.0.0" {
				add("warning", target, "public-port", fmt.Sprintf("Review public container port %d/%s independently of UFW", b.target, b.protocol))
			}
		}
	}
	return rows
}
func enforceSecurity(ctx context.Context, p securityPolicy, name, dir string, stack production) error {
	if !p.ProtectSecrets && !p.RequireIsolation {
		return nil
	}
	for _, r := range projectSecurity(ctx, name, dir, stack) {
		if p.RequireIsolation && r.Check == "isolation" || p.ProtectSecrets && (r.Check == "secret-files" || r.Check == "inline-secret") {
			return fmt.Errorf("%s: %s", r.Target, r.Advice)
		}
	}
	return nil
}
func keyFindings(ctx context.Context, c config, file string) []securityFinding {
	var rows []securityFinding
	inspect := func(target, path string) {
		info, e := os.Lstat(path)
		if e != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || checkEnvIgnored(ctx, filepath.Dir(path), filepath.Base(path)) != nil {
			rows = append(rows, securityFinding{"error", target, "private-key", "Use a private regular key (0600) excluded from Git"})
		}
	}
	key, err := identityPath(c, file)
	if err != nil {
		rows = append(rows, securityFinding{"error", "ssh", "private-key", "Cannot resolve SSH identity"})
	} else if key != "" {
		inspect("ssh", key)
	}
	for _, cert := range c.Proxy.Certificates {
		inspect("tls", filepath.Join(filepath.Dir(file), cert.Key))
	}
	return rows
}

func securityAudit(ctx context.Context, file *string) *cobra.Command {
	var local, remote, strict, asJSON, all bool
	cmd := command("audit", "Check secrets, Compose isolation, server permissions and access policy", "security audit --local", nil)
	f := cmd.Flags()
	f.BoolVar(&local, "local", false, "Inspect workspace files without SSH")
	f.BoolVar(&remote, "remote", false, "Only inspect the selected host")
	f.BoolVar(&strict, "strict", false, "Fail on warnings or errors")
	f.BoolVar(&asJSON, "json", false, "Print a value-free report")
	f.BoolVar(&all, "all", false, "Inspect all registered profiles")
	cmd.MarkFlagsMutuallyExclusive("local", "remote")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		g := fleetFor(*file)
		aliases := []string{""}
		if all {
			var err error
			aliases, err = g.names()
			if err != nil {
				return err
			}
			if len(aliases) == 0 {
				return errors.New("register servers first")
			}
		}
		results := map[string][]securityFinding{}
		failed := false
		for _, alias := range aliases {
			path := *file
			var c config
			var err error
			if all {
				c, path, err = g.profile(alias)
			} else {
				c, err = load(path)
				alias = c.Server.Host
				if err != nil {
					alias = "workspace"
				}
			}
			rows := []securityFinding{}
			if err != nil {
				rows = append(rows, securityFinding{"error", "workspace", "config", "Cannot load server profile"})
			} else {
				if !remote {
					for _, name := range slices.Sorted(maps.Keys(c.Projects)) {
						p, e := loadReview(ctx, path, name, true)
						if e != nil || p.specErr != nil {
							rows = append(rows, securityFinding{"error", name, "compose", "Cannot validate deployment files. Run glx check"})
						}
						if p.dir == "" {
							continue
						}
						rows = append(rows, projectSecurity(ctx, name, p.dir, p.stack)...)
						for _, app := range p.report.Projects {
							for _, issue := range app.Issues {
								if slices.Contains([]string{"env-git", "env-context", "sensitive-build-input", "public-secret", "env-in-image", "docker-socket", "container-isolation", "container-root"}, issue.Code) {
									rows = append(rows, securityFinding{"warning", name, issue.Code, "Review " + filepath.Base(issue.File) + " with glx analyze"})
								}
							}
						}
					}
					rows = append(rows, keyFindings(ctx, c, path)...)
				}
				if !local {
					s, e := connect(c, path)
					if e == nil {
						var st remoteState
						st, e = s.call(ctx, "security", rollout{Security: securityTarget(c, "audit")}, nil)
						rows = append(rows, st.Findings...)
					}
					if e != nil {
						rows = append(rows, securityFinding{"error", "host", "connection", "Audit incomplete. Check verified SSH, sudo and Python"})
					}
				}
			}
			for _, r := range rows {
				if r.Level == "error" || strict && r.Level == "warning" {
					failed = true
				}
			}
			results[alias] = rows
		}
		out := cmd.OutOrStdout()
		if asJSON {
			if e := json.NewEncoder(out).Encode(results); e != nil {
				return e
			}
		} else {
			for _, alias := range slices.Sorted(maps.Keys(results)) {
				fmt.Fprintf(out, "%s · %d findings\n", alias, len(results[alias]))
				for _, r := range results[alias] {
					fmt.Fprintln(out, r.Level, "·", r.Target, "·", r.Check, "·", r.Advice)
				}
			}
		}
		if failed {
			return errors.New("security audit needs attention")
		}
		return nil
	}
	return cmd
}
func securityTarget(c config, action string) *securityRequest {
	req := &securityRequest{Action: action, Scope: action, User: c.Server.User, Port: c.Server.Port, Projects: map[string]string{}}
	for name, p := range c.Projects {
		req.Projects[name] = p.Remote
	}
	return req
}
func securityCommand(ctx context.Context, file *string) *cobra.Command {
	parent := command("security", "Audit projects and manage verified server hardening", "security audit", nil)
	parent.AddCommand(securityAudit(ctx, file))
	for _, spec := range []struct{ action, desc string }{
		{"ssh", "Require public-key authentication and disable root SSH login"},
		{"firewall", "Preserve SSH and allow selected inbound TCP ports using UFW"},
		{"permissions", "Restrict managed remote .env files to 0600"},
		{"status", "Inspect pending changes and saved access policies"},
		{"rollback", "Restore the last saved SSH or firewall policy"},
	} {
		action := spec.action
		cmd := command(action, spec.desc, "security "+action, nil)
		var dry bool
		var ports []int
		var source string
		if action == "rollback" {
			cmd.Use += " ssh|firewall"
			cmd.Args = cobra.ExactArgs(1)
		}
		if action != "status" {
			cmd.Flags().BoolVar(&dry, "dry-run", false, "Preview changes without modifying the server")
		}
		if action == "firewall" {
			cmd.Flags().StringVar(&source, "ssh-from", "", "Admin source CIDR for SSH when enabling inactive UFW")
			cmd.Flags().IntSliceVar(&ports, "allow-tcp", nil, "Additional inbound TCP ports, comma separated")
		}
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			c, e := load(*file)
			if e != nil {
				return e
			}
			op := securityTarget(c, action)
			if action == "rollback" {
				op.Scope = args[0]
				if op.Scope != "ssh" && op.Scope != "firewall" {
					return errors.New("choose ssh or firewall")
				}
			}
			if action == "ssh" && c.Server.User == "root" {
				return errors.New("verify a non-root administrator with public-key login and noninteractive sudo first")
			}
			if action == "firewall" {
				if source != "" {
					prefix, err := netip.ParsePrefix(source)
					if err != nil || prefix.Bits() == 0 || prefix != prefix.Masked() || prefix.Addr().Is4In6() {
						return errors.New("use a specific network or host CIDR for SSH, such as 192.0.2.10/32")
					}
					op.SSHFrom = prefix.String()
				}
				op.TCP = append([]int{op.Port}, ports...)
				if c.Proxy.Type == "caddy" {
					op.TCP = append(op.TCP, 80, 443)
				}
				slices.Sort(op.TCP)
				op.TCP = slices.Compact(op.TCP)
				if len(op.TCP) > 32 || op.TCP[0] < 1 || op.TCP[len(op.TCP)-1] > 65535 {
					return errors.New("choose up to 32 TCP ports in 1–65535 including SSH and Caddy")
				}
			}
			s, e := connect(c, *file)
			if e != nil {
				return e
			}
			access := op.Scope == "ssh" || op.Scope == "firewall"
			if access {
				s.args = append([]string{"-o", "PreferredAuthentications=publickey", "-o", "ControlMaster=no", "-o", "ControlPath=none"}, s.args...)
			}
			req := rollout{Security: op, Dry: true}
			plan, e := s.call(ctx, "security", req, nil)
			if e != nil {
				return e
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "%s@%s:%d\n", op.User, c.Server.Host, op.Port)
			for _, line := range plan.Report {
				fmt.Fprintln(out, line)
			}
			if dry || action == "status" || plan.Revision == "" {
				return nil
			}
			d := prompts(cmd)
			if e = confirmSnapshot(d, strings.ToUpper(action)+" "+c.Server.Host); e != nil {
				return e
			}
			req.Dry = false
			req.Expected = plan.Revision
			st, e := s.call(ctx, "security", req, nil)
			if e != nil {
				if access {
					return fmt.Errorf("access change incomplete. Check glx security status and keep console access until recovery is verified: %w", e)
				}
				return e
			}
			for _, line := range st.Report {
				fmt.Fprintln(out, line)
			}
			if access {
				if st.Active == "unchanged" {
					return nil
				}
				if st.Revision == "" {
					return errors.New("missing verification token. Check security status from the console")
				}
				op.Action = "confirm"
				req.Expected = st.Revision
				verify, cancel := context.WithTimeout(ctx, 45*time.Second)
				defer cancel()
				result, e := s.call(verify, "security", req, nil)
				if e != nil {
					return fmt.Errorf("fresh key login or verification failed. Check automatic rollback and security status from the console: %w", e)
				}
				for _, line := range result.Report {
					fmt.Fprintln(out, line)
				}
			}
			return nil
		}
		parent.AddCommand(cmd)
	}
	return parent
}
