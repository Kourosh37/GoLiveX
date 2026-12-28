package dockerize

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Kourosh37/GoLiveX/internal/acquire"
)

var module = regexp.MustCompile(`^[A-Za-z_][A-Za-z_0-9]*(\.[A-Za-z_][A-Za-z_0-9]*)*\.(csproj|fsproj|vbproj|py)$`)
var goTarget = regexp.MustCompile(`^\.(?:/[A-Za-z0-9_.-]+)*$`)

func (p *Plan) recipe(f facts, files map[string]bool) error {
	var b strings.Builder
	line := func(s string) { b.WriteString(s + "\n") }
	from := func(image, stage string) {
		if !slices.Contains(p.Base, image) {
			p.Base = append(p.Base, image)
		}
		line("FROM " + image + " AS " + stage)
		line("WORKDIR /app")
	}
	version := func(name, fallback string) string {
		if p.Version != "" {
			return p.Version
		}
		for _, r := range f["runtime"] {
			if v, ok := strings.CutPrefix(r, name+" "); ok {
				v = strings.TrimPrefix(v, "v")
				if tag.MatchString(v) {
					parts := strings.Split(v, ".")
					if name != "Node.js" && len(parts) > 1 {
						return strings.Join(parts[:2], ".")
					}
					return v
				}
			}
		}
		return fallback
	}
	start := p.Start
	choose := func(s string) {
		if start == "" {
			start = s
		}
	}
	uid := "10001:10001"
	port := strconv.Itoa(p.Port)
	switch p.Runtime {
	case "go":
		target := strings.TrimPrefix(f.one("build"), "go build ")
		if !goTarget.MatchString(target) || strings.Contains(target, "..") {
			return errors.New("select a Go application with exactly one main package")
		}
		from("golang:"+version("Go", "1.26")+"-bookworm", "build")
		deps := "go.mod"
		if files["go.sum"] {
			deps += " go.sum"
		}
		line("COPY " + deps + " ./")
		line("ARG GLX_PUBLIC_PACKAGES=0")
		line("RUN go mod download || (test \"$GLX_PUBLIC_PACKAGES\" = 1 && GOPROXY='" + strings.Join(acquire.Bases("go"), "|") + "' go mod download && go mod verify)")
		line("COPY . .")
		line("RUN --mount=type=cache,target=/root/.cache/go-build CGO_ENABLED=0 go build -trimpath -o /server " + target)
		from("debian:bookworm-slim", "runtime")
		line("COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt")
		line("COPY --from=build /server /app/server")
		choose("/app/server")
		p.Notes = append(p.Notes, "Go uses CGO_ENABLED=0. Embed runtime assets or copy them explicitly.")
	case "node":
		if !files["package.json"] {
			return errors.New("Node.js requires package.json")
		}
		if files["pnpm-workspace.yaml"] || f.has("configuration", "JavaScript workspace") {
			return errors.New("select a standalone application or prepare a workspace-specific build context")
		}
		tool := f.first("package manager", "pnpm", "yarn", "bun", "npm")
		base := "node:" + version("Node.js", "24") + "-bookworm-slim"
		if tool == "bun" {
			base = "oven/bun:" + version("Bun", "1")
		}
		from(base, "build")
		deps := "package.json"
		install := "npm install"
		switch tool {
		case "pnpm":
			line("RUN corepack enable")
			install = "pnpm install"
			if files["pnpm-lock.yaml"] {
				deps += " pnpm-lock.yaml"
				install += " --frozen-lockfile"
			}
		case "yarn":
			line("RUN corepack enable")
			install = "yarn install"
			if files["yarn.lock"] {
				deps += " yarn.lock"
				install += " --frozen-lockfile"
			}
		case "bun":
			install = "bun install"
			for _, n := range []string{"bun.lock", "bun.lockb"} {
				if files[n] {
					deps += " " + n
					install += " --frozen-lockfile"
					break
				}
			}
		default:
			tool = "npm"
			for _, n := range []string{"package-lock.json", "npm-shrinkwrap.json"} {
				if files[n] {
					deps += " " + n
					install = "npm ci"
					break
				}
			}
		}
		line("COPY " + deps + " ./")
		if install == "npm ci" {
			line("ARG GLX_PUBLIC_PACKAGES=0")
			line("RUN npm ci || (test \"$GLX_PUBLIC_PACKAGES\" = 1 && for repo in " + strings.Join(acquire.Bases("npm"), " ") + "; do npm ci --fetch-retries=1 --no-audit --registry=$repo && exit 0; done; exit 1)")
		} else {
			line("RUN " + install)
		}
		line("COPY . .")
		build := f.first("script", "build:production", "build:prod", "build", "generate")
		if build != "" {
			line("RUN " + tool + " run " + build)
		}
		script := f.first("script", "start:prod", "start:production", "start", "serve")
		if script != "" {
			choose(tool + " run " + script)
		}
		if build != "" && start == "" && (f.has("framework", "Vite") || f.has("framework", "Astro") || f.has("dependency", "react-scripts")) {
			dist := "dist"
			if f.has("dependency", "react-scripts") {
				dist = "build"
			}
			from("caddy:2-alpine", "runtime")
			line("COPY --from=build /app/" + dist + "/ /app/site/")
			choose("caddy file-server --root /app/site --listen :" + port)
			break
		}
		if start == "" && f.has("framework", "Next.js") && build != "" {
			choose("node node_modules/next/dist/bin/next start")
		}
		if start == "" && f.has("framework", "Nuxt") && build != "" {
			choose("node .output/server/index.mjs")
		}
		for _, n := range []string{"server.js", "index.js", "app.js", "server.mjs", "index.mjs"} {
			if files[n] {
				choose("node " + n)
			}
		}
		// The Nitro Node entrypoint is deployed with its own traced dependencies.
		if f.has("framework", "Nuxt") && build != "" && start == "node .output/server/index.mjs" {
			from(base, "runtime")
			line("ENV NODE_ENV=production HOSTNAME=0.0.0.0")
			line("COPY --from=build --chown=1000:1000 /app/.output/ /app/.output/")
			uid = "1000:1000"
			break
		}
		// Keep dependency bytes independent of source edits, including native
		// modules generated by install and build hooks.
		switch tool {
		case "npm":
			line("RUN npm prune --omit=dev --ignore-scripts --no-audit --no-fund")
		case "pnpm":
			line("RUN CI=true pnpm prune --prod --ignore-scripts")
		}
		line("RUN rm -rf .next/cache .nuxt/cache node_modules/.cache && mkdir -p node_modules && mv node_modules /glx-node-modules")
		from(base, "runtime")
		if tool == "pnpm" || tool == "yarn" {
			line("RUN corepack enable")
			line("COPY --from=build --chown=1000:1000 /root/.cache/node/ /home/node/.cache/node/")
		}
		line("ENV NODE_ENV=production HOSTNAME=0.0.0.0")
		line("COPY --link --from=build --chown=1000:1000 /glx-node-modules/ /app/node_modules/")
		line("COPY --from=build --chown=1000:1000 /app/ /app/")
		uid = "1000:1000"
	case "python":
		base := "python:" + version("Python", "3.12") + "-slim-bookworm"
		from(base, "build")
		line("ENV PIP_NO_COMPILE=1 PYTHONDONTWRITEBYTECODE=1")
		line("RUN python -m venv /opt/venv")
		line("ENV PATH=/opt/venv/bin:$PATH")
		if files["requirements.txt"] {
			line("COPY requirements.txt ./")
			line("ARG GLX_PUBLIC_PACKAGES=0")
			line("RUN --mount=type=cache,target=/root/.cache/pip pip install -r requirements.txt || (test \"$GLX_PUBLIC_PACKAGES\" = 1 && for repo in " + strings.Join(acquire.Bases("pypi"), " ") + "; do pip install --retries 1 --require-hashes --index-url $repo -r requirements.txt && exit 0; done; exit 1)")
		}
		line("COPY . .")
		if !files["requirements.txt"] && (files["pyproject.toml"] || files["setup.py"]) {
			line("RUN --mount=type=cache,target=/root/.cache/pip pip install .")
		}
		if start == "" {
			switch {
			case f.has("framework", "FastAPI"):
				entry := strings.TrimPrefix(f.one("start"), "uvicorn ")
				if entry == "" {
					return errors.New("specify --start with the ASGI module and object")
				}
				line("RUN pip install --no-cache-dir uvicorn")
				choose("uvicorn " + entry + " --host 0.0.0.0 --port " + port)
			case f.has("framework", "Flask") || f.has("framework", "Django"):
				var modules []string
				for _, file := range slices.Sorted(maps.Keys(files)) {
					if path.Base(file) == "wsgi.py" && module.MatchString(strings.ReplaceAll(file, "/", ".")) {
						modules = append(modules, strings.TrimSuffix(strings.ReplaceAll(file, "/", "."), ".py")+":application")
					}
				}
				if f.has("framework", "Flask") && files["app.py"] {
					modules = append(modules, "app:app")
				}
				if len(modules) != 1 {
					return errors.New("specify the Python production server and module with --start")
				}
				line("RUN pip install --no-cache-dir gunicorn")
				choose("gunicorn --bind 0.0.0.0:" + port + " " + modules[0])
			default:
				for _, n := range []string{"main.py", "app.py", "server.py"} {
					if files[n] {
						choose("python " + n)
					}
				}
			}
		}
		from(base, "runtime")
		line("ENV PATH=/opt/venv/bin:$PATH PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1")
		line("COPY --link --from=build /opt/venv /opt/venv")
		line("COPY --chown=10001:10001 . /app")
	case "static":
		if !files["index.html"] {
			return errors.New("select a directory containing a public index.html")
		}
		from("caddy:2-alpine", "runtime")
		line("COPY --chown=10001:10001 index.html /app/site/")
		for _, dir := range []string{"assets", "css", "js", "images", "fonts"} {
			if files[dir+"/"] {
				line("COPY --chown=10001:10001 " + dir + "/ /app/site/" + dir + "/")
			}
		}
		for _, n := range slices.Sorted(maps.Keys(files)) {
			if staticFile.MatchString(n) && n != "index.html" {
				line("COPY --chown=10001:10001 " + n + " /app/site/")
			}
		}
		choose("caddy file-server --root /app/site --listen :" + port)
	case "rust":
		from("rust:"+version("Rust", "1")+"-bookworm", "build")
		line("COPY . .")
		line("RUN --mount=type=cache,target=/usr/local/cargo/registry cargo build --release && mkdir -p /glx-bin && find target/release -maxdepth 1 -type f -executable -exec cp -t /glx-bin/ -- {} +")
		if p.Start == "" {
			line("RUN set -- /glx-bin/* && test \"$#\" = 1 && mv \"$1\" /app/server && mv /app/server /glx-bin/server")
			choose("/app/server")
		}
		from("debian:bookworm-slim", "runtime")
		line("COPY --from=build /glx-bin/ /app/")
	case "java":
		v := version("Java", "21")
		if files["pom.xml"] {
			from("maven:3-eclipse-temurin-"+v, "build")
			line("COPY pom.xml ./")
			line("RUN mvn -B dependency:go-offline")
			line("COPY . .")
			line("RUN mvn -B package -DskipTests && cp target/*.jar /server.jar")
		} else {
			from("gradle:8-jdk"+v, "build")
			line("COPY . .")
			line("RUN gradle --no-daemon assemble && cp build/libs/*.jar /server.jar")
		}
		from("eclipse-temurin:"+v+"-jre", "runtime")
		line("COPY --from=build /server.jar /app/server.jar")
		choose("java -jar /app/server.jar")
	case "dotnet":
		v := version(".NET", "8.0")
		var projects []string
		for file := range files {
			if module.MatchString(file) && !strings.HasSuffix(file, ".py") {
				projects = append(projects, file)
			}
		}
		if len(projects) != 1 {
			return errors.New("select a single .NET application project")
		}
		file := projects[0]
		from("mcr.microsoft.com/dotnet/sdk:"+v, "build")
		line("COPY " + file + " ./")
		line("RUN dotnet restore")
		line("COPY . .")
		line("RUN dotnet publish --no-restore -c Release -o /out")
		from("mcr.microsoft.com/dotnet/aspnet:"+v, "runtime")
		line("ENV ASPNETCORE_HTTP_PORTS=" + port)
		line("COPY --from=build /out/ /app/")
		choose("dotnet " + strings.TrimSuffix(file, path.Ext(file)) + ".dll")
	case "ruby":
		from("ruby:"+version("Ruby", "3.3")+"-bookworm", "runtime")
		line("COPY Gemfile* ./")
		line("ENV BUNDLE_WITHOUT=development:test")
		line("RUN bundle install && rm -rf /usr/local/bundle/cache")
		line("COPY --chown=10001:10001 . .")
		if f.has("framework", "Rails") {
			line("ENV RAILS_ENV=production")
			choose("bundle exec rails server -b 0.0.0.0 -p " + port)
		} else if files["config.ru"] {
			choose("bundle exec rackup -o 0.0.0.0 -p " + port)
		}
	case "php":
		if start == "" {
			from("dunglas/frankenphp:1-php"+version("PHP", "8.3")+"-bookworm", "runtime")
			root := "/app/public"
			if !files["public/"] {
				return errors.New("PHP needs a public/ document root or an explicit production --start command")
			}
			choose("frankenphp php-server --root " + root + " --listen :" + port)
			line("ENV XDG_CONFIG_HOME=/tmp/config XDG_DATA_HOME=/tmp/data")
		} else {
			from("php:"+version("PHP", "8.3")+"-cli-bookworm", "runtime")
		}
		if files["composer.json"] {
			line("COPY --from=composer:2 /usr/bin/composer /usr/bin/composer")
			p.Base = append(p.Base, "composer:2")
		}
		line("COPY . .")
		if files["composer.json"] {
			line("RUN --mount=type=cache,target=/tmp/composer-cache COMPOSER_CACHE_DIR=/tmp/composer-cache composer install --no-dev --no-interaction --optimize-autoloader")
		}
	case "deno":
		from("denoland/deno:"+version("Deno", "2"), "runtime")
		line("COPY --chown=10001:10001 . .")
		line("ENV DENO_DIR=/tmp/deno")
		if f.has("start", "deno task start") {
			choose("deno task start")
		}
	default:
		return fmt.Errorf("no reviewed recipe for %q: choose node, python, go, static, java, dotnet, ruby, rust, php or deno", p.Runtime)
	}
	if start == "" || !command.MatchString(start) {
		return errors.New("no unambiguous production command: provide --start with literal arguments")
	}
	p.Start = start
	if p.Storage != "" {
		line("RUN mkdir -p " + p.Storage + " && chown " + uid + " " + p.Storage)
	}
	line("USER " + uid)
	line("EXPOSE " + port)
	b.WriteString(cmd(start))
	p.Files["Dockerfile"] = b.String()
	return nil
}

var staticFile = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9_.-]*\.(?:html|css|js|mjs|png|jpg|webp|svg|ico|woff2?)$`)
