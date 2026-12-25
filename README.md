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

GoLiveX v0.2 adds interactive configuration and local and remote diagnostics. Deployment is on the roadmap.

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
glx help                 # Explore the CLI
glx init                 # Create golivex.yaml interactively
glx config validate      # Check the schema without contacting a server
glx config show          # Print normalized YAML
glx config edit          # Validate an edited copy before replacing the original
glx doctor               # Check local prerequisites and service directories
glx doctor --remote      # Inspect the configured Linux server over SSH
glx version              # Show the local version, OS and architecture
glx update               # Check GitHub and install a newer stable release
glx uninstall   # Confirm removal of the user installation
```

**Offline by default.** No telemetry, background requests or update reminders. After installation, only an explicit update contacts GitHub. Checksums rely on the same trusted release as the binaries.

Installers and updates show download progress in interactive terminals. For unattended removal use `glx uninstall --yes`. Project files stay intact. Linux and macOS keep the shared `~/.local/bin` PATH entry. Windows schedules removal of the executable and its dedicated user PATH entry on exit. Reopen your terminal afterward.

### Project configuration

Run `glx init` from your workspace. Choose Caddy for automatic HTTPS or select None to omit the domain. Add each service separately. Use the arrow keys to select, Enter to confirm and Ctrl+C to cancel. Existing files are preserved. Pass `-c staging.yaml` to choose another file.

```yaml
version: 1
name: example
server:
  host: server.example.com
  user: deploy
  port: 22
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

### Diagnostics

Local diagnostics report the platform, free disk space, Git, OpenSSH, Docker CLI, Compose and project paths. They skip daemon queries so a remote Docker context stays offline. A failed check returns a nonzero exit code.

Remote diagnostics require a verified host key in known_hosts and a default SSH key or agent. Verify the server fingerprint independently before first use. GoLiveX bypasses SSH configuration files, disables agent forwarding and refuses unknown host keys. The read-only probe checks Linux architecture, root disk space, Docker, Compose and engine access. It makes no deployment changes.

## Publishing a release

From a clean, reviewed main branch, push a new stable version tag. Use a unique tag for each release.

```sh
git push origin main
git tag -a v0.2.1 -m "GoLiveX v0.2.1"
git push origin v0.2.1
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

- [ ] **First deployment** — local builds and Compose health checks.
- [ ] **Server setup** — Docker installation, shared networks and Caddy with automatic HTTPS.
- [ ] **Release management** — incremental transfers, deployment locks and rollback to compatible releases.
- [ ] **Recovery** — database backups, restore verification and migration to a new host.

Have a deployment scenario you want GoLiveX to support? [Open an issue](https://github.com/Kourosh37/GoLiveX/issues) with your setup and expected workflow. Keep credentials, private keys and production data out of examples.

## License

GoLiveX is licensed under the [GNU Affero General Public License v3.0 only](LICENSE) (`AGPL-3.0-only`).
