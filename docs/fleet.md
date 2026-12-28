# Multiple servers and environments

For a single encrypted archive with Ubuntu runtime packages, selective offline recovery and SSH address changes, see [server recovery](server-recovery.md).

Start in a trusted [workspace](workspaces.md) with a validated `golivex.yaml`. The examples assume it contains an application called `api`. Prepare SSH host keys and noninteractive sudo on disposable hosts before deployment. Ignore `.golivex/`, private SSH keys, certificates, `.env` and `.env.*` in Git. Check for already tracked secrets separately. Treat profile files and the saved target as trusted local configuration.

## Register and select hosts

```sh
glx server add staging --host stage.example.org --domain stage.example.org
glx server add east --host east.example.org --environment production --domain api.example.org --env-file api=.env.production
glx server add west --host west.example.org --environment production --domain api.example.org --env-file api=.env.production
glx server list
glx server edit east
glx server use staging
glx server current
glx config show
glx config show --server east
glx server use default
```

Each registration writes a complete, independent version 1 YAML file under `.golivex/servers/NAME.yaml`. The original file is called `default`. Later changes to it do not propagate. Review the copied projects, remote directories, credentials, explicit project domains, routes and TLS mode before setup. A domain override changes the proxy default only. Without a host override, registration inherits the source SSH endpoint. A profile pointing to the same host and remote directory controls the same deployment.

Use `--from path/to/workspace.yaml` to import another workspace including its configured env filenames. Cloning the default workspace clears automatic env filenames. Project paths and relative SSH identities are rebased. Override SSH settings with `--user`, `--port` and `--identity`. Manual TLS paths are prefixed with `certs/NAME/` relative to the profile directory. Supply the certificate files separately and run [certificate validation](offline-https.md).

The selected alias is saved in `.golivex/servers/current`. For one command choose one of `--server NAME`, `--env GROUP` or `-c FILE` to override it. Environment names default to the alias. A group must match exactly one registered host for single-target commands. Group deployment and overview use named profiles only. Use `glx server remove NAME` to delete a local profile after switching away and removing references. Remote resources and local keys stay in place.

## Prepare and compare environments

```sh
glx setup --env staging --dry-run
glx setup --server east --dry-run
glx check api --server east --remote
glx server compare staging east api
glx server compare staging east api --remote
glx deploy api --env staging --env-file .env.staging --dry-run
glx deploy api --server east --dry-run
```

Run setup on every new host after reviewing the plan. Local env commands use the project's `env_file`, then `.env.ENVIRONMENT`, then `.env` for ungrouped workspaces. Profiles sharing an environment and project path share that local fallback file. Set distinct filenames for different credentials. Review imports write `.env.golivex.ENVIRONMENT` for grouped profiles. Local comparison flags added, removed and changed keys without printing values. Remote comparison uses key names, release and image IDs. It cannot detect different values under identical keys.

Deploy and promotion use the destination's remote environment by default. To merge local runtime keys automatically, configure `env_file` on that project. A single-project `--env-file` takes precedence. Review [conflicts and replacement](environment.md) first. A deployment to an environment named `production` requires typing the displayed host confirmation.

## Deploy a group

```sh
glx server overview --json
glx server status --all
glx monitor --all --follow
glx server capacity --server east --plan
glx deploy api --targets east,west --dry-run
glx deploy api --targets @production --parallel-hosts 2 --auto-rollback
```

Overview collects CPU, available memory, disk and running container counts over SSH. A failed host appears alongside the others. Follow mode polls every three seconds after each scan. Plan capacity individually using the budgets in each profile.

Omit the project to deploy every project in each selected workspace. The client preflights each host before asking for the displayed confirmation. Repeated SSH endpoints and dependency cycles fail planning. Use distinct real endpoints since DNS aliases can hide duplicates. Hosts recheck configuration, captured source, layout, environment patch and remote revision before deployment. Shared local image preparation is serialized. Host and project concurrency are controlled independently by `--parallel-hosts` and `--parallel` (1–16). Use `--json` for a host summary. Run local CI separately and use `--require-ci` when needed. Group deployment rejects shared env overrides and replacement.

Use `depends_on` for local ordering and `requires` for remote dependencies. For example, edit a consumer profile as follows.

```yaml
projects:
  api:
    path: ../../backend
    remote: /opt/api
    env_file: .env.production
    requires: [storage/database]
```

Register the storage host and its database project first. GLX verifies the provider over SSH. Include both profiles in a whole-workspace batch to deploy the provider first. A failed provider skips dependent hosts. Independent hosts may succeed. Recovery is per project and host. Check [release history and rollback](releases.md) on each affected server before retrying. Configure private connectivity, access control and application credentials separately.

## Promote verified images

```sh
glx promote api staging east --dry-run
glx promote api staging east --auto-rollback
glx server compare staging east api --remote
```

Keep the local checkout at the exact source snapshot deployed to staging. Both profiles must contain the same project and compatible service names and platform. GLX checks the active release, running services, configured checks and routes, then displays pinned image IDs. After confirmation it reuses destination images and relays missing images over SSH through the client's chunk cache. It rechecks the source before activation. The destination uses its own routes, TLS, environment and storage. Configured migrations can still change its database. Back up before changing schemas. Keep secrets and environment-specific build inputs out of images. Use [migration](project-backups.md) to move persistent state.

## Optional Caddy backend failover

Add a route under the profile's project. The local service is the first backend. Supply up to 32 additional HTTP backends reachable from Caddy on a trusted network.

```yaml
routes:
  - domain: api.example.org
    service: app
    port: 8080
    path: /
    upstreams: ["10.0.0.12:8080"]
    balance: first
    health_path: /ready
```

Choose `first` for ordered fallback, `least_conn` for the fewest active requests or the default `round_robin`. The generated [Caddy reverse proxy](https://caddyserver.com/docs/caddyfile/directives/reverse_proxy) probes the configured path (default `/`) every ten seconds with a three-second timeout. Test backend loss and recovery before routing traffic. Avoid loops through another public proxy. A peer can answer a routed probe, so configure service checks too. Plan separate ingress redundancy, DNS, storage replication and session handling. A single Caddy host remains a single point of failure.
