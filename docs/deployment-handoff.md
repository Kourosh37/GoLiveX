# GoLiveX · Deployment engine handoff

**Resume here after v0.4.0.** The next milestone is **v0.5.0**. This document records the proposed design and acceptance criteria. Deployment and environment commands have not been implemented at this checkpoint.

## Starting a new session

Open the GoLiveX checkout (`~/Desktop/GoLiveX` on the original workstation). Read this file, [README](../README.md) and [Local CI](local-ci.md). Check for changes since this handoff before coding.

```sh
git status -sb
git log -5 --oneline
git diff --stat v0.4.0..HEAD
```

The baseline is tag `v0.4.0` at `6f092a1`. Start with a read-only comparison of both WhiteLand deploy clients, then implement the local deployment schema and planning tests. Keep the existing deploy clients operational until the new engine has been tested. Work in GoLiveX. Use disposable fixtures for integration tests. A request to implement the engine does not authorize deploying to production, running real migrations or publishing a release.

### Existing building blocks

| Milestone | What to reuse |
| --- | --- |
| v0.1–0.2.1 | Go CLI, installers, manual updates, uninstall, interactive init, strict YAML, diagnostics and download progress. Start with `cmd/glx/main.go`, `config.go`, `form.go`, `progress.go`. |
| v0.3.0 | `cmd/glx/remote.go` and embedded `cmd/glx/remote/host.py` implement SSH, Ubuntu setup, server and Caddy commands. Setup inspects, plans, locks, rechecks, applies and verifies. |
| v0.4.0 | `cmd/glx/ci.go` and `internal/ci/` implement local Docker pipelines. Review `state.go` for source capture and records, `run.go` for selection and execution, and `docker.go` for isolation. |

GoLiveX is a reusable tool. Keep app-specific paths, services and migration commands in configuration. No telemetry, background network calls, GitHub CI dependency or permanent remote agent. GitHub Actions currently publishes tagged releases only. Keep normal pushes independent of CI. Preserve strict SSH host verification, explicit keys or agent, and noninteractive sudo support.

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

## Decisions to settle before implementation

- How to order dependent projects and handle failures after earlier projects succeed.
- How to declare HTTP checks, route ownership, path-prefix behavior and migration retry safety.
- How offline mode handles public TLS issuance or renewal by Caddy. Report any operation requiring network access before applying it.
- Whether to reuse the existing WhiteLand chunk protocol now or begin with whole changed images. Fine-grained deltas and a user-facing rollback command are planned for v0.6.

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

Update README and add deployment examples. Commit in reviewable stages. Provide push and tag commands to the maintainer after verification. Do not tag this planning checkpoint as v0.5.0.

## Later milestones

- **v0.6.0** — incremental transfers and rollback.
- **v0.7.0** — service lifecycle, logs and resource management.
- **v0.8.0** — backup, restore and host migration.
- **v0.9.0** — multiple hosts and environments.
- **v1.0.0** — stable public release.
