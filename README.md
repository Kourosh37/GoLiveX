<p align="center">
  <img src="assets/banner.svg" width="100%" alt="GoLiveX — From code to production. One command.">
</p>

<p align="center">
  <strong>Build locally. Deploy Docker Compose over SSH.</strong>
</p>

<p align="center">
  <a href="#install">Install</a> ·
  <a href="#quick-start">Quick start</a> ·
  <a href="#local-ci">Local CI</a> ·
  <a href="#golivex-hub">Hub</a> ·
  <a href="#operations">Operations</a> ·
  <a href="docs/reference.md">CLI reference</a>
</p>

GoLiveX (`glx`) turns a local app into a Docker Compose deployment. Build images on your workstation, transfer missing image chunks over SSH, and check service health during rollout. No server agent or Git checkout required.

![GoLiveX v1.8.0 dashboard switching between host capacity, service health, container metrics, releases, and actions.](assets/dashboard.gif)

Run [`glx dashboard`](docs/dashboard.md) in a configured workspace. Press `1`–`7` to switch views, `j` / `k` to select a project, or `[` / `]` to change hosts. Use `--read-only` to hide actions.

## Install

**Install from Forgejo.** If international connectivity is disrupted in Iran and GitHub is unreachable, use these commands while you can still reach [git.dev37.ir](https://git.dev37.ir/kourosh/GoLiveX/releases). The installer, binary, and SHA-256 checksum all come from Forgejo.

**Linux & macOS**

```sh
curl -fsSL https://git.dev37.ir/kourosh/GoLiveX/raw/branch/main/scripts/install.sh | GLX_SOURCE=forgejo sh
```

**Windows PowerShell**

```powershell
$env:GLX_SOURCE = "forgejo"
iex ([Net.WebClient]::new().DownloadString("https://git.dev37.ir/kourosh/GoLiveX/raw/branch/main/scripts/install.ps1"))
```

<details>
<summary>Install from GitHub instead</summary>

**Linux & macOS**

```sh
curl -fsSL https://github.com/Kourosh37/GoLiveX/releases/latest/download/install.sh | sh
```

**Windows PowerShell**

```powershell
iex ([Net.WebClient]::new().DownloadString("https://github.com/Kourosh37/GoLiveX/releases/latest/download/install.ps1"))
```

</details>

Open a new terminal and run `glx version`. From v1.8.0, `glx update` tries Forgejo first, then GitHub if unavailable. To choose one, use `glx update --source forgejo` or `glx update --source github`.

## Quick start

### 1. Find your app

Start in a workspace with a service in `./api`. [Scan](docs/analyze.md) the source and preview the [Docker files](docs/dockerize.md) without running your code, starting Docker, or connecting to a server.

```sh
glx scan --recursive
glx dockerize ./api --dry-run
```

Run `glx dockerize ./api` to review and write the files. Skip generation if you already have [production Compose and deployment files](docs/deployment.md).

![GoLiveX detects a Go API and a static site, writes five files for the API after approval, then scans both again.](assets/quick-start.gif)

### 2. Connect a server

Run `glx init` from the workspace. Enter your [SSH details](docs/ssh-init.md), name the service `api`, and set its local directory to `./api`. Choose Caddy for HTTPS or None for a private deployment.

<details>
<summary>Watch the interactive setup wizard</summary>

![The glx init wizard configures an SSH key, Caddy, a public domain, and the local and remote paths.](assets/init.gif)

</details>

For a public API, point your domain at the host. Replace the example hostname, Compose service name, and internal port with yours. The route takes effect on the next deployment.

```sh
glx domain add api api.example.com --service app --port 8080
glx check api
```

<details>
<summary>Watch a route change and the readiness checks</summary>

![Add a route to the local workspace and inspect checks for storage, permissions, environment, migrations, and routing.](assets/routes.gif)

</details>

### 3. Preview and deploy

Use a local Docker engine with Compose and Buildx and an [Ubuntu host](docs/reference.md#prepare-a-server) you administer. Review the setup plan, resolve blockers, and [configure secrets](docs/environment.md) before deploying.

```sh
glx setup --dry-run
glx setup
glx deploy api --dry-run
glx deploy api
```

Here’s a preview for an existing app with PostgreSQL, Redis, persistent uploads, and a [manual TLS certificate](docs/offline-https.md).

![The deploy dry run checks TLS and previews the target, resource estimates, volumes, Caddy route, and rollout strategy.](assets/deploy.gif)

## Local CI

Run tests and builds in Docker before pushing. In a trusted project, run `glx ci init` once and review the generated pipeline. The [GoLiveX pipeline](glx-ci.yaml) shows how to combine parallel checks, tests, and a release build.

```sh
glx ci --dry-run
glx ci
```

![A local pipeline previews its stages, runs unit tests, and builds the API with a live progress bar.](assets/local-ci.gif)

See [Local CI](docs/local-ci.md) for caching, retries, and offline runs.

## GoLiveX Hub

Use `glx app browse` to search the catalog, inspect cached images, and choose an app or pack. Install Forgejo, File Browser, Jitsi Meet, or Rocket.Chat alongside your own services.

![Browse the Hub and inspect the cached Forgejo and Actions runner images before installation.](assets/hub.gif)

```sh
glx app info forgejo
glx app install forgejo --domain git.example.com
glx app installed
```

Short on RAM or CPU? Review the [resource check](docs/hub.md#resource-checks) before entering account details. Use `--allow-low-resources` to accept the warning for one install. Disk and hardware checks still apply.

The optional [Forgejo Actions runner](docs/hub.md#optional-forgejo-actions-runner) serves every repository on the instance and controls the host Docker daemon. Enable it only for trusted workflows.

## Operations

| Task | Where to start |
| --- | --- |
| Investigate a slow service | [Stream logs](docs/services.md) with `glx logs api -f` and watch container usage with `glx monitor api -f`. |
| Review a release | Run `glx releases api`, then [preview a rollback](docs/releases.md) with `glx rollback api --dry-run`. Rollback does not restore persistent data. |
| Move from staging to production | [Promote the tested images](docs/fleet.md) with destination settings. Preview with `glx promote api staging production --dry-run`. |
| Recover a deployment | Create [encrypted project backups](docs/project-backups.md) or an [offline recovery archive](docs/server-recovery.md) for an entire host. |
| Deploy with limited connectivity | Compare [registry mirrors](docs/mirrors.md) with `glx mirrors` and [prepare offline packages](docs/offline-https.md). |
| Manage an existing deployment | [Adopt a Compose project](docs/adoption.md), [connect related services](docs/workspaces.md), and [configure alerts](docs/monitoring.md). |

[CLI reference](docs/reference.md) · [Security](docs/security.md) · [Publishing](docs/reference.md#publishing-a-release) · [AGPL-3.0-only](LICENSE)
