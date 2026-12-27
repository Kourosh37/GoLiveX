package ci

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Kourosh37/GoLiveX/internal/acquire"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Only allow isolated service definitions. Never execute the development stack.
type service struct {
	Image       string            `json:"image"`
	Environment map[string]string `json:"environment,omitempty"`
	Command     []string          `json:"command,omitempty"`
	Healthcheck *health           `json:"healthcheck,omitempty"`
}
type health struct {
	Test     []string `json:"test"`
	Interval string   `json:"interval,omitempty"`
	Timeout  string   `json:"timeout,omitempty"`
	Retries  int      `json:"retries,omitempty"`
}
type engine struct {
	p                    Pipeline
	opts                 Options
	out                  *output
	dir, id, key, source string
	services             map[string]service
	runner               service
	composeFile          string
	created              bool
}

type limited struct {
	sync.Mutex
	b        []byte
	overflow bool
}

func (l *limited) Write(p []byte) (int, error) {
	l.Lock()
	defer l.Unlock()
	const maxBytes = 1 << 20
	n := len(p)
	if len(l.b)+n > maxBytes {
		l.overflow = true
	}
	if !l.overflow {
		l.b = append(l.b, p...)
	}
	return n, nil
}

func (d *engine) docker(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Dir = d.dir
	if args[0] == "cp" {
		reader, writer := io.Pipe()
		defer reader.Close()
		cmd.Stdin = reader
		go func() { writer.CloseWithError(archive(d.dir, writer)) }()
	}
	cmd.WaitDelay = time.Second
	for _, pair := range os.Environ() {
		if !strings.HasPrefix(pair, "COMPOSE_") {
			cmd.Env = append(cmd.Env, pair)
		}
	}
	cmd.Env = append(cmd.Env, "COMPOSE_DISABLE_ENV_FILE=1", "COMPOSE_PROGRESS=plain")
	var stdout, stderr limited
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	text := string(stdout.b) + "\n" + string(stderr.b)
	if stdout.overflow || stderr.overflow {
		text += "\n[output truncated at 1 MiB per stream]"
	}
	if err != nil || name != "inspect" && !strings.HasPrefix(name, "Remove ") && name != "Start runner" {
		d.out.detail(name, text, err != nil)
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return strings.TrimSpace(string(stdout.b)), nil
}

func newEngine(p Pipeline, opts Options, out *output, dir, key, source string) (*engine, error) {
	b := make([]byte, 10)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	d := &engine{p: p, opts: opts, out: out, dir: dir, key: key, source: source, id: fmt.Sprintf("glx%x", b), runner: service{Image: p.Image}}
	if p.Dockerfile != "" {
		if opts.Offline && opts.NoCache {
			return nil, errors.New("offline Dockerfile mode needs a cached build; remove --no-cache")
		}
		if _, err := os.Stat(filepath.Join(dir, p.Dockerfile)); err != nil {
			return nil, err
		}
		d.runner.Image = "glx-ci-" + key + ":" + source
	}
	if p.Compose != "" {
		data, err := os.ReadFile(filepath.Join(dir, p.Compose))
		if err != nil {
			return nil, err
		}
		var spec struct{ Services map[string]service }
		if err = decode(data, &spec); err != nil {
			return nil, fmt.Errorf("use an isolated CI Compose file: %w", err)
		}
		for k, s := range spec.Services {
			if !simple.MatchString(k) || !imageName.MatchString(s.Image) {
				return nil, fmt.Errorf("invalid service or image: %s", k)
			}
			for key, value := range s.Environment {
				if sensitive.MatchString(key) && value != "" {
					out.masks = append(out.masks, value)
				}
				if !simple.MatchString(key) {
					return nil, errors.New("invalid environment name")
				}
			}
		}
		var ok bool
		d.runner, ok = spec.Services[p.Service]
		if !ok {
			return nil, fmt.Errorf("missing runner service %s", p.Service)
		}
		delete(spec.Services, p.Service)
		d.services = spec.Services
	}
	return d, nil
}

func (d *engine) compose(args ...string) []string {
	return append([]string{"compose", "--project-name", d.id, "--file", d.composeFile}, args...)
}

func (d *engine) prepare(ctx context.Context) (string, error) {
	return d.resolve(ctx, false)
}

func (d *engine) resolve(ctx context.Context, inspectOnly bool) (string, error) {
	endpoint, err := d.docker(ctx, "inspect", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
	if err != nil {
		return "", err
	}
	if h := os.Getenv("DOCKER_HOST"); h != "" && os.Getenv("DOCKER_CONTEXT") == "" {
		endpoint = h
	}
	if !strings.HasPrefix(endpoint, "unix://") && !strings.HasPrefix(endpoint, "npipe://") {
		return "", errors.New("local CI requires a local Docker socket")
	}
	if d.p.Dockerfile != "" && !d.opts.Offline && !inspectOnly {
		args := []string{"build", "-f", d.p.Dockerfile, "-t", d.runner.Image}
		if d.p.Target != "" {
			args = append(args, "--target", d.p.Target)
		}
		if d.opts.NoCache {
			args = append(args, "--no-cache")
		}
		if _, err = d.docker(ctx, "Build CI image", append(args, ".")...); err != nil {
			return "", err
		}
	}
	refs := map[string]bool{d.runner.Image: true}
	for _, s := range d.services {
		refs[s.Image] = true
	}
	var ids []string
	for _, ref := range sortedKeys(refs) {
		id, e := d.docker(ctx, "inspect", "image", "ls", "--no-trunc", "--quiet", ref)
		if e != nil {
			return "", e
		}
		if id == "" {
			if d.opts.Offline || inspectOnly {
				return "", fmt.Errorf("inspection: missing local image %s; prepare it online first", ref)
			}
			if id, e = acquire.Resolve(ctx, acquire.Docker, ref, "", false, false); e != nil {
				return "", e
			}
		} else {
			id, e = d.docker(ctx, "inspect", "image", "inspect", "--format", "{{.Id}}", ref)
			if e != nil {
				return "", e
			}
		}
		for name, svc := range d.services {
			if svc.Image == ref {
				svc.Image = id
				d.services[name] = svc
			}
		}
		ids = append(ids, id)
		if ref == d.runner.Image {
			d.runner.Image = id
		}
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprint("v0.4.0", ids, d.opts.Offline, d.opts.NoCache)))), nil
}

func (d *engine) start(ctx context.Context) error {
	args := []string{"run", "--detach", "--init", "--pull=never", "--name", d.id, "--workdir", "/work", "--entrypoint", "/bin/sh", "--security-opt=no-new-privileges", "--cap-drop=ALL", "--user", "0:0"}
	if d.p.CPUs > 0 {
		args = append(args, "--cpus", strconv.FormatFloat(d.p.CPUs, 'f', -1, 64))
	}
	if d.p.Memory != "" {
		args = append(args, "--memory", d.p.Memory)
	}
	for _, key := range sortedKeys(d.runner.Environment) {
		args = append(args, "-e", key+"="+d.runner.Environment[key])
	}
	args = append(args, "-e", "CI=true")
	if !d.opts.NoCache {
		for _, target := range d.p.Cache {
			key := fmt.Sprintf("glx-cache-%s-%x", d.key, sha256.Sum256([]byte(target)))
			args = append(args, "--mount", "type=volume,source="+key+",target="+target)
		}
	}
	if len(d.services) > 0 {
		data, err := json.Marshal(map[string]any{"services": d.services, "networks": map[string]any{"default": map[string]bool{"internal": d.opts.Offline}}})
		if err != nil {
			return err
		}
		d.composeFile = filepath.Join(filepath.Dir(d.dir), "services.json")
		if err = os.WriteFile(d.composeFile, []byte(strings.ReplaceAll(string(data), "$", "$$")), 0600); err != nil {
			return err
		}
		if _, err = d.docker(ctx, "Start services", d.compose("up", "-d", "--wait", "--wait-timeout", "120", "--pull", "never", "--no-build")...); err != nil {
			return err
		}
		args = append(args, "--network", d.id+"_default")
	} else if d.opts.Offline {
		args = append(args, "--network", "none")
	}
	args = append(args, d.runner.Image, "-c", "while :; do sleep 3600; done")
	d.created = true
	if _, err := d.docker(ctx, "Start runner", args...); err != nil {
		return err
	}
	_, err := d.docker(ctx, "Copy source", "cp", "-", d.id+":/work")
	return err
}
func (d *engine) close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var e1, e2 error
	if d.created {
		_, e1 = d.docker(ctx, "Remove runner", "rm", "-fv", d.id)
	}
	if d.composeFile != "" {
		_, e2 = d.docker(ctx, "Remove services", d.compose("down", "--volumes", "--timeout", "3")...)
	}
	return errors.Join(e1, e2)
}

// Normalize ownership so a capability-free container can edit its private copy.
func archive(dir string, dst io.Writer) error {
	tw := tar.NewWriter(dst)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		h := &tar.Header{Name: filepath.ToSlash(rel), Size: info.Size(), Mode: int64(info.Mode().Perm() | 0600)}
		if err = tw.WriteHeader(h); err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return err
	}
	return tw.Close()
}
