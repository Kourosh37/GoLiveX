# From a local project to production

The v0.7.0 development build implements [glx analyze](analyze.md) and [glx dockerize](dockerize.md). Commands for v0.8.0 and v0.9.0 are proposals. The [deployment guide](deployment.md) covers current deployment commands.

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

Resume here after v0.7.0. Review the generated .env.example, the analyzer's variable classifications and the existing [environment commands](deployment.md#environment-and-deployment). Keep secret values out of the structured analysis report.

Extend the existing env commands with reviewed import from files such as .env.local and .env.production. Proposed entry points include `glx env import --from .env.production`, `glx env diff` and `glx deploy --env-file .env.production`. Make source selection explicit when several files exist.

Keep the development file intact. Separate public build variables, private build inputs and runtime secrets. Propose changes to loopback addresses, public URLs and debug flags with reasons. Preserve external endpoints and existing server secrets unless the user approves replacement. Generate only declared missing secrets.

`glx check` should summarize production blockers across application startup, Docker, environment, migrations, storage, permissions, routing and host capacity. `glx fix` should preview each safe change before applying it.

## v0.9.0 — Multiple projects on one host

Extend current alphabetical deployments and named selection with `glx scan`, explicit dependency ordering and cycle detection. Plan unique service identities, isolated networks, persistent data and environments, shared Caddy routes and host port allocation. Share databases or caches only by explicit choice.

`glx server capacity` should distinguish measured CPU, memory and disk usage from projected demand. Test a frontend-only update with overlapping internal ports and confirm unrelated containers, routes, data and credentials remain unchanged. Report completed and skipped projects after partial failure.

## Optional analysis extensions

Keep runtime probes opt-in and isolated. An optional AI integration may explain ambiguous findings after local analysis. Require explicit provider selection and review of any data sent externally. Keep the core workflow usable offline.
