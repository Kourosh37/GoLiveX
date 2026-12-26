# Deployment with GoLiveX v1.2.0

Use a disposable Ubuntu host prepared with `glx setup`. The client needs a local Linux Docker engine, Buildx with target support, recent Compose v2 with `config --no-env-resolution`, and the verified SSH access described in the [README](../README.md). Use compatible Docker image stores on both ends. The remote helper requires root or noninteractive sudo. Routed checks also need curl on the server.

Use [server profiles](fleet.md) to target one host, deploy an environment group or promote verified images. Check `glx server current` before making changes. A project with `env_file` configured merges local runtime keys during deployment.

For existing servers, see [adoption and recovery](adoption.md) before choosing remote paths or changing the proxy.

## Starting without Docker files

Deployment expects a production Compose definition and a Dockerfile for each local build. If you already have a project .env, skip init, check it with `glx env validate api` and review production values before pushing. Deploy reads the server copy. Start with [glx analyze](analyze.md) in v0.6.0 to discover project requirements. Use [glx dockerize](dockerize.md) for generation and verification. Use [reviewed import and readiness checks](environment.md) to prepare a separate production file and deploy with `--env-file`.

## Project files

Start with the README workspace and put these files alongside the API Dockerfile under `backend/`. This example assumes the application listens on port 8080, implements both endpoints, and has a Dockerfile stage named production.

`glx-deploy.yaml`

```yaml
version: 1
deploy:
  compose: compose.yaml
  builds:
    api:
      context: .
      dockerfile: Dockerfile
      target: production
  required: [APP_ORIGIN]
  generate: [SESSION_KEY]
  checks:
    - {service: api, port: 8080, path: /health}
  routes:
    - {service: api, port: 8080, path: /api}
```

`compose.yaml`

```yaml
services:
  api:
    restart: unless-stopped
    env_file: [.env]
    volumes: ["./data/uploads:/app/uploads"]
    depends_on: [cache]
  cache:
    image: redis:8-alpine
    restart: unless-stopped
    volumes: ["./data/redis:/data"]
```

Set either a build per service or a literal image. The context defaults to the project root and the Dockerfile path is relative to that context. Omit target for the final stage. Production Compose accepts services with image, command list, restart, cpus, mem_limit, [user, read_only, cap_drop, security_opt, pids_limit](security.md), ports, volumes under ./data, environment map, env_file list containing .env, depends_on list and healthcheck with test list, interval, timeout and retries. Version 1.2 adds init, tmpfs at /tmp or /run, stop_grace_period, healthcheck start_period, conditional depends_on and explicit network attachments. Declare isolated networks with internal: true or reuse existing bridges with external: true and a literal name. Keep default, edge and glx-prefixed names reserved. See [adoption](adoption.md#networks-and-one-shot-jobs). Use only public configuration in YAML and Dockerfiles. Never put secrets into commands or images.

For a separate frontend project serving the same domain, use a different remote root, a Compose service named web with its own image, and this deployment file.

```yaml
version: 1
deploy:
  compose: compose.yaml
  routes:
    - {service: web, port: 80, path: /}
```

Routes default to the workspace domain. Add `domain: api.example.com` to select another hostname. Longer prefixes match first, with segment boundaries and the original path preserved. A single remote project owns each domain and prefix. Caddy uses project-specific network aliases. Keep custom sites outside the generated block and avoid duplicate site addresses. Review DNS, public certificate access and upstream compatibility first. The route itself must answer GET with 2xx or 3xx. GoLiveX tests the configured protocol through loopback with the public hostname. It does not check external DNS or firewalls.

## Environment and deployment

Add `.env*` to the project .gitignore before creating secrets. Keep .env untracked. Use UTF-8 with one KEY=value per line, plain values and full-line comments. Avoid multiline values, shell expansion and Compose control variables. Keys in required and generate are disjoint.

```sh
glx env init api          # Create required blanks and random generated values
glx env edit api          # Fill APP_ORIGIN using VISUAL or EDITOR
glx env validate api
glx env push api          # Explicitly provision the target
glx env pull api          # Retrieve the current target file
glx deploy api --dry-run
glx deploy api
```

Push and pull refuse conflicting destinations unless given `--force`. Edit validates a private copy. Files are written atomically with Unix mode 0600. Protect the checkout with user-only ACLs on Windows. Ordinary deployment reads the remote environment, preserves existing values and appends absent generated keys. Empty generated assignments need explicit correction. Changes to the remote environment take effect on deployment.

## Execution

- `glx deploy` follows [workspace dependencies](workspaces.md). Use `--with-deps` with a named project or `--parallel 3` for independent branches. The summary distinguishes failures, skipped dependents, verified and unchanged projects.
- `--dry-run` inspects Docker, the host and active releases. Image counts are estimates. Actual compressed bytes are measured during packaging. No source, secrets or artifacts are uploaded during inspection.
- Ordinary deployment works without CI. `--local-ci` runs full checks before SSH and conflicts with dry-run and require-ci. `--require-ci` inspects the latest full success against the captured source, pipeline, CI image IDs and matching offline mode. Retry, partial, failed, cancelled and no-cache results do not qualify. History is editable local evidence. It does not attest to external dependencies, deployment base images or remote secrets.
- The build uses a private snapshot with [CI file selection](local-ci.md). Include the deployment file, Compose, Dockerfile and all build inputs in that selection. Excluded files cannot be copied into builds. Worktree changes after capture apply on the next run.
- Use `--server-offline` for local builds with a disconnected server or `--offline` for cached target images on a disconnected workstation. See [offline HTTPS and package preparation](offline-https.md) before deploying routes.
- `--force` recreates unchanged containers and rebuilds online. Already applied migration fingerprints are skipped. Pin third-party references and refresh local tags deliberately.
- Missing images use verified compressed chunks. Use `--resume` to reuse a local archive manifest. Docker IDs must survive save/load.

## Service and database operations

Inspect [services and live logs](services.md). Configure [native database backups](databases.md) before deploying migrations and rehearse a restore on a disposable copy.

## Recovery

For a lost host, planned migration or recovery of persistent data see [encrypted project backups](project-backups.md). Release rollback alone leaves persistent data in place.

Review the [release and recovery guide](releases.md) for staging strategies, backup commands, migration fingerprints, health failures and rollback. Start with `glx recovery status api` after an interrupted deployment. Check live services, Caddy, the environment and persistent data before resuming or aborting. Keep separate restorable backups.

## Design notes

Both WhiteLand clients compare missing image content, stage releases, journal changes and verify readiness. GoLiveX uses captured worktree inputs, per-project locks, verified image chunks and explicit migration configuration. The application owner supplies database-specific backup and reversal commands.
