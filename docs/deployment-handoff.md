# GoLiveX · Deployment engine handoff

## Current checkpoint

[v1.2.0](v1.2.md) adds Compose preparation, job verification, named bridges, automatic cold copies and partial rollback. v1.1 introduced [single-host adoption](adoption.md) using explicit source mappings and staged releases. Rehearse WhiteLand on a disposable host before production, including proxy switching, external jobs, backup recovery and any database format changes.

The v0.5.0 preview at `8421282` implements deployment and environment commands. Read the [deployment guide](deployment.md) for current behavior and the [release history](reference.md#release-history) for past milestones. The v0.6.0 development build adds [read-only project analysis](analyze.md). The v0.7.0 development build implements [Docker generation and verification](dockerize.md). The v0.8.0 development build adds [environment import and production readiness](environment.md). The v0.9.0 build adds [multi-project workspaces](workspaces.md). The v0.10.0 development build adds [manual TLS and offline bootstrap](offline-https.md) plus [incremental transfers, deployment history and recovery](releases.md). The v0.11.0 build adds [database operations](databases.md) and [service lifecycle, logs and monitoring](services.md). The v0.12.0 build implements [encrypted project backup, recovery and host migration](project-backups.md). The v0.13.0 build adds [multi-host and environment management](fleet.md). The v0.14.0 build implements [resource history, uptime and alerts](monitoring.md). The v0.15.0 build adds [server hardening and deployment security policies](security.md). The v0.16 milestone adds [first-login key enrollment](ssh-init.md) and the [interactive dashboard](dashboard.md). The v0.17 milestone covers [load and recovery](reliability.md). The [v1.0.0 release](v1.md) retains schema version 1. Keep the validation gaps below visible during maintenance.

The WhiteLand comparison, schema and initial engine are complete. Local checks covered the Go race suite, vet, Python tests, Docker integration, offline CI and six cross-builds. A temporary two-project fixture used real Docker with simulated SSH. Updating only the frontend preserved the backend environment, Compose file and active release. Caddy accepted a generated configuration.

The database integration suite uses cached postgres:18.6, redis:8.0.5 and python:3.12-slim-bookworm images, GnuPG and simulated SSH. Verify MySQL, MariaDB, MongoDB and SQL Server on disposable stacks. Check timer installation, timezone, scheduled retention and interrupted recovery on a disposable Ubuntu host before production rollout.

The project recovery suite uses Restic 0.18+, SQLite and a disposable Python Compose service. It exercises incremental backup, export, selective extraction and failed activation. The migration relay uses a simulated SSH transport. Verify actual two-host cutover, manual TLS migration, exclusive Docker volumes, timers and external S3 or MinIO recovery before using the feature in production.

The fleet tests cover independent profiles, key comparison, group selection, cycles, promotion and failed providers over simulated SSH. The Docker suite validates the generated Caddy pool. Before production use, rehearse a real two-host image relay, loss of a backend, partial group failure, manual TLS and per-host rollback. Verify the destination environment and persistent data after promotion. Profiles and selection live under `.golivex/servers/`.

The monitoring suite exercises the embedded SSH helper with simulated transport, SQLite retention, incidents, retry, generated timer scripts, TLS probes and service checks against a disposable Docker application. Verify systemd activation after reboot, an actual HTTPS receiver, certificate rotation, backup failures, clock changes and fleet outages on disposable hosts. Monitoring is opt-in. The collector cannot alert from a powered-off machine.

The security suite checks redacted findings and permission changes using temporary files, verifies a restricted service on real Docker and simulates SSH, UFW and timer recovery. Before enabling on production hosts, rehearse inactive and active UFW, fresh key login, timed recovery after disconnect, conflicting OpenSSH directives, IPv6, nonstandard ports and manual rollback on a disposable Ubuntu VM with console access. Avoid unattended access changes in the dashboard. Preserve typed confirmation and fresh-session verification.

**Deployment verification still to confirm** — verify real SSH and noninteractive sudo on disposable hosts, ARM64 execution, cross-platform image transfer, public TLS and routed health checks. Exercise interruption and recovery against the checklist below. Keep the existing deploy clients operational. Do not deploy to production, run real migrations or publish a release as part of development.

## Starting a new session

Read the [README](../README.md), [Local CI](local-ci.md) and the guide for the selected milestone. Check changes since the preview before coding.

```sh
git status -sb
git log -5 --oneline
git diff --stat 8421282..HEAD
```

The sections below preserve the original v0.5 design and acceptance criteria for verification. The preview implementation lives in `cmd/glx/deploy_config.go`, `deploy.go`, `env.go` and `remote/deploy.py`.

### Existing building blocks

| Milestone | What to reuse |
| --- | --- |
| v0.1–0.2.1 | Go CLI, installers, manual updates, uninstall, interactive init, strict YAML, diagnostics and download progress. Start with `cmd/glx/main.go`, `config.go`, `form.go`, `progress.go`. |
| v0.3.0 | `cmd/glx/remote.go` and embedded `cmd/glx/remote/host.py` implement SSH, Ubuntu setup, server and Caddy commands. Setup inspects, plans, locks, rechecks, applies and verifies. |
| v0.4.0 | `cmd/glx/ci.go` and `internal/ci/` implement local Docker pipelines. Review `state.go` for source capture and records, `run.go` for selection and execution, and `docker.go` for isolation. |

GoLiveX is a reusable tool. Keep app-specific paths, services and migration commands in configuration. Keep telemetry off. Limit background operations to explicitly enabled schedules and webhook delivery. Preserve independence from hosted CI and permanent remote agents. GitHub Actions currently publishes tagged releases only. Keep normal pushes independent of CI. Preserve strict SSH host verification, explicit keys or agent, and noninteractive sudo support.

The two reference checkouts are siblings under `~/Desktop/work_projects/` on the original workstation.

- `whiteland_core_api/deploy/cli/`
- `whiteland_frontend_web/deploy/cli/`

Read both `deploy/DEPLOY.md` files. Compare `main.go`, `client.go`, `host.go`, `package.go`, `transfer.go`, `activate.go`, `release.go` and tests. Look for image chunking, missing-content detection, staging, release journals, previous versions, health checks and cleanup. Inspect backend migration and backup handling separately. Record reusable behavior and project-specific assumptions. Do not copy credentials, customer data, demo seed/reset operations or hard-coded infrastructure into GoLiveX.

## Proposed configuration boundary

```text
workspace/
├── golivex.yaml
├── backend/
│   ├── glx-ci.yaml
│   ├── glx-deploy.yaml
│   ├── Dockerfile
│   └── compose.yaml
└── frontend/
    ├── glx-ci.yaml
    ├── glx-deploy.yaml
    ├── Dockerfile
    └── compose.yaml
```

- **golivex.yaml** already defines server, SSH options, proxy, project names, local paths and remote roots. Keep existing version 1 files usable. Resolve paths from the declaring file.
- **glx-ci.yaml** already defines independent local checks. Ordinary deployment must work without this file.
- **glx-deploy.yaml** is proposed per project. Define a versioned schema covering production Compose input, build context, Dockerfile, target, image mapping, environment requirements, optional migrations, routes and health checks. Keep deployment Compose separate from the restricted CI Compose parser.

Illustrative migration fragment, subject to schema design:

```yaml
version: 1
deploy:
  migrations:
    service: backend
    command: pnpm db:migrate
```

## Target command contract

| Proposed command | Expected behavior |
| --- | --- |
| `glx deploy` | Deploy all configured projects in deterministic order without checking CI. |
| `glx deploy backend`, `glx deploy frontend` | Select one named project. Preserve unrelated projects and proxy routes. |
| `glx deploy --local-ci` | Run full local CI for selected projects first. Stop before remote changes if any check fails. |
| `glx deploy --require-ci` | Require an existing successful full result matching the exact inputs. Never silently run CI or accept a stale result. |
| `glx deploy --dry-run` | Inspect and describe changes without building, uploading, writing secrets, running migrations or changing the host. Distinguish estimates from measured sizes. |
| `glx deploy --force` | Redeploy unchanged inputs while keeping locks, verification and health checks. |
| `glx deploy --offline` | Permit SSH to the chosen host. Use local images and cached dependencies only. Fail explicitly on missing inputs. |
| `glx env init/edit/validate/push/pull` | Manage project environment files explicitly, with named-project selection and overwrite protection. |

## Implementation order and definition of done

1. **Schema and plan.** Validate all selected projects before changing any host. Reject unsafe paths, conflicting routes, unknown services and conflicting flags. Inspect target architecture, installed tooling, disk space, current images, active release and proxy state. Distinguish first install, update and no-op. Print the plan with project, target, platform, source and estimated changes.
2. **CI gates and immutable inputs.** Reuse the same source snapshot for checks and build, or recheck before activation. A Git SHA alone misses dirty and untracked files. CI currently excludes private files and stores local results under `~/.golivex`. Check the full-success marker, source, pipeline and image identity. Reject partial, failed, cancelled and mismatched runs. Define what happens when deploy inputs fall outside CI capture. Local history is not a signed attestation.
3. **Local packaging.** Build with Docker BuildKit for the detected Linux AMD64 or ARM64 target. Check cross-build support. Reuse build layers, collect required third-party images and compress artifacts. Render an image-only production Compose file. Reject build directives, source mounts and unresolved local dependencies on the server. Transfer only required images, runtime configuration and release metadata.
4. **Transfer.** Compare immutable image identities to skip unchanged images. Preflight staging and extraction space. Lock per project, recheck state after acquiring the lock, stage by release ID, verify SHA-256 before loading and retry interrupted transfers with bounded backoff. Show bytes, speed, ETA, elapsed time and concise errors. Keep previous working assets until health checks pass.
5. **Environment.** Preserve existing remote `.env` on ordinary updates. Detect missing keys by name. Generate secrets only for declared missing values using secure randomness. Keep secret values out of logs, command arguments, release metadata and Git. Use protected temporary files, atomic replacement and mode 0600. Validate before activation and require explicit overwrite for conflicting push or pull.
6. **Migration and activation.** Validate rendered Compose against the target environment without printing secrets. Run configured migrations using the new image before switching services. Abort on failure and record the outcome to avoid blind retries. Start services with local images only. Preserve persistent data. A previous image cannot reverse a database migration. Define backup and compatibility requirements before production use.
7. **Caddy.** Keep one standalone stack under `/opt/caddy`, with `Caddyfile`, `docker-compose.yaml`, `images/`, `data/certs/` and `data/config/`. Existing setup uses the `glx-proxy` bridge and a 503 placeholder. Support domains, subdomains, path routing and automatic TLS. Serialize shared proxy changes across projects. Preserve custom configuration, validate the candidate, reload gracefully and restore the previous configuration if validation or reload fails.
8. **Verify and finish.** Check running state, container health, application HTTP responses and routed reachability with deadlines. Publish success only after verification. Retain recovery state on failure, clean temporary resources and avoid global Docker pruning. Report which projects succeeded if a multi-project run stops midway.

Each remote project retains its own `/opt/<project>/{images/,data/,.env,docker-compose.yaml}`. Keep database and application state under `data/`. Empty directories created by setup do not imply a deployed release.

## Design decisions to review against the preview

- How to order dependent projects and handle failures after earlier projects succeed.
- How to declare HTTP checks, route ownership, path-prefix behavior and migration retry safety.
- Exercise manual certificate replacement and recovery on a disconnected host. Verify local DNS issuance against a staging CA before using live credentials.
- Test interrupted chunk transfers, staged switching, offline package dependency resolution and compatible rollback on disposable hosts.

## Verification and release

- Test on disposable targets with both fresh and populated state. Repeat a deployment, change only frontend, and verify backend, credentials, data and unrelated Caddy routes remain unchanged.
- Exercise stale CI, dirty source, absent offline images, concurrent runs, insufficient disk, interrupted or corrupt upload, migration failure, unhealthy containers, invalid proxy configuration and cancellation. Verify dry-run produces no remote mutations. Check logs for secret leakage.
- Run the existing suite from the checkout. The Go module uses Go 1.26. The optional Docker integration test expects a cached `debian:bookworm-slim` image. The workstation previously used a temporary Go toolchain, so verify availability first.

```sh
go test -race ./...
go vet ./...
python3 -B -m unittest discover -s cmd/glx/remote
GLX_TEST_DOCKER=1 go test -count=1 ./internal/ci
glx ci --offline  # requires a warm local cache
scripts/build.sh v0.5.0
```

Record the verification results and any remaining gaps. See the [release instructions](reference.md#publishing-a-release) for the maintainer commands. The [release history](reference.md#release-history) lists earlier versions.
