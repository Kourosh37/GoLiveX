<p align="center">
  <img src="assets/banner.svg" width="100%" alt="GoLiveX — From code to production. One command.">
</p>

<p align="center">
  <strong>A Go CLI for deploying Docker Compose projects over SSH.</strong>
</p>

<p align="center">
  <a href="#project-status"><img alt="Status: Design" src="https://img.shields.io/badge/status-design-62f3cf?style=flat-square&amp;labelColor=102c43"></a>
  <a href="#command-preview"><img alt="CLI: glx" src="https://img.shields.io/badge/cli-glx-91d7ff?style=flat-square&amp;labelColor=102c43"></a>
  <a href="LICENSE"><img alt="License: AGPL-3.0-only" src="https://img.shields.io/badge/license-AGPL--3.0--only-c4b5fd?style=flat-square&amp;labelColor=102c43"></a>
</p>

<p align="center">
  <a href="#how-it-works">How it works</a> ·
  <a href="#command-preview">Commands</a> ·
  <a href="#server-layout">Server layout</a> ·
  <a href="#roadmap">Roadmap</a>
</p>

## Project status

**GoLiveX is in the design stage.** There is no installable release yet. The commands and server layout below preview the proposed interface.

The first milestone is a single, repeatable deployment to an Ubuntu server. After that, the focus shifts to smaller updates, recovery and managing several projects on the same host.

## How it works

The goal is to deploy from your workstation to a VPS you control. Keep the source checkout and build tools on your machine. Run the application on the server with Docker Compose and a shared Caddy reverse proxy.

| Step | On your workstation | On your server |
| --- | --- | --- |
| **Plan** | Read `golivex.yaml` and show proposed changes. | Inspect running services, image versions and free space over SSH. |
| **Build** | Optionally run local CI, then build the application image. | Keep the current release serving traffic. |
| **Transfer** | Send the required image data and deployment configuration over SSH. | Load the image without cloning the repository. |
| **Activate** | Report the release and its health. | Apply Compose changes and verify the service. |

The intended workflow requires no hosted CI, private container registry or permanent GoLiveX agent. You can still push code to your Git host independently.

## Command preview

Imagine a web app and an API sharing one server. You changed the web app and want to leave the API running.

```sh
glx plan frontend              # Review the proposed changes
glx deploy frontend --local-ci # Run checks locally before deployment
glx status                     # Inspect the running services
```

For a project with a single service, the proposed shortcuts are:

```sh
glx init        # Create golivex.yaml
glx ci          # Run local checks without deploying
glx deploy      # Deploy directly from the current project
```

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
