<p align="center">
  <img src="assets/banner.svg" width="100%" alt="GoLiveX — From code to production. One command.">
</p>

<p align="center">
  <strong>A Go CLI for deploying Docker Compose projects over SSH.</strong>
</p>

<p align="center">
  <a href="#project-status"><img alt="Status: Preview" src="https://img.shields.io/badge/status-preview-62f3cf?style=flat-square&amp;labelColor=102c43"></a>
  <a href="#commands"><img alt="CLI: glx" src="https://img.shields.io/badge/cli-glx-91d7ff?style=flat-square&amp;labelColor=102c43"></a>
  <a href="LICENSE"><img alt="License: AGPL-3.0-only" src="https://img.shields.io/badge/license-AGPL--3.0--only-c4b5fd?style=flat-square&amp;labelColor=102c43"></a>
</p>

<p align="center">
  <a href="#install">Install</a> ·
  <a href="#commands">Commands</a> ·
  <a href="#server-layout">Server layout</a> ·
  <a href="#roadmap">Roadmap</a>
</p>

## Project status

The first milestone delivers the CLI, per-user installation and manual updates. Deployment is on the roadmap.

## Install

Choose your terminal. These commands require a published [GitHub Release](https://github.com/Kourosh37/GoLiveX/releases/latest). The installers detect AMD64 or ARM64, verify the binary against the release's SHA-256 manifest and add its directory to your user PATH.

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

## Commands

```sh
glx version     # Show the local version, OS and architecture
glx update      # Check GitHub and install a newer stable release if available
```

**Offline by default.** No telemetry, background requests or update reminders. Only an explicit update contacts GitHub after installation. Checksums detect damaged downloads. They rely on the same trusted GitHub release as the binaries.

## Publishing a release

From a clean, reviewed main branch, push a new stable version tag. Use a unique tag for each release.

```sh
git push origin main
git tag -a v0.1.0 -m "GoLiveX v0.1.0"
git push origin v0.1.0
```

The tag triggers tests, six cross-builds and publication of the installers, binaries and SHA256SUMS. Ordinary branch pushes skip this workflow.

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

- [ ] **First deployment** — configuration validation, SSH host verification, local builds and Compose health checks.
- [ ] **Server setup** — Docker installation, shared networks and Caddy with automatic HTTPS.
- [ ] **Release management** — incremental transfers, deployment locks and rollback to compatible releases.
- [ ] **Recovery** — database backups, restore verification and migration to a new host.

Have a deployment scenario you want GoLiveX to support? [Open an issue](https://github.com/Kourosh37/GoLiveX/issues) with your setup and expected workflow. Keep credentials, private keys and production data out of examples.

## License

GoLiveX is licensed under the [GNU Affero General Public License v3.0 only](LICENSE) (`AGPL-3.0-only`).
