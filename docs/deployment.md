# Deployment preview for v0.5.0

Use a disposable Ubuntu host prepared with `glx setup`. The client needs a local Linux Docker engine, Buildx with target support, recent Compose v2 with `config --no-env-resolution`, and the verified SSH access described in the [README](../README.md). Use compatible Docker image stores on both ends. The remote helper requires root or noninteractive sudo. Routed checks also need curl on the server.

## Starting without Docker files

The preview expects a production Compose definition and a Dockerfile for each local build. If you already have a project .env, skip init, check it with `glx env validate api` and review production values before pushing. Deploy reads the server copy. Start with [glx analyze](analyze.md) in v0.6.0 to discover project requirements. Use [glx dockerize](dockerize.md) for generation and verification. Use [reviewed import and readiness checks](environment.md) to prepare a separate production file and deploy with `--env-file`.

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

Set either a build per service or a literal image. The context defaults to the project root and the Dockerfile path is relative to that context. Omit target for the final stage. Production Compose accepts only services with image, command list, restart, ports, volumes under ./data, environment map, env_file list containing .env, depends_on list and healthcheck with test list, interval, timeout and retries. GoLiveX owns networks and image tags. Use only public configuration in YAML and Dockerfiles. Never put secrets into commands or images.

For a separate frontend project serving the same domain, use a different remote root, a Compose service named web with its own image, and this deployment file.

```yaml
version: 1
deploy:
  compose: compose.yaml
  routes:
    - {service: web, port: 80, path: /}
```

Routes default to the workspace domain. Add `domain: api.example.com` to select another hostname. Longer prefixes match first, with segment boundaries and the original path preserved. A single remote project owns each domain and prefix. Caddy uses project-specific network aliases. Keep custom sites outside the generated block and avoid duplicate site addresses. Review DNS, public certificate access and upstream compatibility first. The route itself must answer GET with 2xx or 3xx. GoLiveX tests HTTPS through loopback with the public hostname. It does not check external DNS or firewalls.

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

- `glx deploy` processes projects alphabetically. Use explicit named deployments for other dependency orders. All selected inputs, CI gates, inspections and local packaging finish before uploading. The first failure stops the run. Verified earlier projects remain active.
- `--dry-run` inspects Docker, the host and active releases. Image counts are estimates. Actual compressed bytes are measured during packaging. No source, secrets or artifacts are uploaded during inspection.
- Ordinary deployment works without CI. `--local-ci` runs full checks before SSH and conflicts with dry-run and require-ci. `--require-ci` inspects the latest full success against the captured source, pipeline, CI image IDs and matching offline mode. Retry, partial, failed, cancelled and no-cache results do not qualify. History is editable local evidence. It does not attest to external dependencies, deployment base images or remote secrets.
- The build uses a private snapshot with [CI file selection](local-ci.md). Include the deployment file, Compose, Dockerfile and all build inputs in that selection. Excluded files cannot be copied into builds. Worktree changes after capture apply on the next run.
- `--offline` needs existing target images and exact cached builds. Routed changes are blocked because automatic TLS may use the internet. Existing Caddy renewal, application code and migration network access are outside the CLI's control.
- `--force` recreates unchanged containers, rebuilds online and also runs configured migrations. Pin third-party references and refresh local tags deliberately. Missing images travel as whole gzip archives with SHA-256 verification. Docker IDs must survive save/load.

## Recovery

Optional migrations go under deploy.

```yaml
migrations:
  service: api
  command: ./bin/migrate
```

A migration runs through /bin/sh in the new image before Compose up, with dependencies already available externally or from a previous deployment. Use idempotent migrations compatible with running writers. Verify a separate restorable backup first. GoLiveX does not take a database backup or undo schema changes.

Each project lock protects state checks and changes. Inspect `images/active.json`, `images/pending.json` and the release directory under images after interruption. Pending state blocks automatic retries. Check migration state, actual containers, data and Caddy privately before reconciling the journal. Failed health checks can leave new containers running. A retained previous Compose file alone cannot restore the database. Keep recovery assets until verified and manage old releases manually. No global pruning runs.

## Design notes

Both WhiteLand clients compare missing image content, stage releases, journal changes and verify readiness. Their clean-HEAD policy, fixed deployment order, service names and database-specific backup and migration history do not generalize to every application. GoLiveX uses captured worktree inputs, whole missing images and explicit migration configuration. Block reuse and a rollback command are planned for v0.10.0.
