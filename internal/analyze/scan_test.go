package analyze

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func fixture(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(p, []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
	}
	return dir
}
func scan(t *testing.T, dir string, recursive bool) Report {
	t.Helper()
	r, e := Scan(t.Context(), dir, recursive)
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func facts(t *testing.T, p Project, want ...string) {
	t.Helper()
	found := map[string]bool{}
	for _, f := range p.Facts {
		if f.Confidence == "" || len(f.Evidence) == 0 {
			t.Fatal(f)
		}
		found[f.Kind+"="+f.Name] = true
	}
	for _, v := range want {
		if !found[v] {
			t.Errorf("missing %s in %s: %v", v, p.Root, found)
		}
	}
}
func issue(p Project, code string) bool {
	for _, i := range p.Issues {
		if i.Code == code {
			return true
		}
	}
	return false
}
func TestLocalApplication(t *testing.T) {
	files := map[string]string{
		"package.json":   `{"packageManager":"pnpm@10","engines":{"node":">=22"},"scripts":{"build":"touch SHOULD_NOT_RUN","start:prod":"echo CANARY && node server","worker":"start","db:migrate":"secret"},"dependencies":{"@nestjs/core":"1","bullmq":"*","pg":"*","ioredis":"*","@aws-sdk/client-s3":"*","node-cron":"*"}}`,
		"pnpm-lock.yaml": "", "src/api.ts": `const port = process.env.PORT || 3010;
app.listen(port, "127.0.0.1")
app.get('/healthz', handler)
const files = "./uploads"
const url = process.env['DATABASE_URL']
const key = import.meta.env.VITE_API
// process.env.COMMENTED
`,
		".env.example": "TOKEN=CANARY\n", ".env": "DATABASE_URL=postgres://CANARY@localhost/db\nDEBUG=true\n",
		"node_modules/bad/package.json": "CANARY", "dist/out.js": "process.env.IGNORED",
	}
	dir := fixture(t, files)
	t.Setenv("PATH", "")
	r := scan(t, dir, false)
	if len(r.Projects) != 1 || r.Incomplete {
		t.Fatal(r)
	}
	p := r.Projects[0]
	facts(t, p, "framework=NestJS", "runtime=Node.js >=22", "build=pnpm run build", "start=pnpm run start:prod", "reference=VITE_API", "reference=DATABASE_URL", "external service=PostgreSQL", "external service=S3", "external service=Redis", "worker=BullMQ", "schedule=Cron", "migration=pnpm run db:migrate", "health endpoint=/healthz", "port=3010", "storage=./uploads")
	for _, code := range []string{"env-unresolved", "loopback-bind", "development-mode", "loopback-env", "deploy-missing", "compose-missing", "persistence", "dockerfile-missing"} {
		if !issue(p, code) {
			t.Error(code)
		}
	}
	b, _ := json.Marshal(r)
	for _, s := range []string{"CANARY", "SHOULD_NOT_RUN", "postgres://", "COMMENTED", "IGNORED", "Check DATABASE_URL"} {
		if strings.Contains(string(b), s) {
			t.Error(s)
		}
	}
	if !reflect.DeepEqual(r, scan(t, dir, false)) {
		t.Fatal("unstable results")
	}
	for name, want := range files {
		got, e := os.ReadFile(filepath.Join(dir, name))
		if e != nil || string(got) != want {
			t.Fatal(name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "SHOULD_NOT_RUN")); !os.IsNotExist(err) {
		t.Fatal("unexpected write")
	}
}
func TestMonorepo(t *testing.T) {
	dir := fixture(t, map[string]string{
		"pnpm-workspace.yaml": "packages: ['apps/*']", "pnpm-lock.yaml": "", "package.json": "{}",
		"apps/site/package.json": `{"scripts":{"build":"next build"},"dependencies":{"next":"latest"}}`,
		"apps/site/index.ts":     "process.env.WEB_ONLY", "apps/site/public/index.html": "hello",
		"apps/api/pyproject.toml": `[project]
requires-python = ">=3.12"
dependencies = ["fastapi","celery","redis"]`,
		"apps/api/main.py": `from fastapi import FastAPI
app = FastAPI()
token = os.environ["API_KEY"]
@app.get("/health")
`,
		"apps/other/go.mod": "module example\ngo 1.26\nrequire github.com/go-chi/chi/v5 v5.0.0",
		"apps/other/cmd/main.go": `package main
func main(){_ = os.Getenv("GO_ONLY");http.ListenAndServe(":9090", nil)}`,
	})
	r := scan(t, dir, false)
	if len(r.Projects) != 4 {
		t.Fatal(len(r.Projects))
	}
	api, goapp, site := r.Projects[1], r.Projects[2], r.Projects[3]
	facts(t, api, "framework=FastAPI", "runtime=Python >=3.12", "worker=Celery", "reference=API_KEY", "start=uvicorn main:app", "health endpoint=/health")
	if !issue(api, "env-required") {
		t.Error("missing required key")
	}
	facts(t, goapp, "runtime=Go 1.26", "framework=Chi", "port=9090", "reference=GO_ONLY", "build=go build ./cmd")
	facts(t, site, "framework=Next.js", "package manager=pnpm", "build=pnpm run build", "reference=WEB_ONLY")
	b, _ := json.Marshal(site)
	if strings.Contains(string(b), "API_KEY") || issue(site, "lock-missing") {
		t.Fatal("wrong workspace attribution")
	}
	if len(scan(t, dir, true).Projects) != 5 {
		t.Fatal("nested static project")
	}
}
func TestContainerInputs(t *testing.T) {
	dir := fixture(t, map[string]string{
		"glx-deploy.yaml": `version: 1
deploy:
  compose: app.yaml
  builds: {api: {context: ., dockerfile: Dockerfile}}
  generate: [GENERATED]
  required: [NEEDED]
  checks: [{service: api, port: 8080, path: /health}]`,
		"Dockerfile":       "FROM alpine\nCOPY .env /app\nUSER root\nEXPOSE 8080\nCMD [\"server\"]",
		"app.yaml":         "services:\n  api: {env_file: [.env]}\n  db: {image: postgres:17, volumes: ['./data/db:/var/lib/postgresql/data']}\n",
		"compose.dev.yaml": "include: [extras/queue.yaml, ../elsewhere.yml]", "extras/queue.yaml": "services: {broker: {image: rabbitmq:4}}",
		"prisma/schema.prisma": `provider = "postgresql"
url = env("GENERATED")`,
	})
	p := scan(t, dir, false).Projects[0]
	facts(t, p, "container service=RabbitMQ", "service=api", "container service=PostgreSQL", "volume=db", "health check=GoLiveX HTTP", "port=8080", "reference=GENERATED", "external service=PostgreSQL")
	for _, code := range []string{"env-required", "container-root", "env-in-image", "compose-include"} {
		if !issue(p, code) {
			t.Error(code)
		}
	}
	for _, code := range []string{"invalid-config", "compose-missing", "deploy-missing", "env-unresolved", "image-mapping"} {
		if issue(p, code) {
			t.Error(code)
		}
	}
}
func TestUntrustedFiles(t *testing.T) {
	dir := fixture(t, map[string]string{"package.json": "{CANARY", "pnpm-lock.yaml": "", "yarn.lock": "", "big.ts": strings.Repeat("x", maxFile+1), "compose.yaml": "services: [CANARY", ".env": "BAD CANARY=secret", "app.js": "\x00process.env.CANARY"})
	outside := fixture(t, map[string]string{"secret.ts": "process.env.CANARY"})
	_ = os.Symlink(outside, filepath.Join(dir, "other"))
	_ = os.Symlink(filepath.Join(outside, "secret.ts"), filepath.Join(dir, "link.ts"))
	r := scan(t, dir, false)
	p := r.Projects[0]
	b, _ := json.Marshal(r)
	if !r.Incomplete || strings.Contains(string(b), "CANARY") || !issue(p, "lock-conflict") || !issue(p, "invalid-config") || !issue(p, "env-syntax") {
		t.Fatal(string(b))
	}
	if !issue(scan(t, fixture(t, map[string]string{"app.xyz": "example"}), false).Projects[0], "stack") {
		t.Fatal("unsupported")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, e := Scan(ctx, dir, false); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}
func TestEcosystems(t *testing.T) {
	for _, v := range []struct{ file, text, framework string }{
		{"composer.json", `{"require":{"laravel/framework":"^11"}}`, "Laravel"},
		{"Gemfile", `gem 'rails', '8'`, "Rails"},
		{"pom.xml", `<artifactId>spring-boot-starter-web</artifactId>`, "Spring Boot"},
		{"build.gradle.kts", `implementation("io.ktor:ktor-server-core:2")`, "Ktor"},
		{"site.csproj", `<Project Sdk="Microsoft.NET.Sdk.Web"/>`, "ASP.NET Core"},
		{"Cargo.toml", "[dependencies]\naxum = \"0.8\"", "Axum"},
		{"mix.exs", "{:phoenix, \"~> 1.7\"}", "Phoenix"},
		{"requirements.txt", "django==5\n", "Django"},
		{"pubspec.yaml", "dependencies:\n  flutter:\n    sdk: flutter", "Flutter"},
		{"deno.json", `{"imports":{"hono":"npm:hono"}}`, "Hono"},
		{"package.json", `{"dependencies":{"@sveltejs/kit":"*"}}`, "SvelteKit"},
	} {
		t.Run(v.framework, func(t *testing.T) {
			p := scan(t, fixture(t, map[string]string{v.file: v.text}), false).Projects[0]
			facts(t, p, "framework="+v.framework)
		})
	}
}
func TestEnvironmentPatterns(t *testing.T) {
	p := scan(t, fixture(t, map[string]string{
		"main.ts": `const {FOO, BAR: alias} = process.env
const key = process.env.NEXT_PUBLIC_SECRET
const missing = this.configService.getOrThrow<string>('API_KEY')`,
		"index.php":       `$value = $_ENV['PHP_KEY'];`,
		"app.rb":          `x = ENV.fetch('RUBY_KEY')`,
		"app.rs":          `let x = std::env::var("RUST_KEY");`,
		"Program.cs":      `var x = Environment.GetEnvironmentVariable("DOTNET_KEY");`,
		"Main.java":       `String x = System.getenv("JAVA_KEY");`,
		".env.production": "FOO=a\nFOO=b\n", ".env.local": "FOO=c\n",
	}), false).Projects[0]
	facts(t, p, "reference=FOO", "reference=BAR", "reference=API_KEY", "reference=PHP_KEY", "reference=RUBY_KEY", "reference=RUST_KEY", "reference=DOTNET_KEY", "reference=JAVA_KEY", "public build key=NEXT_PUBLIC_SECRET", "multiple definitions=FOO")
	for _, code := range []string{"env-duplicate", "public-secret", "env-required"} {
		if !issue(p, code) {
			t.Error(code)
		}
	}
}
func TestDeploymentConflicts(t *testing.T) {
	p := scan(t, fixture(t, map[string]string{
		"package.json": `{"packageManager":"yarn@1"}`, "package-lock.json": "{}",
		"glx-deploy.yaml": "version: 1\ndeploy:\n  compose: compose.yaml\n  builds: {api: {}}\n  migrations: {service: missing, command: migrate}",
		"compose.yaml":    "services: {api: {image: latest, build: ., privileged: true, volumes: ['.:/app']}}",
	}), false).Projects[0]
	for _, code := range []string{"manager-conflict", "build-file", "missing-service", "image-mapping", "compose-build", "container-isolation", "source-mount"} {
		if !issue(p, code) {
			t.Error(code)
		}
	}
}
func TestProductionSignals(t *testing.T) {
	p := scan(t, fixture(t, map[string]string{
		".nvmrc": "20", "Dockerfile": "FROM node:22-alpine\nARG NEXT_PUBLIC_URL\nARG API_KEY\nHEALTHCHECK CMD true",
		"src/api.ts": "@Get('health')\n@Cron('fixture')\n@Processor('queue')",
		".env.local": "NEXT_PUBLIC_PASSWORD=CANARY",
	}), false).Projects[0]
	facts(t, p, "container runtime=Node.js 22", "build argument=NEXT_PUBLIC_URL", "public build key=NEXT_PUBLIC_PASSWORD", "health endpoint=/health", "schedule=scheduled task", "worker=worker declaration")
	for _, code := range []string{"runtime-conflict", "sensitive-build-input", "public-secret"} {
		if !issue(p, code) {
			t.Error(code)
		}
	}
}
func TestDefaultsAndExplicitRequirements(t *testing.T) {
	dir := fixture(t, map[string]string{
		"app.ts": "const port = process.env.PORT ?? 4000",
		"main.py": `value = os.getenv("OPTIONAL", "CANARY")
print(os.environ["MUST"], "absent")`,
		"compose.yaml": "services: {app: {image: 'service:1', environment: {MODE: '${MODE:-dev}'}}}",
	})
	p := scan(t, dir, false).Projects[0]
	facts(t, p, "possible default=PORT", "possible default=OPTIONAL", "possible default=MODE")
	if !issue(p, "env-required") || issue(p, "env-unresolved") {
		t.Fatal(p.Issues)
	}
}
