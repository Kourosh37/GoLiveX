package ci

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

const File = "glx-ci.yaml"

type Config struct {
	Version int
	CI      Pipeline
}
type Pipeline struct {
	Image      string   `yaml:"image,omitempty"`
	Dockerfile string   `yaml:"dockerfile,omitempty"`
	Target     string   `yaml:"target,omitempty"`
	Compose    string   `yaml:"compose,omitempty"`
	Service    string   `yaml:"service,omitempty"`
	CPUs       float64  `yaml:"cpus,omitempty"`
	Memory     string   `yaml:"memory,omitempty"`
	Timeout    string   `yaml:"timeout,omitempty"`
	Cache      []string `yaml:"cache,omitempty"`
	Stages     []Stage
}
type Stage struct {
	Name     string
	Parallel bool `yaml:"parallel,omitempty"`
	Steps    []Step
}
type Step struct {
	Name    string
	Run     string
	Timeout string `yaml:"timeout,omitempty"`
}

var cachePath = regexp.MustCompile(`^/[a-zA-Z0-9_./-]+$`)
var simple = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
var imageName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/@:-]*$`)
var memory = regexp.MustCompile(`^[1-9][0-9]*[mMgG]$`)

func local(s string) bool {
	return filepath.IsLocal(s) && !strings.HasPrefix(s, "-") && !strings.ContainsAny(s, "\n\r")
}
func decode(data []byte, dst any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("expected one YAML document")
	}
	return nil
}
func Parse(data []byte) (Pipeline, error) {
	var cfg Config
	if err := decode(data, &cfg); err != nil {
		return Pipeline{}, fmt.Errorf("%s: %w", File, err)
	}
	p := cfg.CI
	if cfg.Version != 1 || len(p.Stages) == 0 {
		return p, errors.New("expected version 1 and ci.stages")
	}
	modes := 0
	for _, s := range []string{p.Image, p.Dockerfile, p.Compose} {
		if s != "" {
			modes++
		}
	}
	if modes != 1 {
		return p, errors.New("choose exactly one of image, dockerfile or compose")
	}
	if p.Image != "" && !imageName.MatchString(p.Image) || p.Dockerfile != "" && !local(p.Dockerfile) || p.Target != "" && (p.Dockerfile == "" || !simple.MatchString(p.Target)) {
		return p, errors.New("invalid image, Dockerfile path or target")
	}
	if p.Compose != "" && (!local(p.Compose) || !simple.MatchString(p.Service)) || p.Compose == "" && p.Service != "" {
		return p, errors.New("compose requires a relative file and service")
	}
	if p.CPUs < 0 || p.CPUs > 1024 || p.CPUs != p.CPUs || p.Memory != "" && !memory.MatchString(p.Memory) {
		return p, errors.New("invalid resource limits: use cpus: 2 and memory: 2g")
	}
	if p.Timeout == "" {
		p.Timeout = "15m"
	}
	if !durationOK(p.Timeout) {
		return p, errors.New("timeout must be positive and at most 24h")
	}
	seen := map[string]bool{}
	for _, dir := range p.Cache {
		if !cachePath.MatchString(dir) || strings.Contains(dir, "..") || dir == "/work" || strings.HasPrefix(dir, "/work/") || path.Clean(dir) != dir || seen[dir] {
			return p, fmt.Errorf("invalid cache directory %q", dir)
		}
		seen[dir] = true
	}
	stages := map[string]bool{}
	for _, s := range p.Stages {
		k := strings.ToLower(s.Name)
		if !simple.MatchString(k) || stages[k] || len(s.Steps) == 0 {
			return p, fmt.Errorf("invalid, duplicate or empty stage %q", s.Name)
		}
		stages[k] = true
		names := map[string]bool{}
		for _, step := range s.Steps {
			n := strings.ToLower(step.Name)
			if !simple.MatchString(n) || names[n] || strings.TrimSpace(step.Run) == "" || step.Timeout != "" && !durationOK(step.Timeout) {
				return p, fmt.Errorf("invalid or duplicate step %q in %s", step.Name, s.Name)
			}
			names[n] = true
		}
	}
	return p, nil
}
func durationOK(s string) bool {
	d, e := time.ParseDuration(s)
	return e == nil && d > 0 && d <= 24*time.Hour
}

func Init(dir string) error {
	has := func(file string) bool {
		i, e := os.Stat(filepath.Join(dir, file))
		return e == nil && i.Mode().IsRegular()
	}
	p := Pipeline{}
	add := func(stage, name, cmd string) {
		if len(p.Stages) == 0 || p.Stages[len(p.Stages)-1].Name != stage {
			p.Stages = append(p.Stages, Stage{Name: stage, Parallel: stage == "quality"})
		}
		s := &p.Stages[len(p.Stages)-1]
		s.Steps = append(s.Steps, Step{Name: name, Run: cmd})
	}
	switch {
	case has("package.json"):
		var pkg struct {
			Scripts        map[string]string
			PackageManager string
		}
		data, e := os.ReadFile(filepath.Join(dir, "package.json"))
		if e != nil {
			return e
		}
		if e = json.Unmarshal(data, &pkg); e != nil {
			return e
		}
		p.Image = "node:24-bookworm"
		p.Cache = []string{"/root/.npm"}
		tool, install := "npm", "npm install"
		switch {
		case has("pnpm-lock.yaml"):
			tool, install = "pnpm", "corepack enable && pnpm install --frozen-lockfile"
			p.Cache = []string{"/root/.local/share/pnpm", "/root/.cache/node"}
		case strings.HasPrefix(pkg.PackageManager, "pnpm@"):
			tool, install = "pnpm", "corepack enable && pnpm install"
			p.Cache = []string{"/root/.local/share/pnpm", "/root/.cache/node"}
		case has("yarn.lock"):
			tool, install = "yarn", "corepack enable && yarn install --frozen-lockfile"
			p.Cache = []string{"/root/.cache"}
		case strings.HasPrefix(pkg.PackageManager, "yarn@"):
			tool, install = "yarn", "corepack enable && yarn install"
			p.Cache = []string{"/root/.cache"}
		case has("package-lock.json"):
			install = "npm ci"
		}
		add("prepare", "install", install)
		for _, x := range [][3]string{{"quality", "lint", "lint"}, {"quality", "format", "format:check"}, {"quality", "types", "typecheck"}, {"tests", "test", "test"}, {"tests", "integration", "test:integration"}, {"build", "build", "build"}} {
			if pkg.Scripts[x[2]] != "" {
				add(x[0], x[1], tool+" run "+x[2])
			}
		}
	case has("go.mod"):
		p.Image = "golang:1.26-bookworm"
		p.Cache = []string{"/go/pkg/mod", "/root/.cache/go-build"}
		add("quality", "vet", "go vet ./...")
		add("tests", "test", "go test -count=1 ./...")
		add("build", "build", "go build ./...")
	case has("pyproject.toml"):
		p.Image = "python:3.12"
		p.Cache = []string{"/root/.cache/pip"}
		add("prepare", "install", "pip install . pytest")
		add("tests", "test", "python -m pytest")
	case has("Cargo.toml"):
		p.Image = "rust:1"
		p.Cache = []string{"/usr/local/cargo/registry"}
		add("tests", "test", "cargo test")
		add("build", "build", "cargo build --release")
	case has("Makefile"):
		p.Image = "buildpack-deps:bookworm"
		add("tests", "test", "make test")
	case has("Dockerfile"):
		p.Dockerfile = "Dockerfile"
		add("build", "smoke", "test -d /work")
	default:
		for _, name := range []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"} {
			if !has(name) {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return err
			}
			var spec struct{ Services map[string]any }
			if err = yaml.Unmarshal(data, &spec); err != nil {
				return err
			}
			for _, key := range sortedKeys(spec.Services) {
				p.Compose = name
				p.Service = key
				break
			}
			if p.Service != "" {
				break
			}
		}
		if p.Service == "" {
			return errors.New("no supported project detected; create glx-ci.yaml manually")
		}
		add("build", "smoke", "test -d /work")
	}
	data, err := yaml.Marshal(Config{1, p})
	if err != nil {
		return err
	}
	if _, err = Parse(data); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, File), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(data)
	return err
}
