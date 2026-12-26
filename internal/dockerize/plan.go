// Package dockerize translates analysis facts into reviewable deployment files.
// It never executes project commands or copies environment values.
package dockerize

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Kourosh37/GoLiveX/internal/analyze"
	"go.yaml.in/yaml/v3"
)

type Options struct {
	Runtime, Version, Start, Health, Storage string
	Port                                     int
	Dev, Postgres, Redis                     bool
}
type Plan struct {
	Options
	Files map[string]string
	Keys  []string
	Notes []string
	Base  []string
}
type facts map[string][]string

func (f facts) has(kind, name string) bool { return slices.Contains(f[kind], name) }
func (f facts) one(kind string) string {
	if len(f[kind]) == 1 {
		return f[kind][0]
	}
	return ""
}
func (f facts) first(kind string, choices ...string) string {
	for _, v := range choices {
		if f.has(kind, v) {
			return v
		}
	}
	return ""
}
func index(p analyze.Project) facts {
	f := facts{}
	for _, v := range p.Facts {
		// Previously generated files must not become inputs to runtime selection.
		fromSource := false
		for _, file := range v.Evidence {
			switch file {
			case "Dockerfile", "compose.yaml", "compose.dev.yaml", "glx-deploy.yaml", ".env.example":
				continue
			}
			fromSource = true
		}
		if fromSource {
			f[v.Kind] = append(f[v.Kind], v.Name)
		}
	}
	return f
}

var simplePath = regexp.MustCompile(`^/[A-Za-z0-9_./-]*$`)
var tag = regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,3}){0,2}$`)
var command = regexp.MustCompile(`^[a-zA-Z0-9_./@-]+( [a-zA-Z0-9_./@:=+-]+)*$`)

func New(r analyze.Report, files map[string]bool, o Options) (Plan, error) {
	plan := Plan{Options: o, Files: map[string]string{}}
	if r.Incomplete {
		return plan, errors.New("partial analysis: resolve skipped inputs or select a smaller directory")
	}
	if len(r.Projects) == 0 || r.Projects[0].Root != "." {
		return plan, errors.New("select an application directory, not the workspace containing it")
	}
	p := r.Projects[0]
	f := index(p)
	for _, i := range p.Issues {
		switch i.Code {
		case "lock-conflict", "manager-conflict":
			return plan, errors.New(i.Advice)
		case "runtime-conflict":
			if o.Version == "" {
				return plan, errors.New("conflicting runtime versions: choose --version explicitly")
			}
		case "invalid-config":
			if i.File == "package.json" || i.File == "composer.json" {
				return plan, fmt.Errorf("repair %s first", i.File)
			}
		case "loopback-bind", "development-mode", "public-secret", "service-ownership", "persistence", "migration-plan":
			plan.Notes = append(plan.Notes, i.Advice)
		}
	}
	if len(r.Projects) > 1 {
		plan.Notes = append(plan.Notes, "Nested projects detected. Only the selected root will be configured. Check workspace dependencies.")
	}
	if o.Runtime == "" {
		var candidates []string
		for _, item := range []struct {
			name string
			ok   bool
		}{
			{"go", files["go.mod"]}, {"node", files["package.json"]}, {"python", f.has("manifest", "Python") || files["app.py"] || files["main.py"] || files["manage.py"]},
			{"rust", files["Cargo.toml"]}, {"ruby", files["Gemfile"]}, {"php", files["composer.json"] || files["index.php"]}, {"java", files["pom.xml"] || files["build.gradle"] || files["build.gradle.kts"]}, {"dotnet", f.has("manifest", ".NET")}, {"deno", files["deno.json"]},
		} {
			if item.ok {
				candidates = append(candidates, item.name)
			}
		}
		if len(candidates) == 0 && files["index.html"] {
			candidates = append(candidates, "static")
		}
		if len(candidates) != 1 {
			return plan, fmt.Errorf("cannot choose one runtime (%s): select the app directory or specify --runtime", strings.Join(candidates, ", "))
		}
		plan.Runtime = candidates[0]
	}
	if o.Start != "" && !command.MatchString(o.Start) {
		return plan, errors.New("use a literal --start command with simple space-separated arguments and no shell syntax or secrets")
	}
	if o.Version != "" && !tag.MatchString(o.Version) {
		return plan, errors.New("--version must be a numeric runtime version")
	}
	if plan.Port == 0 {
		if len(f["port"]) > 1 {
			return plan, fmt.Errorf("multiple ports detected (%s): choose --port", strings.Join(f["port"], ", "))
		}
		plan.Port, _ = strconv.Atoi(f.one("port"))
		if plan.Port == 0 {
			plan.Port = map[string]int{"python": 8000, "ruby": 3000, "node": 3000}[plan.Runtime]
			if plan.Port == 0 {
				plan.Port = 8080
			}
			plan.Notes = append(plan.Notes, "No unique application port detected. Review the default or set --port.")
		}
	}
	if plan.Port < 1 || plan.Port > 65535 {
		return plan, errors.New("port must be 1–65535")
	}
	if plan.Health == "" {
		plan.Health = f.first("health endpoint", "/readyz", "/ready", "/healthz", "/health")
		if plan.Health == "" {
			plan.Health = f.one("health endpoint")
		}
		if plan.Health == "" {
			plan.Health = "/"
			plan.Notes = append(plan.Notes, "Using GET / for readiness. Set --health if this is not a successful endpoint.")
		}
	}
	if !simplePath.MatchString(plan.Health) || path.Clean(plan.Health) != plan.Health {
		return plan, errors.New("use a clean HTTP path for --health")
	}
	if o.Storage != "" && (!simplePath.MatchString(o.Storage) || path.Clean(o.Storage) != o.Storage || !strings.HasPrefix(o.Storage, "/app/")) {
		return plan, errors.New("--storage must be a clean directory under /app/")
	}
	if files["Dockerfile.dockerignore"] {
		return plan, errors.New("review Dockerfile.dockerignore first: it overrides generated exclusions")
	}
	if e := plan.recipe(f, files); e != nil {
		return plan, e
	}
	plan.Files[".dockerignore"] = ignore
	plan.config(f)
	return plan, nil
}

const ignore = `**/.git
**/.golivex
**/*.glx
**/database.dump
**/database.dump.*
**/.env*
**/*.env
**/.npmrc
**/.netrc
**/.ssh
**/.docker
**/.aws
**/.kube
**/.gnupg
**/*.pem
**/*.key
**/*.p12
**/*.pfx
**/certs
**/certificates
**/id_rsa
**/id_ed25519
**/credentials.json
**/secrets
**/node_modules
**/.venv
**/venv
**/__pycache__
**/.next
**/.nuxt
**/.output
**/target
**/dist
**/coverage
**/*.log
**/*.sqlite*
**/*.db
**/data
**/uploads
**/backups
Dockerfile
compose*.y*ml
docker-compose*.y*ml
glx-*.yaml
golivex.yaml
`

func (p *Plan) config(f facts) {
	keys := map[string]bool{}
	for _, k := range f["reference"] {
		if !f.has("possible default", k) && !f.has("public build key", k) {
			keys[k] = true
		}
	}
	for _, k := range []string{"PORT", "HOST", "HOSTNAME", "NODE_ENV", "PATH", "HOME", "PWD", "USER", "SHELL", "TERM", "PYTHONPATH", "RAILS_ENV", "APP_ENV", "ASPNETCORE_URLS", "ASPNETCORE_ENVIRONMENT"} {
		delete(keys, k)
	}
	if len(f["public build key"]) > 0 {
		p.Notes = append(p.Notes, "Review public build variables separately. No values are embedded in images.")
	}
	env := map[string]string{"PORT": strconv.Itoa(p.Port), "HOST": "0.0.0.0"}
	app := map[string]any{"restart": "unless-stopped", "environment": env}
	services := map[string]any{"app": app}
	var deps, generated []string
	if p.Postgres {
		delete(keys, "DATABASE_URL")
		delete(keys, "POSTGRES_PASSWORD")
		generated = append(generated, "POSTGRES_PASSWORD")
		services["postgres"] = map[string]any{"image": "postgres:18.6-bookworm", "restart": "unless-stopped", "environment": map[string]string{"POSTGRES_USER": "app", "POSTGRES_DB": "app", "POSTGRES_PASSWORD": "${POSTGRES_PASSWORD:?required}"}, "volumes": []string{"./data/postgres:/var/lib/postgresql"}, "healthcheck": health("pg_isready", "-U", "app", "-d", "app")}
		env["DATABASE_URL"] = "postgresql://app:${POSTGRES_PASSWORD:?required}@postgres:5432/app"
		deps = append(deps, "postgres")
	}
	if p.Redis {
		delete(keys, "REDIS_URL")
		services["redis"] = map[string]any{"image": "redis:8.2.13-bookworm", "restart": "unless-stopped", "volumes": []string{"./data/redis:/data"}, "command": []string{"redis-server", "--appendonly", "yes"}, "healthcheck": health("redis-cli", "ping")}
		env["REDIS_URL"] = "redis://redis:6379/0"
		deps = append(deps, "redis")
	}
	if len(deps) > 0 {
		app["depends_on"] = deps
	}
	if p.Storage != "" {
		app["volumes"] = []string{"./data/app:" + p.Storage}
		p.Notes = append(p.Notes, "Prepare ./data/app with write access for the runtime UID before deployment.")
	}
	p.Keys = slices.Sorted(maps.Keys(keys))
	for _, key := range p.Keys {
		env[key] = "${" + key + ":?required}"
	}
	var example strings.Builder
	example.WriteString("# Names only. Supply private values outside version control.\n")
	for _, key := range append(slices.Clone(p.Keys), generated...) {
		fmt.Fprintln(&example, key+"=")
	}
	p.Files[".env.example"] = example.String()
	cfg := map[string]any{"compose": "compose.yaml", "builds": map[string]any{"app": map[string]string{"context": ".", "dockerfile": "Dockerfile"}}, "checks": []any{map[string]any{"service": "app", "port": p.Port, "path": p.Health}}}
	if len(p.Keys) > 0 {
		cfg["required"] = p.Keys
	}
	if len(generated) > 0 {
		cfg["generate"] = generated
	}
	p.Files["glx-deploy.yaml"] = encode(map[string]any{"version": 1, "deploy": cfg})
	p.Files["compose.yaml"] = encode(map[string]any{"services": services})
	if p.Dev {
		app["build"] = "."
		app["ports"] = []string{fmt.Sprintf("127.0.0.1:%d:%d", p.Port, p.Port)}
		volumes := map[string]any{}
		for name, s := range services {
			svc := s.(map[string]any)
			delete(svc, "restart")
			if mounts, ok := svc["volumes"].([]string); ok {
				_, dest, _ := strings.Cut(mounts[0], ":")
				mounts[0] = name + "-dev:" + dest
				volumes[name+"-dev"] = map[string]any{}
			}
		}
		p.Files["compose.dev.yaml"] = encode(map[string]any{"services": services, "volumes": volumes})
	}
}
func health(args ...string) map[string]any {
	return map[string]any{"test": append([]string{"CMD"}, args...), "interval": "3s", "timeout": "3s", "retries": 15}
}
func encode(v any) string {
	b, e := yaml.Marshal(v)
	if e != nil {
		panic(e)
	}
	return string(b)
}
func cmd(s string) string { b, _ := json.Marshal(strings.Fields(s)); return "CMD " + string(b) + "\n" }
