package main

import (
	"bytes"
	"errors"
	"fmt"
	"go.yaml.in/yaml/v3"
	"io"
	"net"
	"os"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata"
)

type setupOptions struct {
	Timezone    string `yaml:"timezone,omitempty"`
	Swap        string `yaml:"swap,omitempty"`
	Docker      *bool  `yaml:"docker,omitempty"`
	LogRotation *bool  `yaml:"log_rotation,omitempty"`
}

type config struct {
	Security    securityPolicy `yaml:"security,omitempty"`
	Monitoring  monitorPolicy  `yaml:"monitoring,omitempty"`
	Environment string         `yaml:"environment,omitempty"`
	Version     int
	Name        string
	Server      struct {
		Host, User string
		Port       int
		Identity   string       `yaml:"identity,omitempty"`
		Setup      setupOptions `yaml:"setup,omitempty"`
	}
	Proxy struct {
		Type         string
		Domain       string            `yaml:"domain,omitempty"`
		HTTPS        string            `yaml:"https,omitempty"`
		Certificates []certificateSpec `yaml:"certificates,omitempty"`
	}
	Projects map[string]project
}
type project struct {
	Adopt        *legacySource `yaml:"adopt,omitempty"`
	EnvFile      string        `yaml:"env_file,omitempty"`
	Requires     []string      `yaml:"requires,omitempty"`
	Path, Remote string
	Domain       string      `yaml:"domain,omitempty"`
	Routes       *[]endpoint `yaml:"routes,omitempty"`
	Depends      []string    `yaml:"depends_on,omitempty"`
	Shares       []share     `yaml:"shares,omitempty"`
	Memory       int         `yaml:"memory_mib,omitempty"`
	Disk         int         `yaml:"disk_mib,omitempty"`
	CPU          float64     `yaml:"cpus,omitempty"`
}
type share struct {
	Service, Consumer, Client, Alias, Credential string
	Account                                      string `yaml:"account,omitempty"`
	Database                                     string `yaml:"database,omitempty"`
	Grant                                        string `yaml:"grant,omitempty"`
	Revoke                                       string `yaml:"revoke,omitempty"`
}

var label = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$`)
var dnsLabel = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
var remoteDir = regexp.MustCompile(`^/opt/[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

func hostname(s string) bool {
	if len(s) > 253 {
		return false
	}
	for _, part := range strings.Split(s, ".") {
		if !dnsLabel.MatchString(part) {
			return false
		}
	}
	return strings.Trim(s, "0123456789.") != ""
}
func (c config) validate() error {
	if _, err := c.Monitoring.normalized(c.Projects); err != nil {
		return err
	}
	switch {
	case c.Environment != "" && (!label.MatchString(c.Environment) || !candidateEnv(".env."+c.Environment)):
		return errors.New("invalid environment name")
	case c.Version != 1:
		return errors.New("version: set schema version to 1")
	case !label.MatchString(c.Name):
		return errors.New("name: use 1–63 letters, digits, _ or -, starting with a letter or digit")
	case net.ParseIP(c.Server.Host) == nil && !hostname(c.Server.Host):
		return errors.New("server.host: enter an IP or hostname without a port")
	case !label.MatchString(c.Server.User):
		return errors.New("server.user: enter an SSH username such as deploy")
	case c.Server.Port < 1 || c.Server.Port > 65535:
		return errors.New("server.port: use 1–65535")
	case strings.ContainsAny(c.Server.Identity, "\x00\r\n%") || strings.Contains(c.Server.Identity, "${"):
		return errors.New("server.identity: use a local key path without SSH expansion tokens")
	case c.Server.Setup.Swap != "" && c.Server.Setup.Swap != "auto" && c.Server.Setup.Swap != "off":
		return errors.New("server.setup.swap: choose auto or off")
	case strings.HasPrefix(c.Server.Setup.Timezone, "/") || strings.Contains(c.Server.Setup.Timezone, ".."):
		return errors.New("server.setup.timezone: use a timezone such as Asia/Tehran")
	case c.Proxy.Type == "caddy":
		if !hostname(c.Proxy.Domain) || !strings.Contains(c.Proxy.Domain, ".") {
			return errors.New("proxy.domain: use a domain such as app.example.com")
		}
		if err := c.validateTLS(); err != nil {
			return err
		}
	case c.Proxy.Type != "none":
		return errors.New("proxy.type: choose caddy or none")
	case c.Proxy.Domain != "" || c.Proxy.HTTPS != "" || len(c.Proxy.Certificates) > 0:
		return errors.New("proxy: remove domain and https when type is none")
	}
	if zone := c.Server.Setup.Timezone; zone != "" {
		if _, err := time.LoadLocation(zone); err != nil || zone == "Local" {
			return errors.New("server.setup.timezone: unknown IANA timezone")
		}
	}
	if len(c.Projects) == 0 {
		return errors.New("projects: add at least one project")
	}
	seen := map[string]bool{}
	for name, p := range c.Projects {
		if !label.MatchString(name) {
			return fmt.Errorf("projects.%q: use a simple project name like backend", name)
		}
		if strings.TrimSpace(p.Path) == "" || strings.ContainsAny(p.Path, "\r\n\x00") {
			return fmt.Errorf("projects.%s.path: provide a local directory", name)
		}
		if !remoteDir.MatchString(p.Remote) || p.Remote == "/opt/caddy" || seen[p.Remote] {
			return fmt.Errorf("projects.%s.remote: choose a unique /opt/<directory> other than /opt/caddy", name)
		}
		seen[p.Remote] = true
		if p.Adopt != nil {
			if err := p.Adopt.validate(p); err != nil {
				return fmt.Errorf("projects.%s.adopt: %w", name, err)
			}
		}
		if err := c.validateProject(p); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	for name, p := range c.Projects {
		if p.Adopt != nil && seen[p.Adopt.Root] {
			return fmt.Errorf("projects.%s.adopt.root overlaps a GLX destination", name)
		}
	}
	_, err := c.order("", true)
	return err
}

func load(file string) (config, error) {
	var c config
	f, err := os.Open(file)
	if err != nil {
		return c, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return c, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return c, errors.New("expected a regular YAML file up to 1 MiB")
	}
	dec := yaml.NewDecoder(io.LimitReader(f, 1<<20))
	dec.KnownFields(true)
	if err = dec.Decode(&c); err != nil {
		if errors.Is(err, io.EOF) {
			return c, errors.New("empty configuration")
		}
		return c, err
	}
	if dec.Decode(new(any)) != io.EOF {
		return c, errors.New("use exactly one YAML document")
	}
	return c, c.validate()
}

func encode(c config) ([]byte, error) {
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(c); err != nil {
		return nil, err
	}
	return b.Bytes(), enc.Close()
}
func create(file string, c config) error {
	if err := c.validate(); err != nil {
		return err
	}
	data, err := encode(c)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(file)
	}
	return err
}
func checkHost(s string) error {
	if net.ParseIP(s) == nil && !hostname(s) {
		return errors.New("Enter a hostname or IP without a port")
	}
	return nil
}
