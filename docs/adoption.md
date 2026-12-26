# Adopt an existing deployment

Use GoLiveX v1.2.0 on one server at a time. Adoption creates ordinary GLX releases from your local production definitions and copies selected state on that server. Plan for downtime during shutdown, copy, startup and traffic switching. Keep a separate tested backup and rehearse on a disposable host first.

## Inventory and design

1. Run `glx init` in the workspace. Add one project or several. Give each a **fresh** remote root such as `/opt/glx-api`. Keep the old roots intact. Check `glx server current` if you use profiles.
2. Run `glx adopt scan` over SSH. It lists listening ports, running systemd services when available, Docker container names, Compose projects, mounts, volumes, restart policies and published ports. It omits command lines and environment values. Treat paths and service names as private infrastructure information.
3. Build the target [deployment definitions](deployment.md) for each project. Review service dependencies, checks, migrations, secrets, CPU architecture, paths, UID/GID and compatible database versions. For Compose use the preparation workflow below. Other supervisors require manual conversion.
4. Decide how to switch traffic. To keep a shared Nginx or Caddy instance, choose `proxy: {type: none}`, remove managed routes and use free loopback ports for a host proxy. A containerized proxy needs a reachable upstream on an appropriate network. Reserve new ports while the old stack runs. For GLX-managed Caddy, arrange a maintenance window, preserve existing sites, certificates and keys, and free the ports and reserved `/opt/caddy` before setup. GLX refuses to overwrite an unmanaged stack.
5. Configure the `adopt` blocks below. Run `glx config validate`, `glx setup --dry-run` and then `glx setup`. Review daemon restarts carefully. On an existing Docker server consider `server.setup.log_rotation: false`.

## Prepare a Compose deployment

Run these commands from the workspace with v1.2.0. The first two only inspect the server. Review the preview before saving.

```sh
glx adopt scan
glx adopt prepare
glx adopt prepare --write
glx config validate
glx adopt plan
```

- Select a single project with `glx adopt prepare api` or include providers with `glx adopt prepare web --with-deps`. Use the same selection throughout adoption. Set workspace `depends_on` explicitly across projects.
- Preparation reads live Docker metadata over verified SSH and resolves a local production template. It matches the local directory name to a legacy directory, treating underscores and hyphens alike, or matches the project key to a Compose project. An explicit `adopt.root` takes priority. Resolve ambiguity with `--from api=/opt/legacy-api,web=/opt/legacy-web`. Multiple replicas, missing service definitions and ambiguous volumes require review.
- Template priority is `deploy/offline/docker-compose.yaml`, `compose.production.yaml`, `docker-compose.yaml`, `docker-compose.yml`, `compose.yaml`, then `compose.yml`. Use a reviewed local copy of the actual production definition. Never use an unrelated development stack with matching names. The converter reads YAML without running legacy scripts. Server environment values and container commands stay on the server. Review local templates for embedded secrets before generating or committing files.
- `--write` creates `glx-compose.yaml` and `glx-deploy.yaml` inside each project and updates workspace source mappings when needed. Changes to the workspace reserialize YAML and may remove comments. Existing deployment specs are validated and retained. An unrelated existing output file blocks conversion. Review the generated files, build contexts, required environment keys, health checks, exclusion list and shutdown order. Check that the generated files are included by Git and the deployment snapshot.
- Compose build definitions and application `@VERSION@` placeholders use local builds. Services with their own `deploy/offline/SERVICE.Dockerfile` and image-only services retain their live SHA-256 image IDs. GLX checks the pinned IDs on the target and refuses to substitute a tag. Replace a pin with an explicit build or reviewed image reference to upgrade that service. Pins require the image on the destination and are specific to its platform.
- Preparation supports a single Compose stack per project, short named volume mounts with default local volume settings, relative data binds, inactive profiles, conditional dependencies, private networks and existing named Docker bridges. It converts ordinary project-prefixed named volumes to private data directories. It can leave behind a Redis cache volume when the command explicitly disables both persistence modes. Check that the application can tolerate a cold cache. Unknown volume options, anonymous persistent volumes and complex Compose extensions need a reviewed definition.
- Legacy workloads managed through another supervisor can use the manual workflow below. If you have an existing hand-written GLX spec and explicit source mapping, proceed directly to plan.

### Networks and one-shot jobs

Keep `proxy: {type: none}` when an existing Caddy instance owns TLS and private downloads. Preparation preserves reviewed external network names, bridge isolation and service names. For WhiteLand, the frontend joins `whiteland-api` and `whiteland-web`, the API joins `whiteland-api` and storage joins `whiteland-files`. Leave Caddy outside the source selection. Do not run `compose down` on those shared networks. Test the public login page, API readiness, a signed file download and denial of an unsigned request after switching. GLX does not rewrite Caddy or verify its custom access rules.

A dependency with `condition: service_completed_successfully` marks its provider as a completion job. Use `restart: "no"` or omit restart for that service. Compose controls startup order and waits for successful completion or health as specified. GLX verifies the image and exit code and skips completed jobs during service start and restart. Compose may run these jobs again on a later deployment. Make initialization, migration and bootstrap commands safe to repeat and plan schema recovery separately.

### Automatic cold copy

Apply stages images and checks Compose with the server environment before shutdown. Adoption uses sequential project activation with recreate and reports low available RAM. Free memory can change and services inside one project can still start concurrently. After stopping selected writers, GLX creates `REMOTE/.glx-adoption-backup/` with mode 0700, copies the source .env and docker-compose.yaml when present, and copies each mapped data directory. It populates the new live data from that backup and writes a completion marker. Budget twice the mapped data size plus staging space and overhead. Keep an independent tested backup off the server. The local cold copy contains secrets and excludes unmapped files, external databases and the existing proxy. Manage retention manually.

## WhiteLand example

This illustrates a two-project workspace using an external proxy. Replace **every** example container name with the exact result of scan. Match your own mounted data and include all writers and scheduled jobs. The local offline definitions include API, workers, bot, database, queue, cache, storage and provisioning steps. Include the exited provisioning containers that still mount state and omit the bot when its profile is inactive. Check for additional managed stacks, monitoring, backups and private networking. Prepare equivalent GLX services and reviewed provisioning or migration steps before proceeding. Check the actual server paths, which can differ from this example.

```yaml
version: 1
name: whiteland
server:
  host: server.example.com
  user: deploy
  port: 22
  setup: {log_rotation: false}
proxy: {type: none}
projects:
  api:
    path: ./whiteland_core_api
    remote: /opt/glx-whiteland-api
    adopt:
      root: /opt/whiteland-core-api
      env: true
      containers: [old-worker-1, old-api-1, old-storage-init-1, old-storage-1, old-cache-1, old-queue-1, old-bootstrap-1, old-migrate-1, old-db-1, old-prepare-1]
      data:
        postgres: postgres
        redis-queue: redis-queue
        storage: storage
        state: state
      exclude: [backup-work, backups]
  web:
    path: ./whiteland_frontend_web
    remote: /opt/glx-whiteland-web
    depends_on: [api]
    adopt:
      root: /opt/whiteland-frontend-web
      containers: [old-web-1]
```

- A source root must be a trusted root-owned directory directly under `/opt` or `/srv`. The source `data` parent and imported `.env` must also be root-owned and protected against writes by others. For another layout, stage a reviewed export in a dedicated directory there.
- `env: true` imports the server's existing `.env` into an empty or identical destination. Values stay on the host. A different target file blocks import. Omit this option to use the destination environment or a project `env_file`. Review old URLs, service names, passwords and signing keys before activation. Preserve existing database credentials even when a target specification permits generation.
- `data` maps **destination to source**. For example, `uploads: media` copies `OLD/data/media` to `NEW/data/uploads`. Use `uploads: volume:old_uploads` for a selected container's local Docker volume without driver options. Declare a corresponding production mount such as `./data/uploads:/app/uploads`. GLX checks space, other containers sharing the source, unmapped entries under `OLD/data` and selected volumes. Review all other bind mounts separately. `exclude` leaves entries at the source. Never discard historical backups. Arrange separate retention and new backup jobs.
- Filesystem copies require compatible stopped services. Links, special files and detected nested mounts block copying. Use a database-native export and tested restore for incompatible versions, external databases or complex layouts. Never point two stacks at the same live data. GLX cannot verify application-level consistency.
- List containers in **shutdown order** within a project. Disable any external controllers, timers, scheduled tasks or writers that could recreate them. Projects stop in reverse dependency order. For an external stack, omit `containers` and set `manual: true` after stopping and disabling it yourself. GLX cannot stop or restart those processes. Keep concurrent operators and other deployment tools out of the maintenance window.

## Cutover and recovery

```sh
glx adopt plan web --with-deps
glx adopt apply web --with-deps
glx adopt status web --with-deps
```

For one project use `glx adopt plan api` and `glx adopt apply api`. Omit the project for the entire workspace. Use the same selection throughout recovery. Add `--server-offline` to apply or resume for a preloaded offline server. Plan checks source mappings and prepared directories without writes. Apply repeats the plan, requires typed confirmation, stages the environment and runs the normal deployment preflight, builds and uploads. Only then does it recheck the plan, disable Docker restart policies, stop selected containers by ID, copy data, activate in dependency order and verify each release. An environment or staged image may remain after a preflight failure.

After a successful handover, switch external traffic, verify public routes, workers, persistence and backups. Remove the optional `adopt` blocks and use normal `glx deploy`, `glx status` and [release management](releases.md). Retain the disabled old stack until the recovery window closes. Future GLX rollbacks only cover GLX releases.

Each target records progress in `images/adoption.json`. Group deployment can partially succeed.

- **No journal** indicates shutdown has not started on that target. Inspect any staged environment and rerun plan.
- **stopping** or **recovering** after interruption requires checking the host and running `glx adopt abort` with the original selection before any activation. A caught stop or copy failure attempts to restore the previous restart policies and running containers automatically. **restored** leaves the staged copies in place for inspection. Use fresh destinations for a new attempt.
- **copied** allows `glx adopt resume` after correcting the deployment issue and reviewing any pending release. Resume deploys the current local definitions without copying data again. Before any activation, abort can restore the legacy containers. Evidence of GLX activation or a pending release blocks abort to avoid two active writers. Reconcile any new writes before a manual switch back.
- For a **partial activation** with a completed cold copy, drain traffic and reconcile new writes first. Run `glx adopt rollback` with the original project selection and confirm the hostname. GLX checks container identities and release images, disables restart and stops the new services, archives their active and pending records, and restores legacy restart policies and previously running containers. If interrupted in **rolling-back**, repeat rollback. This action cannot undo external side effects or transfer writes back. Managed GLX proxy routes, missing backup markers and unrecognized containers block this recovery. For a manually stopped supervisor you must restart it yourself.
- **complete** indicates verified GLX releases. Check external traffic separately.
