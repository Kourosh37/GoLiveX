# Local CI

Run GoLiveX from a trusted checkout with Docker running Linux containers. The CLI uses the local Docker socket or Windows named pipe. A standalone project needs no server, SSH key, GitHub account or `golivex.yaml`.

```sh
glx ci init
glx ci --dry-run
glx ci
```

Review the generated `glx-ci.yaml` before executing it. The generator detects Node (npm, pnpm and Yarn), Go, Python, Cargo, Make, Dockerfile and Compose projects. Detection picks the first matching template. Docker-only templates provide a smoke check. Add the actual application tests, dependencies and build commands yourself. Initialization preserves existing files.

## Pipeline

See [the GoLiveX pipeline](../glx-ci.yaml) for a working example. A Node project might use this file.

```yaml
version: 1
ci:
  image: node:24-bookworm
  cpus: 2
  memory: 2g
  timeout: 15m
  cache: [/root/.npm]
  stages:
    - name: prepare
      steps:
        - name: install
          run: npm ci
    - name: quality
      parallel: true
      steps:
        - name: lint
          run: npm run lint
        - name: format
          run: npm run format:check
    - name: tests
      steps:
        - name: unit
          run: npm test
          timeout: 5m
    - name: build
      steps:
        - name: production
          run: npm run build
```

Each step runs via `/bin/sh -ec` in `/work` with `CI=true`. Linux images must include a shell and sleep. Files persist across steps in the same disposable runner. Each command gets its own shell. Stages run in order. Only mark a stage parallel when its steps are independent and safe to run against shared files and services. Up to four steps run concurrently. CPU and memory limits apply to the runner. Default timeout is 15 minutes per step, with a maximum of 24 hours.

Choose one execution mode under `ci`.

- **Image** uses an existing local image and pulls it if missing. Pin versions for repeatability.
- **Dockerfile** replaces `image` with `dockerfile: Dockerfile.ci` and an optional `target: development`. Docker builds the snapshot with its layer cache. Build tags include the project and source hash.
- **Compose** replaces `image` with `compose: compose.ci.yaml` and `service: runner`. Use a dedicated test definition. The runner contributes its image and literal environment. GoLiveX controls its entrypoint. Other services start on a unique network before the checks run. Compose waits for configured health checks.

```yaml
# compose.ci.yaml
services:
  runner:
    image: node:24-bookworm
    environment:
      REDIS_URL: redis://redis:6379
  redis:
    image: redis:8.2.13-bookworm
    healthcheck:
      test: ["CMD", "redis-cli", "ping"]
      interval: 1s
      timeout: 3s
      retries: 20
```

The Compose subset accepts only services with images, literal environment maps, command lists and basic health checks. Published ports, external networks, bind mounts, includes, builds, privileged settings and environment files are rejected. Service containers and their anonymous volumes are removed after the run. Dedicated dependency cache volumes and Docker images persist.

## Execution

```sh
glx ci --full                  # Default, execute all configured stages
glx ci --stage tests           # Include every earlier stage
glx ci --step lint             # Include prerequisites
glx ci --stage tests --step unit
glx ci --dry-run               # Inspect selection without Docker
glx ci --retry                 # Resume after failure on unchanged sources
glx ci --smart                 # Reuse an identical successful full result
glx ci --no-cache              # Skip cache volumes and Docker build cache
glx ci --offline               # Require local images and cached dependencies
glx ci --verbose               # Show captured output as each command finishes
```

A step selection includes previous sequential steps. Independent siblings are skipped. Retry rebuilds prerequisites, reruns failed parallel steps and continues through remaining stages. A timeout interrupts the runner, so retry replays the interrupted stage. Partial and retry runs never qualify as full successes. Ctrl+C requests cancellation and cleanup. An abrupt process kill or Docker outage can leave resources behind.

**Network access:** regular CI can pull images, build with network access and execute network-enabled project commands. Offline runs disable the runner network or use an internal Docker network when services need each other. Missing images fail immediately. Offline Dockerfile runs require a previously built image for that exact snapshot. Combining offline Dockerfile execution with no-cache is rejected. Package managers may need their own offline flags.

## Multiple projects

Run from the directory containing your existing `golivex.yaml`. Project paths are relative to that file. A local `glx-ci.yaml` takes precedence for unnamed runs. Use `-c golivex.yaml` to explicitly select the workspace.

```sh
glx ci init backend
glx ci init frontend
glx ci backend
glx ci frontend --stage quality
glx ci --parallel             # Up to two projects concurrently
glx ci history backend
glx ci logs backend --id RUN_ID
```

## History and source identity

```sh
glx ci status
glx ci history
glx ci logs
```

GoLiveX snapshots tracked and non-ignored untracked files, including uncommitted changes. Outside Git it walks regular files. It excludes common private files and directories such as `.env*`, `.npmrc`, `.ssh`, private key files, `*.p12`, `*.pfx`, `*.glx`, `database.dump` and its compressed or encrypted variants, `certs`, `certificates`, `.git`, `node_modules` and virtual environments. With an unchanged [generated .dockerignore](dockerize.md#smaller-builds-and-transfers), the snapshot also skips matching caches and generated artifacts while retaining project control files. Symlinks and submodules are unsupported. The source fingerprint covers relative paths, modes, file contents and the pipeline itself. Status compares the latest run to the current source and lists changes.

Smart reuse requires the latest run to be a full success on the same input fingerprint, Docker image IDs and execution mode. It cannot detect changes in external services or registries behind a local tag. Run full checks for those cases. A cache hit references the original result. Local history is informational and can be modified by the local user.

The latest 50 runs per checkout are stored under `~/.golivex/{history,logs,cache}`. Dependency caches use project-scoped Docker volumes. Output is bounded per stream. Common credential patterns are masked before log storage. Redaction cannot recognize arbitrary secrets. Use disposable test data, keep credentials outside the checkout and only run trusted projects.
