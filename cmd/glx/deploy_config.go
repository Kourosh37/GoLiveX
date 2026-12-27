package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

type buildSpec struct{ Context, Dockerfile, Target string }
type endpoint struct {
	WebSocket             bool     `yaml:"websocket,omitempty" json:",omitempty"`
	Upstreams             []string `yaml:"upstreams,omitempty" json:",omitempty"`
	Balance               string   `yaml:"balance,omitempty" json:",omitempty"`
	HealthPath            string   `yaml:"health_path,omitempty" json:",omitempty"`
	TLS                   string   `yaml:"-" json:",omitempty"`
	Slot                  string   `yaml:"-" json:",omitempty"`
	Service, Path, Domain string
	Port                  int
}
type migration struct {
	Service, Command string
	Backup           string   `yaml:"backup,omitempty"`
	BackupCommand    string   `yaml:"backup_command,omitempty"`
	Rollback         string   `yaml:"rollback,omitempty"`
	Compatible       bool     `yaml:"backward_compatible,omitempty"`
	Paths            []string `yaml:"paths,omitempty"`
}
type deployment struct {
	Databases          map[string]databaseSpec `yaml:"-"`
	Compose            string
	Builds             map[string]buildSpec
	Required, Generate []string
	Migrations         *migration
	Routes, Checks     []endpoint
}
type runtimeService struct {
	Init        bool              `yaml:"init,omitempty"`
	StopGrace   string            `yaml:"stop_grace_period,omitempty"`
	Tmpfs       []string          `yaml:"tmpfs,omitempty"`
	Labels      map[string]string `yaml:"labels,omitempty"`
	User        string            `yaml:"user,omitempty"`
	ReadOnly    bool              `yaml:"read_only,omitempty"`
	CapDrop     []string          `yaml:"cap_drop,omitempty"`
	SecurityOpt []string          `yaml:"security_opt,omitempty"`
	Pids        int               `yaml:"pids_limit,omitempty"`
	Memory      string            `yaml:"mem_limit,omitempty"`
	CPUs        float64           `yaml:"cpus,omitempty"`
	Networks    attachments       `yaml:"networks,omitempty"`
	Image       string            `yaml:"image"`
	Command     []string          `yaml:"command,omitempty"`
	Restart     string            `yaml:"restart,omitempty"`
	Ports       []string          `yaml:"ports,omitempty"`
	Volumes     []string          `yaml:"volumes,omitempty"`
	Environment map[string]string `yaml:"environment,omitempty"`
	EnvFile     []string          `yaml:"env_file,omitempty"`
	Depends     conditions        `yaml:"depends_on,omitempty"`
	Health      *struct {
		StartPeriod       string `yaml:"start_period,omitempty"`
		Test              []string
		Interval, Timeout string `yaml:",omitempty"`
		Retries           int    `yaml:",omitempty"`
	} `yaml:"healthcheck,omitempty"`
}
type production struct {
	Services map[string]runtimeService
	Networks map[string]stackNetwork `yaml:"networks,omitempty"`
}

var envName = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]*$")
var routePath = regexp.MustCompile("^/[a-zA-Z0-9_./-]*$")
var imageRef = regexp.MustCompile("^[a-z0-9][a-zA-Z0-9._:/@-]*$")
var memoryLimit = regexp.MustCompile(`^[1-9][0-9]{0,8}[kKmMgG]?[bB]?$`)
var volumePath = regexp.MustCompile(`^\./data(/[A-Za-z0-9_.-]+)*:/[A-Za-z0-9_./-]+(:ro|:rw)?$`)

func readSpec(dir, name string, dst any) error {
	if !filepath.IsLocal(name) || strings.ContainsAny(name, "\\:") || path.Clean(name) != name {
		return fmt.Errorf("unsafe deployment input %q", name)
	}
	f, e := os.Open(filepath.Join(dir, name))
	if e != nil {
		return e
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return fmt.Errorf("invalid file %s", name)
	}
	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	if dec.Decode(dst) != nil || dec.Decode(new(any)) != io.EOF {
		return fmt.Errorf("%s: expected one valid document with supported fields", name)
	}
	return nil
}

// Only read deployment inputs inside the captured source tree.
func parseDeploy(dir, domain string, owners map[string]bool) (deployment, production, error) {
	return parseProject(dir, domain, owners, project{})
}
func parseProject(dir, domain string, owners map[string]bool, proj project) (deployment, production, error) {
	var spec struct {
		Version  int
		Deploy   deployment
		Database map[string]databaseSpec
	}
	var p production
	if e := readSpec(dir, "glx-deploy.yaml", &spec); e != nil {
		return deployment{}, p, e
	}
	d := spec.Deploy
	if spec.Version != 1 {
		return d, p, errors.New("glx-deploy.yaml requires version 1")
	}
	if e := readSpec(dir, d.Compose, &p); e != nil {
		return d, p, e
	}
	if e := p.validateGraph(); e != nil {
		return d, p, e
	}
	has := func(s string) bool { _, ok := p.Services[s]; return ok }
	if len(p.Services) == 0 {
		return d, p, errors.New("missing production services")
	}
	for name, b := range d.Builds {
		if b.Context == "" {
			b.Context = "."
		}
		if b.Dockerfile == "" {
			b.Dockerfile = "Dockerfile"
		}
		for _, v := range []string{b.Context, b.Dockerfile} {
			if !filepath.IsLocal(v) || path.Clean(v) != v || strings.ContainsAny(v, "\\:") {
				return d, p, errors.New("unsafe build path")
			}
		}
		info, e := os.Stat(filepath.Join(dir, b.Context, b.Dockerfile))
		if !has(name) || e != nil || !info.Mode().IsRegular() || b.Target != "" && !label.MatchString(b.Target) {
			return d, p, fmt.Errorf("invalid build or missing snapshot Dockerfile for %s", name)
		}
		d.Builds[name] = b
	}
	for name, s := range p.Services {
		if err := validateIsolation(s); err != nil {
			return d, p, fmt.Errorf("%s: %w", name, err)
		}
		_, build := d.Builds[name]
		if !dnsLabel.MatchString(name) || build != (s.Image == "") || !build && !imageRef.MatchString(s.Image) {
			return d, p, fmt.Errorf("%s: choose one build or literal image", name)
		}
		if s.CPUs < 0 || s.CPUs > 65536 || s.CPUs != s.CPUs || s.Memory != "" && !memoryLimit.MatchString(s.Memory) {
			return d, p, fmt.Errorf("%s: invalid cpus or mem_limit", name)
		}
		for _, raw := range s.Ports {
			b, e := parseBinding(raw)
			if e != nil {
				return d, p, e
			}
			if b.address == "0.0.0.0" && privateService(s.Image, b.target) {
				return d, p, fmt.Errorf("%s: keep data services private; use 127.0.0.1 or a shared network", name)
			}
		}
		for _, v := range s.Volumes {
			if !volumePath.MatchString(v) || strings.Contains(v, "..") {
				return d, p, errors.New("mounts must use ./data")
			}
		}
		for _, v := range s.EnvFile {
			if v != ".env" {
				return d, p, errors.New("only .env is supported")
			}
		}
		for v := range s.Depends {
			if !has(v) || v == name {
				return d, p, errors.New("invalid depends_on")
			}
		}
	}
	seen := map[string]bool{}
	for _, k := range append(append([]string{}, d.Required...), d.Generate...) {
		if !envName.MatchString(k) || seen[k] {
			return d, p, errors.New("invalid or duplicate environment key")
		}
		seen[k] = true
	}
	if m := d.Migrations; m != nil && (!has(m.Service) || strings.TrimSpace(m.Command) == "") {
		return d, p, errors.New("invalid migration")
	}
	if m := d.Migrations; m != nil {
		native := false
		for _, db := range spec.Database {
			if db.Backup.Enabled && db.Backup.Before.Migration {
				native = true
			}
		}
		if m.Backup != "" && m.Backup != "required" || m.Backup == "required" && !native && strings.TrimSpace(m.BackupCommand) == "" {
			return d, p, errors.New("migrations.backup: required needs backup_command or enabled database backup before migration")
		}
		for _, v := range m.Paths {
			if !filepath.IsLocal(v) || path.Clean(v) != v {
				return d, p, errors.New("invalid migration path")
			}
		}
	}
	if proj.Routes != nil {
		d.Routes = *proj.Routes
	} else if proj.Domain != "" && len(d.Routes) == 0 {
		r, e := defaultRoute(d, "", 0)
		if e != nil {
			return d, p, e
		}
		d.Routes = []endpoint{r}
	}
	for i, x := range append(append([]endpoint{}, d.Routes...), d.Checks...) {
		if !has(x.Service) || len(p.Services[x.Service].Labels) > 0 || x.Port < 1 || x.Port > 65535 || !routePath.MatchString(x.Path) || path.Clean(x.Path) != x.Path {
			return d, p, errors.New("invalid HTTP endpoint")
		}
		if x.WebSocket && i < len(d.Routes) {
			return d, p, errors.New("websocket probes belong in checks")
		}
		if e := validatePool(x, i < len(d.Routes)); e != nil {
			return d, p, e
		}
		if i >= len(d.Routes) {
			if x.Domain != "" {
				return d, p, errors.New("checks use internal addresses")
			}
			continue
		}
		if x.Domain == "" {
			x.Domain = domain
		}
		x.Domain = strings.ToLower(x.Domain)
		key := x.Domain + x.Path
		if domain == "" || !hostname(x.Domain) || !strings.Contains(x.Domain, ".") || owners[key] {
			return d, p, fmt.Errorf("invalid or conflicting route %s", key)
		}
		owners[key] = true
		d.Routes[i] = x
	}
	d.Databases = spec.Database
	if err := discoverDatabases(&d, p); err != nil {
		return d, p, err
	}
	return d, p, nil
}

func planAction(active, same, force bool) string {
	if !active {
		return "install"
	}
	if same && !force {
		return "no-op"
	}
	return "update"
}

func validatePool(ep endpoint, route bool) error {
	if len(ep.Upstreams) == 0 {
		if ep.Balance != "" || ep.HealthPath != "" {
			return errors.New("balance and health_path require upstreams")
		}
		return nil
	}
	if !route || !slices.Contains([]string{"", "first", "round_robin", "least_conn"}, ep.Balance) || len(ep.Upstreams) > 32 {
		return errors.New("configure up to 32 route upstreams with first, round_robin or least_conn")
	}
	if ep.HealthPath != "" && (!routePath.MatchString(ep.HealthPath) || path.Clean(ep.HealthPath) != ep.HealthPath) {
		return errors.New("invalid load balancer health path")
	}
	seen := map[string]bool{}
	for _, addr := range ep.Upstreams {
		h, p, e := net.SplitHostPort(addr)
		port, err := strconv.Atoi(p)
		if e != nil || err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != p || seen[addr] || (!hostname(h) && net.ParseIP(h).To4() == nil) || strings.ContainsAny(addr, "[]") {
			return errors.New("upstreams must be distinct hostname:port or IPv4:port addresses")
		}
		seen[addr] = true
	}
	return nil
}
