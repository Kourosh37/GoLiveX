<p align="center">
  <img src="assets/banner.svg" width="100%" alt="GoLiveX — From code to production. One command.">
</p>

<p align="center">
  <strong>A Go CLI for deploying Docker Compose projects over SSH.</strong>
</p>

<p align="center">
  <a href="#project-status"><img alt="Status: v1.8.0" src="assets/badge-status.svg"></a>
  <a href="#commands"><img alt="CLI: glx" src="assets/badge-cli.svg"></a>
  <a href="LICENSE"><img alt="License: AGPL-3.0-only" src="assets/badge-license.svg"></a>
</p>

<p align="center">
  <a href="#install">Install</a> ·
  <a href="#commands">Commands</a> ·
  <a href="#server-layout">Server layout</a> ·
  <a href="#roadmap">Roadmap</a>
</p>

## Project status

[GoLiveX Hub](docs/hub.md) installs Forgejo with an [optional Actions runner](docs/hub.md#optional-forgejo-actions-runner), Jitsi Meet, Rocket.Chat and File Browser alongside existing projects. Run `glx app list` to browse the embedded catalog or `glx mirrors` to check [package repositories and registries](docs/mirrors.md).

**GoLiveX v1.8.0** takes a local project from [analysis](docs/analyze.md) and [Docker generation](docs/dockerize.md) through [production readiness](docs/environment.md) and [deployment](docs/deployment.md). See [PostgreSQL datasets and resets](docs/databases.md#managed-postgresql-datasets-and-resets) and the [v1.2 upgrade guide](docs/v1.2.md) for compatibility and verification scope.

- Start with [SSH enrollment](docs/ssh-init.md), [workspaces](docs/workspaces.md), [server profiles](docs/fleet.md) and [offline HTTPS](docs/offline-https.md).
- Operate services from the [terminal dashboard](docs/dashboard.md). Inspect [logs and services](docs/services.md), [alerts](docs/monitoring.md) and [security policies](docs/security.md).
- Review [local CI](docs/local-ci.md), [deployment recovery](docs/releases.md), [database operations](docs/databases.md), [project backup and migration](docs/project-backups.md), [offline server recovery](docs/server-recovery.md) and [load tests](docs/reliability.md).

## Install

Choose a release source and your terminal. The installers detect AMD64 or ARM64, verify the binary against the release's SHA-256 manifest and add its directory to your user PATH.

**Linux and macOS**

```sh
curl -fsSL https://github.com/Kourosh37/GoLiveX/releases/latest/download/install.sh | sh
```

Open a new terminal or run `export PATH="$HOME/.local/bin:$PATH"` in Bash or Zsh. The executable lives at `~/.local/bin/glx`.

**Windows · PowerShell**

```powershell
iex ([Net.WebClient]::new().DownloadString("https://github.com/Kourosh37/GoLiveX/releases/latest/download/install.ps1"))
```

The executable lives at `%LOCALAPPDATA%\GoLiveX\bin\glx.exe`.

### Install from Forgejo in Iran

If international connectivity is disrupted in Iran and GitHub is unreachable, use [GoLiveX on Forgejo](https://git.dev37.ir/kourosh/GoLiveX/releases). You still need access to `git.dev37.ir`. The Forgejo installers download both the binary and its checksum from the same Forgejo release. No GitHub connection is required.

**Linux and macOS**

```sh
curl -fsSL https://git.dev37.ir/kourosh/GoLiveX/raw/branch/main/scripts/install.sh | GLX_SOURCE=forgejo sh
```

**Windows PowerShell**

```powershell
$env:GLX_SOURCE = "forgejo"
iex ([Net.WebClient]::new().DownloadString("https://git.dev37.ir/kourosh/GoLiveX/raw/branch/main/scripts/install.ps1"))
```

### Update GoLiveX

```sh
glx update                   # Same as --source auto
glx update --source auto     # Try Forgejo first, then GitHub if unavailable
glx update --source forgejo  # Only contact Forgejo
glx update --source github   # Only contact GitHub
```

Auto accepts the first available stable release feed, even when it reports no upgrade. It never downgrades or retries a failed checksum against another source. If you have a version older than v1.8.0, run the Forgejo installer once to get source selection.

## Commands

```sh
glx help                 # Explore the CLI
glx scan --recursive     # Discover workspace applications
glx analyze              # Inspect a project offline without running it
glx analyze --verbose    # Show evidence and deployment recommendations
glx dockerize --dry-run  # Preview Docker and deployment files
glx dockerize --verify   # Verify a trusted app before writing files
glx doctor --install     # Inspect prerequisites and offer installation
glx ci init              # Generate glx-ci.yaml in a project
glx ci                   # Run all configured checks in Docker
glx init                 # Select an existing key or enroll via password
glx dashboard --read-only # Browse hosts, services, metrics, logs and alerts
glx dashboard             # Include operational commands
glx env import api --from .env.production --dry-run
glx fix api --env-file .env.production
glx check api --env-file .env.golivex
glx deploy api --env-file .env.golivex --dry-run
glx project list         # Show dependency order
glx server scan          # Inspect workloads and host listeners
glx server capacity --plan
glx deploy --dry-run     # Inspect selected releases over SSH
glx deploy api           # Build and activate one project
glx db list              # Inspect managed database services
glx db backup api --download --compress
glx db backups api
glx backup api --dry-run  # Review storage and planned downtime
glx backup list api
glx server backup --file host.glx --dry-run
glx server verify --file host.glx
glx server restore --file host.glx --host 192.0.2.20 --profile recovered --dry-run
glx server set-ip 192.0.2.22 --dry-run
glx project uninstall api --dry-run
glx migrate api --to destination.yaml --dry-run
glx service status api
glx logs api --tail 100
glx monitor api
glx config validate      # Check the schema without contacting a server
glx config show          # Print normalized YAML
glx config edit          # Validate an edited copy before replacing the original
glx doctor               # Check local prerequisites and service directories
glx doctor --remote      # Inspect the configured Linux server over SSH
glx version              # Show the local version, OS and architecture
glx update               # Check Forgejo first, then GitHub if unavailable
glx uninstall            # Confirm removal of the user installation
```

**Offline by default.** No telemetry, background requests or update reminders. Only an explicit update checks release sources. CI, verification and deployment may download images and dependencies. System installation has its own approval prompt. Use `glx ci --offline` to require local resources. Checksums rely on the same trusted release as the binaries.

Installers and updates show download progress in interactive terminals. For unattended removal use `glx uninstall --yes`. Project files stay intact. Linux and macOS keep the shared `~/.local/bin` PATH entry. Windows schedules removal of the executable and its dedicated user PATH entry on exit. Reopen your terminal afterward.

### Analyze a project

Run `glx analyze ./my-app` before configuring a server. Inspect runtimes, frameworks, services, ports and missing environment keys. Nested manifests are discovered automatically. Use `--recursive` for additional entrypoints or `--json` for automation. See [coverage, limits and examples](docs/analyze.md). Analysis is read-only. Next, review `glx dockerize --dry-run` and follow the [Dockerization guide](docs/dockerize.md) to generate and verify the project files.

### Local CI

Run `glx ci init` from a trusted checkout, review the generated pipeline, then try `glx ci --dry-run` and `glx ci`. No server configuration is required. This repository includes a [working pipeline](glx-ci.yaml). See the [CI guide](docs/local-ci.md) for multi-project runs, offline mode, caching, retries and logs.

### Project configuration

Already running on the server? See [deployment adoption](docs/adoption.md) and preview the conversion with `glx adopt prepare`. Choose fresh remote paths in `glx init` and run `glx adopt scan` before setup.

Run `glx init` from your workspace. Select [first-time password login](docs/ssh-init.md) to create and verify a dedicated key, or keep an existing key or agent. Choose Caddy for automatic HTTPS or select None to omit the domain. Add each service separately. Use the arrow keys to select, Enter to confirm and Ctrl+C to cancel. Existing files are preserved. Pass `-c staging.yaml` to choose another file.

```yaml
version: 1
name: example
server:
  host: server.example.com
  user: deploy
  port: 22
  # identity: ~/.ssh/id_ed25519
  setup:
    timezone: UTC
    swap: auto
    docker: true
    log_rotation: true
proxy:
  type: caddy
  domain: app.example.com
  https: auto
projects:
  api:
    path: ./backend
    remote: /opt/example-api
  web:
    path: ./frontend
    remote: /opt/example-web
```

Paths resolve from the configuration directory. Give each service a distinct directory directly under `/opt`. The shared proxy reserves `/opt/caddy`. Keep credentials outside this file. For editing, set `VISUAL` or `EDITOR` to a blocking editor such as `code --wait`. The fallback is vi or Windows Notepad. Invalid edits are discarded.

If only the server lacks internet access, configure [manual HTTPS](docs/offline-https.md) and use `glx deploy api --server-offline --resume`. Review changes with `glx diff api` and inspect history with `glx releases api`.

### Multiple servers

Register a profile from the current workspace for each target. Review inherited domains, project paths and SSH settings. Keep `.golivex/` and runtime environment files out of Git.

```sh
glx server add staging --host staging.example.org
glx server add production --host prod.example.org --env-file api=.env.production
glx server list
glx server compare staging production api
glx setup --server staging --dry-run
glx server overview
glx deploy api --env staging --dry-run
glx deploy api --targets @production --dry-run
glx promote api staging production --dry-run
```

See the [multi-server guide](docs/fleet.md) for setup, promotion prerequisites, failure handling and Caddy backend pools.

### Monitoring and alerts

```sh
glx observe collect --server staging
glx observe history --server staging --since 12h
glx observe uptime --all
glx observe alerts --all --json
glx observe enable --server staging --dry-run
```

See [monitoring](docs/monitoring.md) for the optional server timer, alert thresholds, backup age checks and private HTTPS webhook.

### Security

```sh
glx security audit --local
glx security audit --server staging --strict
glx security audit --all --json
glx security permissions --server staging --dry-run
glx security ssh --server staging --dry-run
glx security status --server staging
```

Read [security and recovery](docs/security.md) before applying changes. SSH and UFW changes affect the entire host. Verify independent console access first. Use deployment policies to require private files and explicit container isolation.

### Diagnostics

Local diagnostics report the platform, free disk space, Git, OpenSSH, Docker CLI, Compose and project paths. They skip daemon queries so a remote Docker context stays offline. A failed check returns a nonzero exit code.

Remote diagnostics require a verified host key in known_hosts and a configured SSH key, default key or agent. Verify the server fingerprint independently before first use. GoLiveX bypasses SSH configuration files, disables agent forwarding and refuses unknown host keys. The read-only probe checks Linux architecture, root disk space, Docker, Compose and engine access. It makes no deployment changes.

## Prepare a server

Setup targets Ubuntu 22.04 and 24.04 with systemd on AMD64 or ARM64. The server needs OpenSSH, Python 3.10+ and a root login or an administrator who can run the embedded Python helper using noninteractive sudo. The helper is sent over SSH for each command. No agent or source checkout remains on the server.

Verify the SSH host fingerprint through your provider before trusting it in OpenSSH. Configure a real host or IP, port and username. GoLiveX bypasses SSH configuration files, including aliases. Load encrypted keys into your SSH agent before running unattended commands.

```sh
glx server info        # OS, kernel, uptime and capacity
glx server security    # Read-only review of SSH, ports, firewall, APT and permissions
glx setup --dry-run    # Inspect the host and print the plan
glx setup              # Review the plan and confirm before applying
glx server status      # CPU, memory, swap, disk and Docker services
glx server ssh         # Interactive OpenSSH session
```

**Review the plan before applying.** The default answer is No. Use `--yes` for unattended setup. A lock serializes setup operations. If the planned steps change between inspection and execution, setup stops. Completed changes can persist after failure or cancellation. Inspect again before retrying.

- Defaults are UTC, NTP, and 2 GiB of persistent swap on hosts below 4 GiB RAM with no active swap and more than 4 GiB free. Use `swap: off` to skip swap creation. Existing swap stays in place.
- Setup can install Ubuntu Docker and Compose packages and enable the daemon. Adding missing JSON log limits (10 MiB, three files) **restarts Docker and can interrupt services**. Existing limits are preserved. Defaults apply to newly created containers. Use `log_rotation: false` to skip this step. With `docker: false` a working engine and Compose must already exist.
- Setup creates the shared `glx-proxy` bridge, service directories, `images/`, `data/` and missing empty `.env` files. Existing application files are preserved. Use [glx deploy](docs/deployment.md) to activate a project after setup.
- `glx server security` uses local APT metadata and SSH defaults. It performs a read-only review. Explicit access changes use `glx security ssh` and `glx security firewall`.

### Caddy

With `proxy.type: caddy`, point the domain at the host and make TCP 80/443 reachable. A fresh setup starts a standalone Compose service that also publishes UDP 443. Caddy requests certificates automatically and serves HTTP 503 until you configure application routes. Setup does not wait for public certificate issuance. Existing custom files are preserved. An existing stack must run a service named `caddy` under `/opt/caddy`. Use `proxy: {type: none}` to skip proxy management.

```sh
glx proxy status
glx proxy logs       # Last 100 lines
glx proxy validate   # Check the mounted Caddyfile
glx proxy reload     # Validate first, then reload
```

## Publishing a release

Run the release tests and review the [deployment checks](docs/deployment-handoff.md). Create the annotated tag at the reviewed main commit.

```sh
git push origin main
git tag -a v1.8.1 -m "GoLiveX v1.8.1"
git push origin refs/tags/v1.8.1
```

The tag triggers tests, six cross-builds and publication of the installers, binaries and SHA256SUMS. For Forgejo, push main and the new tag to the Forgejo remote instead. Replace the example version with the next unused version.

```sh
git push forgejo main
git push forgejo refs/tags/v1.8.1
```

Forgejo runs tests on main and publishes only stable version tags. Its workflow uses the GLX runner’s `docker` label, the internal Forgejo service at `http://web:3000`, and the built-in job token. A draft becomes public after all nine assets upload.

## How it works

The goal is to deploy from your workstation to a VPS you control. Keep the source checkout and build tools on your machine. Run the application on the server with Docker Compose and a shared Caddy reverse proxy.

| Step | On your workstation | On your server |
| --- | --- | --- |
| **Plan** | Read `golivex.yaml` and show proposed changes. | Inspect running services, image versions and free space over SSH. |
| **Build** | Optionally run local CI, then build the application image. | Keep the current release serving traffic. |
| **Transfer** | Send the required image data and deployment configuration over SSH. | Load the image without cloning the repository. |
| **Activate** | Report the release and its health. | Apply Compose changes and verify the service. |

The intended workflow requires no hosted CI, private container registry or permanent GoLiveX agent. You can still push code to your Git host independently.

## Server layout

Each project gets its own Compose file, environment and persistent data. Caddy manages HTTPS for the shared host.

```text
/opt/
├── caddy/
│   ├── images/
│   ├── data/
│   │   ├── certs/
│   │   └── config/
│   └── docker-compose.yaml
├── backend/
│   ├── images/
│   ├── data/
│   ├── .env
│   └── docker-compose.yaml
└── frontend/
    ├── images/
    ├── data/
    ├── .env
    └── docker-compose.yaml
```

## Roadmap

The next phase focuses on managing multiple hosts and environments.

| Version | Priority |
| --- | --- |
| v0.5.0 | [Compose deployment and environment management](docs/deployment.md) |
| v0.6.0 | [Analyze projects](docs/analyze.md) and explain deployment blockers |
| v0.7.0 | [Generate and verify Docker files](docs/dockerize.md) with local prerequisite checks |
| v0.8.0 | [Import existing environment files and check production readiness](docs/environment.md) |
| v0.9.0 | [Discover projects and coordinate resources, routing and dependencies on one host](docs/workspaces.md) |
| v0.10.0 | [Offline HTTPS](docs/offline-https.md), [incremental transfers and compatible rollback](docs/releases.md) |
| v0.11.0 | [Database operations](docs/databases.md), [service lifecycles, logs and monitoring](docs/services.md) |
| v0.12.0 | [Encrypted project backups, recovery and migration between hosts](docs/project-backups.md) |
| v0.13.0 | [Server profiles, environments, coordinated deployments and image promotion](docs/fleet.md) |
| v0.14.0 | [Resource history, health probes, uptime and incident notifications](docs/monitoring.md) |
| v0.15.0 | [Server hardening, firewall and SSH access management, container and secret checks](docs/security.md) |
| v0.16.0 | [Interactive dashboard](docs/dashboard.md) and [first SSH login](docs/ssh-init.md) |
| v0.17.0 | [Performance, recovery, load tests and compatibility](docs/reliability.md) |
| v1.0.0 | [Stable release and upgrade guide](docs/v1.md) |
| v1.1.0 | [Single-host deployment adoption](docs/adoption.md) |
| v1.2.0 | [Compose conversion, cold backups and partial activation recovery](docs/adoption.md#prepare-a-compose-deployment) |
| v1.2.1 | [Stable adoption checks when Docker reorders mounts](docs/v1.2.md) |
| v1.2.2 | [Keep adoption valid when legacy containers leave external bridges](docs/v1.2.md) |
| v1.3.0 | [PostgreSQL seed history, cleanup, refresh and project-defined resets](docs/databases.md#managed-postgresql-datasets-and-resets) |
| v1.4.0 | [GoLiveX Hub](docs/hub.md) and [mirror selection](docs/mirrors.md) |
| v1.5.0 | [Smaller Docker builds](docs/dockerize.md#smaller-builds-and-transfers), [incremental transfers](docs/releases.md#transfer) and live terminal progress |

Have a deployment scenario you want GoLiveX to support? [Open an issue](https://github.com/Kourosh37/GoLiveX/issues) with your setup and expected workflow. Keep credentials, private keys and production data out of examples.

## License

GoLiveX is licensed under the [GNU Affero General Public License v3.0 only](LICENSE) (`AGPL-3.0-only`).
