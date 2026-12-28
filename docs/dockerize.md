# Dockerize a local application

Start in a trusted, standalone application directory. Previewing a recipe needs no Docker installation, server or GoLiveX workspace. The v0.7.0 generator uses the [analysis report](analyze.md) directly.

```sh
glx analyze --verbose
glx dockerize --dry-run
glx dockerize --dev --verify
```

For a backend that needs PostgreSQL, Redis and an uploads directory, review the same options you intend to use.

```sh
glx dockerize ./backend --port 3000 --health /health --postgres --redis --storage /app/uploads --dev --dry-run
glx dockerize ./backend --port 3000 --health /health --postgres --redis --storage /app/uploads --dev --verify --allow-build-network
```

**Only enable build networking for trusted applications.** Build steps execute project code and package installation hooks. They can contact external services when networking is enabled. Default verification disables networking for Dockerfile RUN instructions. Docker itself may still resolve images. Review the base images, build steps, environment names, startup command and health path before proceeding.

## Files and approvals

| File | Purpose |
| --- | --- |
| Dockerfile | Runtime-specific layers and non-root command |
| .dockerignore | Excludes common credentials, local environments, dependencies and generated data |
| compose.yaml | Services, runtime environment references and persistent mounts for GoLiveX |
| glx-deploy.yaml | Image build mapping, environment requirements and HTTP readiness for glx deploy |
| .env.example | Names with blank values, never a copy of the local environment |
| compose.dev.yaml | Optional standalone local build with loopback port and named development volumes |

The production Compose file works with the GoLiveX build mapping. For a local Compose launch use the separate development file and a dedicated development environment. The development stack uses the generated runtime command and does not add hot reload. Never supply production credentials for local testing.

```sh
docker compose --env-file .env.development -f compose.dev.yaml up --build
docker compose --env-file .env.development -f compose.dev.yaml down
```

The default summary groups created and replaced files. Use `--dry-run` to inspect the full proposed content. Existing contents stay hidden to protect secrets. A conflicting file blocks the whole batch. Review the proposal and use `--force` to allow replacement. The normal confirmation still applies. `--yes` accepts project changes, including replacements if combined with `--force`. It never authorizes system installation, registry access prompts or permission changes.

The CLI validates the proposed files against its [deployment schema](deployment.md#project-files). Verification runs before files are published. Repeating identical inputs leaves matching files alone. Outputs are staged in a private directory on the same filesystem. The CLI rejects symlinks, checks destinations again and attempts to restore previous files after a write failure. Use a filesystem that supports hard links. Back up manual changes before replacement. Removing an option does not delete extra files left by prior runs.

## Recipe choices

| Runtime | Starting point |
| --- | --- |
| node | npm, pnpm, Yarn or Bun scripts. Handles common Next.js and Nuxt commands and simple static Vite or Astro builds |
| python | Python virtual environment with pip. Recognizes common FastAPI, Flask, Django and script entrypoints |
| go | Single main package, module cache, CGO disabled and a separate Debian runtime. Embed assets when needed |
| static | Caddy for a public index.html, common top-level assets and selected public directories |
| java | Maven or Gradle with one runnable JAR |
| dotnet | A single .NET application project |
| ruby | Bundler with Rails or Rack |
| rust | Cargo release binaries. Use a single executable or provide the start command |
| php | Public document root and FrankenPHP, or an explicit PHP CLI command |
| deno | A declared Deno start task or an explicit command |

Use `--runtime`, `--version`, `--start`, `--port` and `--health` for overrides. For example, `--runtime python --version 3.12 --start "uvicorn api:app --host 0.0.0.0 --port 8000"`. Start commands use simple space-separated arguments. Shell syntax and embedded credentials do not belong there. The image must contain the selected executable.

A partial scan, conflicting lockfiles or ambiguous runtime can block generation. Select a self-contained project root. Shared workspace builds, custom package repositories, native extensions, private modules, additional workers and nonstandard outputs may need manual recipes. Check image version availability. The generator does not change application source, migrate a database, pick a domain or deploy a release.

## Smaller builds and transfers

For an existing project, run `glx dockerize --dry-run` with the original options. Compare the proposed Dockerfile and .dockerignore with your current versions. Keep any custom exclusions and deployment settings. Use `--force` only after reviewing every proposed replacement.

The generated .dockerignore excludes local dependency trees, credentials, caches and build outputs. GoLiveX also filters these paths before copying or hashing the project when the generated rules match exactly. Verification uses the proposed rules before writing files. A custom .dockerignore or Dockerfile.dockerignore leaves additional filtering to Docker. The standard [snapshot exclusions](local-ci.md) still apply. Keep runtime inputs outside ignored directories.

Node server builds install dependencies inside Docker. The runtime keeps them in a separate layer so a source edit can reuse unchanged modules. npm and pnpm prune development packages after the build. Declare all required runtime packages as production dependencies. Yarn and Bun preserve installed modules. Static frontend builds copy only the generated site. Nuxt builds using the direct Nitro server entrypoint copy its .output directory. Python keeps the virtual environment separate. Go vendor sources and Rails bin scripts remain available. Composer projects install vendor packages inside Docker.

The [transfer cache](releases.md#transfer) reuses verified chunks. A first installation, changed dependencies, a cleared cache or a changed layer can still require uploads. The deployment summary reports compressed image payload bytes excluding SSH overhead.

Interactive commands use a single updating progress line. Transfers show measured progress. Tasks without a known total show movement and elapsed time. Set `NO_COLOR=1` for monochrome output or `TERM=dumb` to disable animation. Redirected streams stay plain. Use `glx deploy PROJECT --dry-run` for detailed resource, storage and networking information.

## Services and environment

External service ownership is a deployment decision. Select `--postgres` to create PostgreSQL and supply DATABASE_URL using a generated POSTGRES_PASSWORD. Select `--redis` to create an internal Redis service and supply REDIS_URL. Redis has no published host port or generated password. Keep the network private. Review clients, database compatibility and startup retries before deployment.

`--storage /app/uploads` maps ./data/app on the server to the container directory. Prepare the host directory with suitable runtime UID permissions. Generated container directories cannot change the ownership of a host bind mount. PostgreSQL and Redis use their own directories under ./data.

Review required keys inferred from references. The CLI never imports the contents of .env into generated files. Some defaults, public build variables and dynamically accessed keys require manual review. Keep credentials, private package configuration and dumps outside the checkout. Ignore patterns cannot detect all private files. Follow [environment provisioning](deployment.md#environment-and-deployment) for deployment.

## Local prerequisites

```sh
glx doctor            # Read-only diagnostics
glx doctor --install  # Check the local deployment toolchain, no workspace needed
```

Plain generation can offer installation when Docker is missing. Declining leaves the generated files usable. Verification checks the local Linux engine, Docker CLI, Compose plugin, Buildx and Git for Git checkouts. Normal CI checks its selected pipeline tools. Normal deployment also checks OpenSSH. Dry-run and offline modes skip installer prompts.

GoLiveX displays missing components and a system plan. Enter y, yes or بله to approve a prompt. Empty input and EOF decline. The package manager receives its normal terminal streams, including administrator prompts and download progress. Installation can upgrade dependencies, run package hooks, start privileged background services, allocate storage and modify networking. System changes persist even if verification fails.

- Ubuntu and Debian family systems use APT and configured repositories. APT previews package bytes and disk changes from local indexes. A separate refresh prompt may appear if resolution fails. Removal of installed packages is disabled. Compatible Docker CE repositories must already be configured when using CE plugins.
- Fedora uses DNF. Arch and Manjaro use pacman. These managers display their own transaction details.
- macOS uses the [Docker Desktop Homebrew cask](https://formulae.brew.sh/cask/docker-desktop). Windows uses WinGet and the Windows OpenSSH capability. [Docker Desktop on Windows](https://docs.docker.com/desktop/setup/install/windows-install/) can require virtualization, WSL, administrator privileges and a restart.
- Exact totals are unavailable in advance for some installers. Check their live progress and prompts. An unsupported system, missing package manager, incompatible repository, unavailable privileges, PATH refresh, Desktop setup or required login can prevent automatic completion. Fix the reported condition and repeat the same command.

Starting a stopped daemon and granting Linux docker group membership have separate approvals. The [Docker post-installation guide](https://docs.docker.com/engine/install/linux-postinstall/) explains the root-level privileges of this group. A new login may be necessary. Never grant this permission to an untrusted account.

## Disposable verification

Verification builds a temporary image from a [filtered snapshot](local-ci.md). Missing base, service and HTTP probe images are listed. You can request a registry metadata lookup for compressed layer estimates before approving pulls. Estimates count shared layers once and exclude extraction space. BuildKit progress displays operation types, cache hits and context bytes, without replaying application logs.

The test stack uses random project names, synthetic credentials, internal networking, named disposable volumes and no host ports or bind mounts. An HTTP probe checks for a successful response before and after recreation. Selected databases and application storage get test markers that must survive recreation. A database marker tests the service, not every application query. Apps needing real external services or specific credential formats may fail these checks. No configured migration command is invoked. Review automatic application startup hooks yourself.

The verification timeout defaults to 10 minutes. Override with `--timeout 15m`. Cleanup has its own deadline after failure or Ctrl+C. A daemon outage or hard process kill can leave resources. Inspect the glxcheck project identified by a cleanup error before manual cleanup. Shared images and build cache remain. No global pruning runs.

To repeat the opt-in integration test with cached python:3.12-slim-bookworm, postgres:18.6-bookworm and redis:8.2.13-bookworm images, run `GLX_TEST_DOCKERIZE=1 go test -count=1 -run TestDockerizeIntegration ./cmd/glx`.

Use `GLX_TEST_NODE=1 go test -count=1 -run TestNodeDependencyLayer ./cmd/glx` with node:24.24.0-bookworm-slim cached to verify layer reuse after a source edit.
