package main

import (
	"context"
	"crypto/rand"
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
	"time"

	"github.com/Kourosh37/GoLiveX/internal/acquire"
	"github.com/Kourosh37/GoLiveX/internal/ci"
	"github.com/Kourosh37/GoLiveX/internal/console"
	"github.com/Kourosh37/GoLiveX/internal/dockerize"
	"go.yaml.in/yaml/v3"
)

const probeImage = "python:3.12-slim-bookworm"
const checkHTTP = `import http.client,sys,time
for i in range(35):
    c=http.client.HTTPConnection("app",int(sys.argv[1]),timeout=2)
    try:
        c.request("GET",sys.argv[2])
        if 200<=c.getresponse().status<400:
            sys.exit(0)
    except (OSError,http.client.HTTPException):
        pass
    finally:
        c.close()
    time.sleep(1)
sys.exit(1)`

type sandbox struct {
	dir, id string
	out     io.Writer
}

func (s sandbox) run(ctx context.Context, live bool, args ...string) (err error) {
	c := exec.CommandContext(ctx, "docker", args...)
	c.Dir = s.dir
	for _, pair := range os.Environ() {
		if !strings.HasPrefix(pair, "COMPOSE_") && !strings.HasPrefix(pair, "BUILDX_") && !strings.HasPrefix(pair, "BUILDKIT_") {
			c.Env = append(c.Env, pair)
		}
	}
	c.Env = append(c.Env, "COMPOSE_DISABLE_ENV_FILE=1", "COMPOSE_PROGRESS=plain")
	// Never forward application stdout, container logs or arbitrary build output.
	if args[0] == "buildx" {
		meter := console.Start(s.out, "Building verification image")
		defer func() { meter.Finish(err == nil) }()
		c.Stderr = &buildProgress{out: s.out, meter: meter, done: map[string]bool{}}
	}
	if live {
		c.Stdout = s.out
		c.Stderr = s.out
	}
	c.WaitDelay = 2 * time.Second
	e := c.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return e
}
func (s sandbox) compose(ctx context.Context, args ...string) error {
	return s.run(ctx, false, append([]string{"compose", "-p", s.id, "-f", "check.yaml"}, args...)...)
}
func (s sandbox) cleanup() (err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	meter := console.Start(s.out, "Cleaning up verification")
	defer func() { meter.Finish(err == nil) }()
	_ = s.run(ctx, false, "rm", "-f", s.id+"-probe")
	if e := s.compose(ctx, "down", "--volumes", "--remove-orphans", "--timeout", "3"); e != nil {
		err = fmt.Errorf("cleanup failed: inspect Docker Compose project %s: %w", s.id, e)
	}
	if s.run(ctx, false, "image", "inspect", s.id) == nil {
		if e := s.run(ctx, false, "image", "rm", s.id); e != nil {
			return errors.Join(err, fmt.Errorf("remove temporary image %s: %w", s.id, e))
		}
	}
	return err
}

// Construct the verification stack only from the newly generated schema.
// Ignore ambient Compose overrides and never reuse host paths or host ports.
func (s sandbox) configure(p dockerize.Plan, stack production) error {
	volumes := map[string]any{}
	// Resolve generated placeholders here. Compose would otherwise give
	// exported shell values precedence over our synthetic env file.
	values := map[string]string{"POSTGRES_PASSWORD": rand.Text()}
	for _, key := range p.Keys {
		values[key] = rand.Text()
	}
	for name, v := range stack.Services {
		v.Restart = ""
		for k, text := range v.Environment {
			if strings.Contains(text, "${") {
				_, tail, _ := strings.Cut(text, "${")
				key, _, _ := strings.Cut(tail, ":")
				if values[key] == "" {
					return errors.New("unknown verification environment reference")
				}
				text = strings.ReplaceAll(text, "${"+key+":?required}", values[key])
			}
			if strings.Contains(text, "$") {
				return errors.New("unresolved verification environment reference")
			}
			v.Environment[k] = text
		}
		v.Ports = nil
		v.EnvFile = nil
		if name == "app" {
			v.Image = s.id
		}
		for i, mount := range v.Volumes {
			_, dest, _ := strings.Cut(mount, ":")
			volumes[name] = map[string]any{}
			v.Volumes[i] = name + ":" + dest
		}
		stack.Services[name] = v
	}
	doc := map[string]any{"services": stack.Services, "networks": map[string]any{"default": map[string]any{"internal": true}}, "volumes": volumes}
	data, e := yaml.Marshal(doc)
	if e != nil {
		return e
	}
	if e = os.WriteFile(filepath.Join(s.dir, "check.yaml"), data, 0600); e != nil {
		return e
	}
	return nil
}
func (s sandbox) probe(ctx context.Context, script string, args ...string) error {
	cmd := []string{"run", "--name", s.id + "-probe", "--rm", "--pull=never", "--network", s.id + "_default", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--user", "10001:10001"}
	cmd = append(cmd, probeImage, "python", "-I", "-c", script)
	return s.run(ctx, false, append(cmd, args...)...)
}
func (s sandbox) check(ctx context.Context, p dockerize.Plan, again bool) (err error) {
	meter := console.Start(s.out, "Checking HTTP readiness")
	defer func() { meter.Finish(err == nil) }()
	if e := s.probe(ctx, checkHTTP, strconv.Itoa(p.Port), p.Health); e != nil {
		return fmt.Errorf("GET %s on app:%d failed. Check bind address, startup and path: %w", p.Health, p.Port, e)
	}
	for _, item := range []struct {
		on          bool
		service     string
		write, read []string
	}{
		{p.Redis, "redis", []string{"redis-cli", "set", "glx_test", "verified"}, []string{"sh", "-ec", `test "$(redis-cli get glx_test)" = verified`}},
		{p.Postgres, "postgres", []string{"psql", "-U", "app", "-d", "app", "-v", "ON_ERROR_STOP=1", "-c", "CREATE TABLE glx_verify AS SELECT 1 AS marker"}, []string{"sh", "-ec", `test "$(psql -U app -d app -Atc 'SELECT marker FROM glx_verify')" = 1`}},
	} {
		if !item.on {
			continue
		}
		args := item.write
		if again {
			args = item.read
		}
		if e := s.compose(ctx, append([]string{"exec", "-T", item.service}, args...)...); e != nil {
			return fmt.Errorf("%s persistence check failed: %w", item.service, e)
		}
	}
	if p.Storage != "" {
		code := "printf verified > " + p.Storage + "/.glx-test"
		if again {
			code = "test \"$(cat " + p.Storage + "/.glx-test)\" = verified"
		}
		if e := s.compose(ctx, "exec", "-T", "app", "sh", "-ec", code); e != nil {
			return fmt.Errorf("check writable storage at %s and shell availability: %w", p.Storage, e)
		}
	}
	return nil
}
func verifyDocker(ctx context.Context, dir string, p dockerize.Plan, stack production, g generation, d dialogue) (err error) {
	ctx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	temp, e := os.MkdirTemp("", "glx-verify-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(temp)
	s := sandbox{temp, "glxcheck" + strings.ToLower(rand.Text()), d.out}
	src := filepath.Join(temp, "src")
	if _, e = ci.VerificationSnapshot(ctx, dir, src, p.Files[".dockerignore"]); e != nil {
		return e
	}
	if e = os.MkdirAll(src, 0700); e != nil {
		return e
	}
	for _, name := range []string{"Dockerfile", ".dockerignore"} {
		if e = os.WriteFile(filepath.Join(src, name), []byte(p.Files[name]), 0600); e != nil {
			return e
		}
	}
	if _, e = os.Lstat(filepath.Join(src, "Dockerfile.dockerignore")); !os.IsNotExist(e) {
		return errors.New("unexpected Dockerfile-specific ignore override")
	}
	if e = s.configure(p, stack); e != nil {
		return e
	}
	if e = s.compose(ctx, "config", "--quiet"); e != nil {
		return fmt.Errorf("Docker Compose rejected the generated verification stack: %w", e)
	}
	images := append(slices.Clone(p.Base), probeImage)
	for _, name := range slices.Sorted(maps.Keys(stack.Services)) {
		if name != "app" {
			images = append(images, stack.Services[name].Image)
		}
	}
	slices.Sort(images)
	var missing []string
	for _, image := range slices.Compact(images) {
		if s.run(ctx, false, "image", "inspect", image) != nil {
			missing = append(missing, image)
		}
	}
	if len(missing) > 0 {
		fmt.Fprintln(d.out, "Missing images ·", strings.Join(missing, ", "))
		if e = d.imageEstimate(ctx, missing); e != nil {
			return e
		}
		fmt.Fprintln(d.out, "Docker reports layer bytes during download. Total depends on shared layers. Images and build cache remain on disk.")
		if e = d.approve(ctx, "Pull these images?"); e != nil {
			return e
		}
		for _, image := range missing {
			meter := console.Start(d.out, "Pulling "+image)
			_, e = acquire.Resolve(ctx, acquire.Docker, image, "", false, false)
			meter.Finish(e == nil)
			if e != nil {
				return fmt.Errorf("pull %s: %w", image, e)
			}
		}
	}

	defer func() { err = errors.Join(err, s.cleanup()) }()
	args := []string{"buildx", "build", "--progress=rawjson", "--builder", "default", "--load", "--tag", s.id}
	if g.network && os.Getenv("GLX_PUBLIC_PACKAGES") == "1" {
		args = append(args, "--build-arg", "GLX_PUBLIC_PACKAGES=1")
	}
	if !g.network {
		args = append(args, "--network=none")
	} else {
		fmt.Fprintln(d.out, "! Build steps can use the network. Package downloads and cache sizes depend on the project.")
	}

	if e = s.run(ctx, false, append(args, "src")...); e != nil {
		return fmt.Errorf("verification build failed; check base images and dependencies. For trusted online builds use --allow-build-network: %w", e)
	}
	for i := 0; i < 2; i++ {
		if i == 1 {
			meter := console.Start(d.out, "Stopping test services")
			e = s.compose(ctx, "stop", "--timeout", "5")
			meter.Finish(e == nil)
			if e != nil {
				return e
			}
		}
		up := []string{"up", "--detach", "--no-build", "--pull", "never", "--wait", "--wait-timeout", "90"}
		if i == 1 {
			up = append(up, "--force-recreate")
		}
		meter := console.Start(d.out, []string{"Starting services", "Testing restart"}[i])
		e = s.compose(ctx, up...)
		meter.Finish(e == nil)
		if e != nil {
			return fmt.Errorf("service startup failed; check health and synthetic environment compatibility: %w", e)
		}
		if e = s.check(ctx, p, i == 1); e != nil {
			return e
		}
	}
	fmt.Fprintln(d.out, "✓ Startup, HTTP readiness and restart checks passed")
	return nil
}
