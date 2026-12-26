package analyze

import (
	"encoding/json"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
)

var runtimeFiles = map[string]string{".nvmrc": "Node.js", ".node-version": "Node.js", ".python-version": "Python", ".ruby-version": "Ruby", ".java-version": "Java", ".tool-versions": "toolchain", "runtime.txt": "runtime", "rust-toolchain.toml": "Rust", "global.json": ".NET"}
var settings = words("schema.prisma application.properties application.yml application.yaml appsettings.json settings.ini .dockerignore .gitignore glx-deploy.yaml Procfile Makefile nginx.conf Caddyfile crontab")

func metadata(n string) bool {
	return manifest(n) != "" || runtimeFiles[n] != "" || settings[n] || envFile(n) || dockerfile(n) || composeFile(n)
}

var envIgnore = regexp.MustCompile(`(?m)^\s*(?:\*\*/|/)?\.env\*?\s*$`)
var jsTools = words("npm yarn pnpm bun")
var pyTools = words("Pipenv Poetry PDM uv")

func (d *detector) discover(names []string) {
	for _, rel := range names {
		n := path.Base(rel)
		if lang := languages[path.Ext(n)]; lang != "" {
			d.fact("language", lang, rel)
		}
		if tool := manifest(n); tool != "" {
			d.fact("manifest", tool, rel)
			if tool == "workspace" {
				d.workspace = true
			}
			switch tool {
			case "Python":
				if n == "Pipfile" {
					d.fact("package manager", "Pipenv", rel)
				} else if strings.HasPrefix(n, "requirements") {
					d.fact("package manager", "pip", rel)
				}
			case "Go":
				d.fact("package manager", "Go modules", rel)
			case "Rust":
				d.fact("package manager", "Cargo", rel)
			case "Dart":
				d.fact("package manager", "Dart pub", rel)
			case "Node.js", "workspace":
			default:
				d.fact("toolchain", tool, rel)
			}
		}
		if tool := locks[n]; tool != "" {
			d.fact("lockfile", tool, rel)
			if n == rel {
				d.locks[tool] = rel
				d.fact("package manager", tool, rel)
			}
		}
		if label := configLabel(n); label != "" {
			d.fact("configuration", label, rel)
			switch label {
			case "Next.js", "Nuxt", "Astro", "Angular", "NestJS", "Vue", "Django", "Laravel", "Gatsby", "Vite", "Hugo", "MkDocs", "Docusaurus":
				d.fact("framework", label, rel)
			case "Prisma", "Drizzle", "Alembic":
				d.fact("migration tooling", label, rel)
			}
		}
		if envFile(n) && !envTemplate.MatchString(n) {
			d.hasEnv = true
		}
		if dockerfile(n) {
			d.fact("container", "Dockerfile", rel)
		}
		if composeFile(n) {
			d.fact("container", "Compose", rel)
		}
		if n == ".dockerignore" {
			d.fact("configuration", "Docker ignore rules", rel)
		}
		if n == "index.html" {
			d.fact("entrypoint", "HTML", rel)
		}
		if n == "wsgi.py" || n == "asgi.py" {
			d.fact("entrypoint", n, rel)
		}
		if n == "manage.py" {
			d.fact("migration tooling", "Django", rel)
		}
		if n == "artisan" {
			d.fact("migration tooling", "Laravel", rel)
		}
		if n == "crontab" {
			d.fact("schedule", "cron", rel)
		}
		if strings.Contains("/"+rel, "/migrations/") || strings.Contains("/"+rel, "/db/migrate/") {
			d.fact("migration", "migration files", rel)
		}
		if strings.HasSuffix(n, ".sqlite3") || strings.HasSuffix(n, ".sqlite") {
			d.fact("storage", "SQLite file", rel)
		}
	}
	for _, group := range []map[string]bool{jsTools, pyTools} {
		var found []string
		for _, tool := range slices.Sorted(maps.Keys(d.locks)) {
			if group[tool] {
				found = append(found, d.locks[tool])
			}
		}
		if len(found) > 1 {
			d.issue("blocker", "lock-conflict", strings.Join(found, ", "), "Choose a package manager and reconcile its lockfiles.")
		}
	}
}

var versionPattern = regexp.MustCompile(`^[vV~^<>=0-9][0-9.vxX*~^<>= |,+-]{0,40}$`)

func (d *detector) runtime(name, v, file string) {
	v = strings.TrimSpace(v)
	if versionPattern.MatchString(v) {
		d.fact("runtime", name+" "+v, file)
		if name == "Node.js" {
			d.nodePin(v, file)
		}
	}
}

var majorSuffix = regexp.MustCompile(`/v[0-9]+$`)

func (d *detector) dependency(token, file string) {
	token = strings.ToLower(token)
	if strings.HasPrefix(token, "github.com/") {
		token = majorSuffix.ReplaceAllString(token, "")
	}
	for _, rule := range []struct {
		kind  string
		table map[string]string
	}{
		{"framework", frameworks}, {"tool", tools}, {"external service", services},
		{"worker", workers},
		{"schedule", schedulers}, {"migration tooling", migrations},
	} {
		if label := rule.table[token]; label != "" {
			d.fact(rule.kind, label, file)
			d.fact("dependency", token, file)
		}
	}
}

type packageJSON struct {
	Scripts                                                               map[string]string
	Dependencies, DevDependencies, PeerDependencies, OptionalDependencies map[string]any
	Engines                                                               map[string]string
	PackageManager                                                        string
	Workspaces                                                            json.RawMessage
	Main                                                                  string
}

func (d *detector) node(file, body string) {
	var p packageJSON
	if json.Unmarshal([]byte(body), &p) != nil {
		d.invalid(file)
		return
	}
	if len(p.Workspaces) > 0 {
		d.workspace = true
		d.fact("configuration", "JavaScript workspace", file)
	}
	d.runtime("Node.js", p.Engines["node"], file)
	tool, _, _ := strings.Cut(p.PackageManager, "@")
	if !jsTools[tool] {
		tool = ""
	}
	for _, candidate := range []string{"pnpm", "yarn", "bun", "npm"} {
		if lock := d.locks[candidate]; lock != "" {
			if p.PackageManager != "" && tool != "" && tool != candidate {
				d.issue("blocker", "manager-conflict", file, "Align packageManager with "+lock+".")
			}
			if tool == "" {
				tool = candidate
			}
		}
	}
	if tool == "" && d.files["pnpm-workspace.yaml"] != "" {
		tool = "pnpm"
	}
	if tool == "" && d.parent != nil {
		tool = d.parent.manager
		if tool == "" {
			for _, t := range []string{"pnpm", "yarn", "bun", "npm"} {
				if d.parent.locks[t] != "" {
					tool = t
					break
				}
			}
		}
	}
	if tool == "" {
		tool = "npm"
		d.issue("warning", "lock-missing", file, "Confirm the package manager and pin dependencies, or use the workspace lockfile.")
	}
	d.manager = tool
	d.fact("package manager", tool, file)
	for _, group := range []map[string]any{p.Dependencies, p.DevDependencies, p.OptionalDependencies, p.PeerDependencies} {
		for dep := range group {
			d.dependency(dep, file)
		}
	}
	for _, item := range []struct{ kind, names string }{
		{"build", "build build:prod build:production generate"},
		{"start", "start:prod start:production start serve"},
		{"development", "dev start:dev preview"},
		{"migration", "migrate db:migrate migration:run migrate:deploy prisma:migrate"},
		{"worker", "worker start:worker queue"},
		{"schedule", "cron schedule"},
		{"test", "test lint typecheck"},
	} {
		for _, name := range strings.Fields(item.names) {
			if script := p.Scripts[name]; script != "" {
				d.fact("script", name, file)
				d.fact(item.kind, tool+" run "+name, file)
				if item.kind == "start" || item.kind == "development" {
					d.network(file, script)
				}
				if item.kind == "start" && (strings.Contains(script, " --watch") || strings.Contains(script, " dev") || strings.Contains(script, "nodemon")) {
					d.issue("warning", "dev-start", file, "Review development flags in the start script.")
				}
			}
		}
	}
	if p.Main != "" {
		d.fact("entrypoint", "package main", file)
	}
}
func (d *detector) invalid(file string) {
	d.issue("blocker", "invalid-config", file, "Repair the malformed or unsupported configuration before deployment.")
}

var depToken = regexp.MustCompile(`[a-zA-Z0-9@][a-zA-Z0-9@._/-]*`)
var runtimeDirective = regexp.MustCompile(`(?im)^\s*(?:go|requires-python|python|ruby|rust-version|java.version|nodejs|node|java|elixir|php)\s*[:= ]+\s*["']?([v~^<>=0-9][0-9.x*~^<>=, |+-]*)`)
var runtimeName = regexp.MustCompile(`(?i)[a-z.]+(-[a-z]+)?`)
var dotnetTarget = regexp.MustCompile(`(?i)<TargetFramework>net([0-9.]+)</TargetFramework>`)
var javaTarget = regexp.MustCompile(`<(?:java.version|maven.compiler.release)>([0-9.]+)<`)
var pyTool = regexp.MustCompile(`(?m)^\[tool\.(poetry|pdm|uv)(?:\.|\])`)

func (d *detector) manifestBody(file, body string) {
	n := path.Base(file)
	switch n {
	case "pom.xml":
		d.fact("build", "mvn package", file)
	case "build.gradle", "build.gradle.kts":
		d.fact("build", "gradle build", file)
	case "mix.exs":
		d.fact("build", "mix release", file)
	case "build.sbt":
		d.fact("build", "sbt package", file)
	case "Package.swift":
		d.fact("build", "swift build -c release", file)
	case "pnpm-workspace.yaml":
		d.manager = "pnpm"
		d.fact("package manager", "pnpm", file)
		return
	}
	if n == "deno.json" {
		var spec struct{ Tasks map[string]any }
		if json.Unmarshal([]byte(body), &spec) != nil {
			d.invalid(file)
			return
		}
		for _, name := range []string{"build", "start", "test", "dev"} {
			if _, ok := spec.Tasks[name]; ok {
				d.fact(name, "deno task "+name, file)
			}
		}
	}
	if n == "package.json" {
		d.node(file, body)
		return
	}
	if n == "composer.json" {
		var p struct {
			Require map[string]string
			Dev     map[string]string `json:"require-dev"`
		}
		if json.Unmarshal([]byte(body), &p) != nil {
			d.invalid(file)
			return
		}
		for _, group := range []map[string]string{p.Require, p.Dev} {
			for dep := range group {
				d.dependency(dep, file)
			}
		}
		d.runtime("PHP", p.Require["php"], file)
		return
	}
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "<!--") {
			continue
		}
		if n == "go.mod" {
			fields := strings.Fields(line)
			if fields[0] == "go" && len(fields) > 1 {
				d.runtime("Go", fields[1], file)
			}
			if fields[0] == "require" && len(fields) > 1 {
				fields = fields[1:]
			}
			if fields[0] != "module" && !strings.Contains(line, "// indirect") {
				d.dependency(fields[0], file)
			}
			continue
		}
		if strings.HasPrefix(n, "requirements") {
			line, _, _ = strings.Cut(line, "#")
		}
		for _, t := range depToken.FindAllString(line, 128) {
			d.dependency(t, file)
		}
	}
	d.versions(file, body)
	if m := dotnetTarget.FindStringSubmatch(body); m != nil {
		d.runtime(".NET", m[1], file)
	}
	if m := javaTarget.FindStringSubmatch(body); m != nil {
		d.runtime("Java", m[1], file)
	}
	if m := pyTool.FindStringSubmatch(body); m != nil {
		d.fact("package manager", map[string]string{"poetry": "Poetry", "pdm": "PDM", "uv": "uv"}[m[1]], file)
	}
	if strings.Contains(body, "[workspace]") {
		d.workspace = true
		d.fact("configuration", "Cargo workspace", file)
	}
}
func (d *detector) versions(file, body string) {
	for _, m := range runtimeDirective.FindAllStringSubmatch(body, 16) {
		name := strings.ToLower(runtimeName.FindString(m[0]))
		label := map[string]string{"go": "Go", "requires-python": "Python", "python": "Python", "ruby": "Ruby", "rust-version": "Rust", "java.version": "Java", "nodejs": "Node.js", "node": "Node.js", "java": "Java", "elixir": "Elixir", "php": "PHP"}[name]
		if label != "" {
			d.runtime(label, m[1], file)
		}
	}
}
func (d *detector) inspect(rel, body string, source bool) {
	n := path.Base(rel)
	switch {
	case envFile(n):
		d.environment(rel, body)
	case dockerfile(n):
		d.docker(rel, body)
	case composeFile(n) || rel == d.compose || d.includes[rel]:
		d.composeBody(rel, body)
	case n == "glx-deploy.yaml":
		d.deploy(rel, body)
	case n == "schema.prisma":
		for _, m := range prismaProvider.FindAllStringSubmatch(body, 8) {
			d.dependency(m[1], rel)
		}
		d.references(rel, body)
	case n == "Procfile":
		for _, line := range strings.Split(body, "\n") {
			key, _, ok := strings.Cut(line, ":")
			if ok {
				switch key {
				case "web":
					d.fact("start", "Procfile web", rel)
				case "worker":
					d.fact("worker", "Procfile worker", rel)
				case "release":
					d.fact("migration", "Review release command", rel)
				}
			}
		}
	case manifest(n) != "":
		d.manifestBody(rel, body)
	case n == "global.json":
		var cfg struct{ SDK struct{ Version string } }
		if json.Unmarshal([]byte(body), &cfg) == nil {
			d.runtime(".NET SDK", cfg.SDK.Version, rel)
		}
	case runtimeFiles[n] != "":
		d.runtime(runtimeFiles[n], strings.TrimPrefix(body, "python-"), rel)
		d.versions(rel, body)
	case n == ".dockerignore":
		if d.hasEnv && !envIgnore.MatchString(body) {
			d.issue("warning", "env-context", rel, "Verify .env exclusions in Docker build contexts.")
		}
	case n == ".gitignore":
		if d.hasEnv && !envIgnore.MatchString(body) {
			d.issue("warning", "env-git", rel, "Verify .env files are excluded from Git.")
		}

		return
	default:
		if source {
			if strings.HasSuffix(n, "_test.go") || strings.HasPrefix(n, "test_") || strings.Contains(n, ".test.") || strings.Contains(n, ".spec.") || strings.Contains("/"+rel, "/tests/") {
				return
			}
			if path.Ext(rel) == ".go" {
				d.goSource(rel, body)
				return
			}
			d.source(rel, body)
		}
		d.references(rel, body)
		d.network(rel, body)
	}
}
