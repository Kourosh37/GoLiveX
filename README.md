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
  <a href="#guides">Guides</a> ·
  <a href="docs/reference.md">CLI reference</a>
</p>

GoLiveX (`glx`) finds apps in your workspace, generates Docker files, and previews changes before you deploy. Your source stays on your machine. The server runs your containers without a GoLiveX agent.

![Scan a Go API and a static site, generate five files for the API, then scan again to confirm the API has no static blockers.](assets/quick-start.gif)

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

**1. Inspect your app.** From a workspace containing an app in `./api`, preview the files GoLiveX would generate. These commands work offline without Docker or a server.

```sh
glx scan --recursive
glx dockerize ./api --dry-run
```

**2. Prepare the deployment.** For a new app, run the generator and review its changes. If you already have [production Compose and deployment files](docs/deployment.md), skip the generator.

```sh
glx dockerize ./api
glx init
glx check api
```

In `glx init`, name the project `api`, select `./api`, and enter your [SSH details](docs/ssh-init.md). Resolve any blockers and [configure runtime secrets](docs/environment.md) before deploying.

**3. Preview and deploy.** Use a local Docker engine with Compose and Buildx, and an [Ubuntu host](docs/reference.md#prepare-a-server) you administer. For a public URL, point your domain at the server and [add a route](docs/deployment.md) first.

```sh
glx setup --dry-run
glx setup
glx deploy api --dry-run
glx deploy api
```

![A deployment preview showing the target host, persistent data, resource estimates, and Caddy HTTPS route.](assets/deploy.gif)

Run `glx dashboard` to check service health and inspect logs.

## Local CI

Run tests and builds in Docker before pushing. In a trusted project, run `glx ci init` once and review the generated pipeline before executing it. See [GoLiveX’s own pipeline](glx-ci.yaml) for an example.

```sh
glx ci --dry-run
glx ci
```

![Preview a two-stage pipeline, then run unit tests and build the API locally.](assets/local-ci.gif)

## Guides

| Task | Documentation |
| --- | --- |
| Prepare an app | [Analysis](docs/analyze.md) · [Docker generation](docs/dockerize.md) · [Local CI](docs/local-ci.md) |
| Deploy and operate | [Workspaces](docs/workspaces.md) · [Multiple servers](docs/fleet.md) · [Dashboard](docs/dashboard.md) · [Rollback](docs/releases.md) |
| Work with limited connectivity | [Registry mirrors](docs/mirrors.md) · [Offline deployment and TLS](docs/offline-https.md) |
| Protect your data | [Backups](docs/project-backups.md) · [Server recovery](docs/server-recovery.md) · [Security](docs/security.md) |
| Install self-hosted apps | [Forgejo, Jitsi Meet, File Browser, and Rocket.Chat](docs/hub.md) |

[AGPL-3.0-only](LICENSE) · [Report an issue](https://github.com/Kourosh37/GoLiveX/issues) · [Publish a release](docs/reference.md#publishing-a-release)
