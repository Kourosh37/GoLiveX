// Package acquire resolves public, immutable images without disclosing private
// repository paths to third parties. Docker verifies manifests and layer hashes.
package acquire

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

//go:embed mirrors.json
var database []byte
var mirrors map[string][]string
var host = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]+[a-z0-9](:[0-9]{1,5})?$`)
var pinned = regexp.MustCompile(`^([a-z0-9][a-z0-9._/-]*)@sha256:[0-9a-f]{64}$`)

func init() {
	if e := json.Unmarshal(database, &mirrors); e != nil {
		panic(e)
	}
}

//go:embed platforms.json
var indexData []byte
var children map[string]map[string]string

func init() {
	if err := json.Unmarshal(indexData, &children); err != nil {
		panic(err)
	}
}

func PlatformDigest(ref, platform string) string {
	return children[ref][strings.TrimPrefix(platform, "linux/")]
}

func Sources(ref string, public bool, platform ...string) []string {
	sources := []string{ref}
	match := pinned.FindStringSubmatch(ref)
	if match == nil {
		return sources
	}
	registry, path := "docker.io", ref
	if first, rest, ok := strings.Cut(ref, "/"); ok && strings.Contains(first, ".") {
		registry, path = first, rest
	}
	if !strings.Contains(path, "/") {
		path = "library/" + path
	}
	if !public && !(registry == "docker.io" && strings.HasPrefix(path, "library/")) {
		return sources
	}
	list := mirrors[registry]
	if registry == "docker.io" {
		if custom := os.Getenv("GLX_DOCKER_MIRROR"); host.MatchString(custom) {
			list = append([]string{custom}, list...)
		}
	}
	for _, h := range list {
		candidate := h + "/" + path
		if h == "docker-mirror.liara.ir" && len(platform) > 0 {
			if d := PlatformDigest(ref, platform[0]); d != "" {
				candidate = strings.Split(candidate, "@")[0] + "@" + d
			}
		}
		sources = append(sources, candidate)
	}
	return sources
}

var imageID = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
var locks sync.Map

type Runner func(context.Context, ...string) (string, error)

func Docker(ctx context.Context, args ...string) (string, error) {
	b, e := exec.CommandContext(ctx, "docker", args...).Output()
	return strings.TrimSpace(string(b)), e
}

func Resolve(ctx context.Context, run Runner, ref, platform string, public, offline bool) (string, error) {
	return resolve(ctx, run, ref, platform, public, offline, Probe)
}
func resolve(ctx context.Context, run Runner, ref, platform string, public, offline bool, probe func(context.Context, string) bool) (string, error) {
	key := platform + " " + ref
	val, _ := locks.LoadOrStore(key, new(sync.Mutex))
	mu := val.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	ctx, stop := context.WithTimeout(ctx, 12*time.Minute)
	defer stop()
	sources := Sources(ref, public, platform)
	inspect := func(src string) string {
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		line, e := run(c, "image", "inspect", "--format", "{{.Os}}/{{.Architecture}} {{.Id}}", src)
		arch, id, ok := strings.Cut(line, " ")
		if e != nil || !ok || platform != "" && arch != platform || !imageID.MatchString(id) {
			return ""
		}
		return id
	}
	for _, src := range sources {
		if id := inspect(src); id != "" {
			return id, nil
		}
	}
	if !offline {
		if Mirrorable(ref) {
			// Keep normal Docker credentials and tag freshness on the primary path.
			c, cancel := context.WithTimeout(ctx, 5*time.Minute)
			args := []string{"pull"}
			if platform != "" {
				args = append(args, "--platform", platform)
			}
			_, e := run(c, append(args, ref)...)
			cancel()
			if e == nil {
				if id := inspect(ref); id != "" {
					return id, nil
				}
			}
			if pin := tagPin(ctx, ref); pin != "" {
				id, err := resolve(ctx, run, pin, platform, true, false, probe)
				if err == nil {
					if _, err = run(ctx, "image", "tag", id, ref); err != nil {
						return "", err
					}
					return id, nil
				}
				return "", err
			}
		}
		sources = rank(ctx, sources, probe)
		for attempt := 0; attempt < 2; attempt++ {
			for _, src := range sources {
				if ctx.Err() != nil {
					return "", ctx.Err()
				}
				args := []string{"pull"}
				if platform != "" {
					args = append(args, "--platform", platform)
				}
				c, cancel := context.WithTimeout(ctx, 5*time.Minute)
				_, e := run(c, append(args, src)...)
				cancel()
				if e == nil {
					if id := inspect(src); id != "" {
						return id, nil
					}
				}
			}
		}
	}
	return "", fmt.Errorf("missing Docker image %s (%s)", ref, platform)
}
