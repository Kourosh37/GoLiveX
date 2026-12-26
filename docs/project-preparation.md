# From a local project to production

GoLiveX v1.0.0 includes [analysis](analyze.md), [Docker generation](dockerize.md) and [production readiness](environment.md). See [multi-project workspaces](workspaces.md) for dependency planning and host inventory. The [deployment guide](deployment.md) covers current deployment commands.

## v0.6.0 — Read-only project analysis

The CLI calls `internal/analyze.Scan` and emits version 1 reports. Use the structured report as input to future generation. Keep discovery independent of file generation and command execution. Recheck ambiguous findings before generating files.

- Locate application roots, including nested workspaces. Inspect manifests, lockfiles, runtime constraints, source references, framework configuration, database schemas and existing container files.
- Identify build and start commands, package managers, ports, bind addresses, workers, scheduled jobs, health endpoints, migrations, persistent paths and dependencies such as databases, caches and object storage.
- Compare referenced environment names with examples and existing project environment files. Report names and locations only. Never print values, source excerpts containing secrets or connection strings.
- Explain each finding with file paths and evidence. Separate blockers, warnings and unknowns. Distinguish inferred settings from verified behavior. Ask for a decision when manifests conflict or a dependency could be external.
- Skip generated and dependency directories, bound file reads and stay within the project tree. Never execute project code, install dependencies, write files or contact a remote service during static analysis.

For example, a database driver and a schema can identify PostgreSQL. They cannot establish whether the user wants a managed database or a new container. Report that choice before generating services.

### Regression and acceptance tests

Begin with disposable Node.js, Python and Go fixtures, plus a mixed monorepo and an unsupported project. Include an app listening on localhost, missing deployment files, conflicting lockfiles, a database URL and an environment key referenced only in code.

Verify stable output across repeated runs, correct attribution to each application, actionable missing-file reports and explicit uncertainty for unsupported cases. Test with Docker and network access unavailable. Confirm the tree is unchanged, project scripts did not run and synthetic secret values never appear in output or errors.

## v0.7.0 — Docker generation and verification

See the [Dockerization guide](dockerize.md) and `internal/dockerize/` for supported recipes. CLI orchestration, prerequisite approvals and verification live under `cmd/glx/`. Verify compatibility with the production Compose subset whenever changing generated files.

Regression checks include safe previews, no-op regeneration, manual edit protection, simulated package transactions and opt-in Docker integration. Keep verification on disposable services and synthetic data. Never connect test migrations to production.

## v0.8.0 — Environment import and readiness

See [Production environments and readiness](environment.md) for import, diff, check, fix and file-based deployments. The shared planner in `cmd/glx/env_plan.go` separates runtime values from detected build inputs. Keep values out of reports, command arguments, release journals and CI snapshots. Exercise both the simulated SSH transport in `cmd/glx/review_test.go` and the remote helper tests when changing the protocol.

## v0.9.0 — Multiple projects on one host

See [workspaces](workspaces.md) for discovery, dependencies, explicit service sharing, capacity, port allocation, routing and activation summaries. The opt-in Docker integration check uses a cached python:3.12-slim-bookworm image and two disposable stacks.

```sh
GLX_TEST_DOCKER=1 python3 -B -m unittest discover -s cmd/glx/remote
GLX_TEST_DOCKER=1 go test -count=1 -race ./...
```

## v0.10.0 — Offline HTTPS, incremental transfer and rollback

Prepare [certificates and offline dependencies](offline-https.md). Review `glx diff` and the [release and recovery guide](releases.md). Test interrupted transfers and rollback compatibility on disposable workloads. Require an explicit recovery plan for migrations and changed credentials.

## v0.11.0 — Database and service operations

Review [database configuration and recovery](databases.md) and [service commands](services.md). The Docker integration tests also require cached PostgreSQL, Redis and Python images and local GnuPG. See the [handoff](deployment-handoff.md) for exact tags.

## v0.12.0 — Project backup and migration

Review the [disaster recovery guide](project-backups.md). Secure the recovery passphrase independently, plan downtime and rehearse a restore on a separate host. The optional whole-project integration tests require Restic 0.18 or newer.

## v0.13.0 — Multiple hosts and environments

Review [profiles, promotion and backend failover](fleet.md). Compare environment keys and preview the target group before activation. Test partial failures and recovery on disposable hosts.

## v0.14.0 — Health history and alerts

Review [resource history, uptime and alert delivery](monitoring.md). Collect a sample, check service probes and set backup age limits before enabling the systemd timer.

## v0.15.0 — Security

Review [workspace security and guarded access changes](security.md). Audit locally, verify private files and test compatible container isolation before enforcing deployment checks. Rehearse server changes with an independent recovery console.

## v0.16.0 — Interactive operations

[First SSH login](ssh-init.md) provisions a dedicated identity. The [terminal dashboard](dashboard.md) brings host and project views, logs, metrics and operational commands together.

## v0.17.0 — Performance and recovery

Review [load tests and recovery](reliability.md) for worker limits, interrupted transfers and resumable deployment.

## v1.0.0 — Stable CLI

See [upgrade notes and release verification](v1.md). Existing version 1 workspaces keep their settings.
