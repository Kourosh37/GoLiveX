# Multiple projects on one host

For projects on different hosts, use [server profiles and remote dependencies](fleet.md). Each profile has its own workspace, routes and SSH settings.

Start with a workspace configuration from `glx init`. Put [deployment files](deployment.md) in each application directory. Keep [production secrets](environment.md) separate for every project.

## Discover and register projects

```sh
glx scan ~/Projects --recursive
glx scan ~/Projects --json
glx project add ./shop/backend --name api
glx project add ./shop/frontend --name web
glx project depend web api
glx project list
glx project info web
glx config validate
```

Scan uses the bounded, offline [analyzer](analyze.md). It groups manifests, container files, frameworks, workers, schedules and dependency signals by application root. The JSON report includes environment key names and source evidence. A matching dependency and directory name suggests a possible relationship. Confirm it using `project depend`. Scan never registers a project, runs project code or contacts a host.

Project and domain commands rewrite the local YAML atomically. Formatting and comments can change. New entries use a path relative to the workspace file and a remote directory under /opt. Use `project undepend web api` to remove an explicit dependency. Run `project remove web` to forget an entry locally. The workspace must retain at least one project and all referenced projects. Removing an entry leaves files, containers, routes, data and credentials in place. Remove unwanted routes and deploy the owner before forgetting it.

## Example workspace

```yaml
version: 1
name: shop
server: {host: server.example.org, user: deploy, port: 22}
proxy: {type: caddy, domain: shop.example.org, https: auto}
projects:
  api:
    path: ./shop/backend
    remote: /opt/api
    domain: api.example.org
    memory_mib: 768
    disk_mib: 2048
    cpus: 0.75
  web:
    path: ./shop/frontend
    remote: /opt/web
    depends_on: [api]
    domain: shop.example.org
```

Run `glx setup --dry-run` and review `glx setup` after adding directories. The project domain supplies the default hostname for deployment routes. With no deployment routes it creates a root route when checks identify a single upstream. For multiple upstreams use explicit routes. Each remote directory determines a stable Compose identity, default network, data directory and environment. Keep the remote path stable across local renames.

## Inspect the server and plan capacity

```sh
glx server scan
glx server capacity --plan
glx server capacity --plan --json
glx check --remote
glx deploy --dry-run
```

Server scan uses the configured SSH host and the ephemeral deployment helper. Review container names, status, Compose membership, possible proxies, networks, volumes, listeners and reserved ports. A matching workspace release and Compose working directory identify managed containers. Other workloads remain unmanaged. The inventory never returns container environment values. Proxy detection by name is advisory. Without Docker, scan reports host metrics and listeners.

Capacity separates the measured CPU sample, available RAM, swap and filesystem space from projected demand. Docker reports aggregate storage and current container usage. Project budgets are estimates. Defaults are 0.25 CPUs and 512 MiB disk per service, with 128 MiB memory for lightweight cache or proxy images, 512 MiB for common databases, 2048 MiB for Elasticsearch and 256 MiB otherwise. Override budgets after measuring your application. Full workspace estimates may count running workloads twice. Actual staging checks use measured archives before upload. For enforced per-service limits use Compose fields such as `cpus: 0.5` and `mem_limit: 512m`.

Check without a project covers the entire workspace. JSON is an array for multiple projects. Use a named project with `--env-file`. A dry run shows dependencies, private storage, published ports, routes, network changes, available disk and estimates. Review unknown image sizes separately.

## Ports and routing

Two applications may both listen on port 3000 inside their own networks. Omit `ports` when Caddy is the only public entrypoint. To request local host access use a service definition like this one.

```yaml
services:
  app:
    image: nginx:1.28.3-alpine
    ports: ["auto:80", "127.0.0.1:19000:9000/udp"]
```

Bare target ports and `auto:target` use loopback and an available port from 10000 through 29999. The deployment planner reserves fixed and previous assignments first. The server rechecks ownership at activation and journals successful assignments. TCP and UDP have separate pools. Conflicts are conservative across interfaces. Choose one mapping per target and protocol. Explicit `host:target` follows Compose and publishes on all IPv4 interfaces. Use `127.0.0.1:host:target` for local access. Known data service images and common database ports cannot be published publicly. Review custom images yourself. GoLiveX accepts individual IPv4 loopback or wildcard mappings.

```sh
glx domain list
glx domain add api shop.example.org --path /api --service app --port 8080
glx domain add web www.example.org
glx domain check
glx domain remove www.example.org
glx deploy web --dry-run
```

Domain commands edit desired routes for the next deployment. After the first edit, the project's `routes` list in the workspace overrides deployment routes, including an empty list. Remove the override to inherit them again. Domain check compares DNS to the SSH host and flags mismatches for review, including CDNs. Caddy uses a shared edge network with project-specific upstream aliases. Routed containers can communicate over that network. Keep private services off it. Paths retain their prefix. Concurrent proxy updates serialize under a host lock. Caddy validation, reload and HTTPS verification restore the prior file on failure.

## Share a service explicitly

This example adds a dedicated internal Docker network between a provider service and one client. Both projects need their own deployment files.

```yaml
projects:
  storage:
    path: ./storage
    remote: /opt/storage
    shares:
      - service: postgres
        consumer: api
        client: app
        alias: shop-store
        credential: SHOP_DB_PASSWORD
        account: shop_api
        database: shop_db
        grant: /opt/access/grant
        revoke: /opt/access/revoke
  api:
    path: ./api
    remote: /opt/api
```

The consumer must declare the credential key in `deploy.required` or `deploy.generate`. Supply it through the consumer's protected environment and reference it in the client service. Set the client host to the alias. The provider owns persistent storage and must authorize a dedicated account for each client. GoLiveX manages connectivity and dependency order. Account and database provisioning use explicit provider-specific hooks. Without hooks, provision access separately. Use the same network pattern for MySQL, MariaDB, MongoDB, Redis, RabbitMQ, Elasticsearch or MinIO. Check service-specific authentication and backups. Removing a share requires redeploying both projects and revoking the service account.

### Optional account management

Use trusted executables supplied by the provider image. The example paths are placeholders. Review them before approval. The provider script owns service-specific account creation, database ownership and least-privilege grants. Make the scripts idempotent and avoid logging credentials. A grant receives the account and database as positional arguments and a plain password line on stdin. A revoke receives the same arguments and empty stdin. GoLiveX suppresses script output and treats a nonzero exit as a failure. The scripts execute with the provider container's privileges.

```sh
glx deploy storage
glx project grant api shop-store --dry-run
glx project grant api shop-store
glx deploy api
# Before removing a share
glx project revoke api shop-store
```

The consumer directory must exist. The helper locks both projects, verifies the active provider and passes credentials entirely on the host. A missing declared generated credential is saved before the grant and retained for retries. Use plain unquoted credentials with letters, digits or `_./+@%=-`. Revocation leaves credentials and persistent data intact for explicit cleanup. An interrupted or failed hook may have changed access. Verify the provider before retrying.

## Deploy and recover

```sh
glx deploy web --with-deps --dry-run
glx deploy web --with-deps
glx deploy --parallel 3
glx deploy web
```

The default deploy covers all projects. The graph rejects unknown dependencies and cycles. A named deploy verifies existing prerequisites without redeploying them. Add `--with-deps` to include transitive prerequisites. The environment file option applies to a single selected target. Provision other environments independently. The planner finishes inspections, CI gates and packaging before activation. A preparation failure leaves all projects unactivated.

Independent uploads and activations can run concurrently with `--parallel` from 1 to 16. The default is serial. Publishing ports requires a host lock during activation. Health checks gate dependents. An activation failure skips downstream projects, lets independent branches finish and exits nonzero with a summary. Previously verified projects stay live. Review pending journals and database state before retrying. There is no workspace-wide rollback.
