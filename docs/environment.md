# Production environments and readiness

With [server profiles](fleet.md), local env commands default to the configured project file or `.env.ENVIRONMENT`. Deploy only imports local values when the project specifies `env_file` or the command supplies `--env-file`.

Use a trusted project with `glx-deploy.yaml` and production Compose. Start with [Docker generation](dockerize.md) if those files are missing. Run `glx check` even before generation to see missing prerequisites.

## Prepare a runtime file

Keep `.env*` out of Git and Docker build contexts. A typical project .gitignore includes these lines.

```gitignore
.env*
!.env.example
```

Check for previously tracked files separately. GoLiveX refuses to write secrets to a tracked or unignored destination in a repository. Protect the checkout with user-only ACLs on Windows.

```sh
glx env import api --from .env.production --dry-run
glx env import api --from .env.production
glx env diff api --from .env.production
glx fix api --env-file .env.golivex --dry-run
glx fix api --env-file .env.golivex
glx env validate api --env-file .env.golivex
glx check api --env-file .env.golivex
```

For import, diff, fix and check, omit `api` in a single-project configuration or in an application directory without a workspace file. With several projects, select one by name. Use `-c path/to/golivex.yaml` for another workspace. Paths to environment files are basenames relative to the selected application. If multiple candidates exist, specify the file. Templates such as `.env.example` and temporary files are excluded.

- Import creates or merges into `.env.golivex`. It keeps development files intact and lists production suggestions without applying them. The destination uses an atomic write and Unix mode 0600. Repeating an import keeps existing nonempty values, including generated credentials. Use `--replace` to approve conflicting local replacements.
- Diff compares with `.env.golivex` by default. It reports names, skipped build inputs, missing keys, differences and destination-only keys. It never writes files.
- Fix can prepare `.env.golivex` directly from another file or update it in place. It previews changes before asking for approval. Use `--yes` for unattended approval or `--dry-run` for a preview. Both flags also work with import.
- Fix recognizes common debug and development flags. It can replace a loopback host in a PostgreSQL, MySQL or Redis connection with a uniquely matching Compose service. Check credentials, database name, TLS and port mapping separately. A single configured root route allows HTTPS suggestions for loopback application URLs. External and ambiguous endpoints stay intact. Review configuration provided directly by Compose because it can override file values.
- Only missing keys listed in `deploy.generate` receive random values. Import can save partial work. Supply remaining `deploy.required` keys before activation. Local validation requires both lists to be populated. Check and deploy can account for generation on the host.

Use a regular UTF-8 file up to 1 MiB, one `KEY=value` assignment per line. Comments and single-line quoted values are supported. Use single quotes for literal dollar signs. Duplicate names, multiline values, shell expressions, symlinks and Docker, Compose or BuildKit control variables are rejected by import. Empty assignments never erase destination values. Comparisons preserve quoting, so different quoting can appear as a change.

Public browser prefixes such as `VITE_` and `NEXT_PUBLIC_`, Dockerfile `ARG` names and recognized BuildKit secret mounts are reported separately and excluded from runtime import. Resolve build/runtime declaration conflicts before proceeding. Supply build inputs separately through a trusted build process. Detection is heuristic. Review every listed runtime key because other nonempty keys are eligible for transfer, including keys outside `deploy.required`. Services receive values through Compose interpolation or `env_file: [.env]`.

## Check readiness

```sh
glx check api --env-file .env.golivex --json
glx check api --remote --env-file .env.golivex
```

Check reports startup, Docker, environment, migrations, storage, permissions, routing and capacity. It returns a nonzero exit code for blockers. JSON contains project, blocker count and findings with area, severity and message. Local checks scan source, validate the deployment snapshot and probe local Docker tools without installing software, starting services or running application scripts. Warnings and unknowns require review. Use `glx dockerize --verify` on a disposable workload for runtime testing.

Only `--remote` requests an SSH readiness inspection. It checks the configured project directory, Docker, existing deployment state and applicable Caddy requirements. It returns populated key names, permissions status, CPU count, available memory and free disk space. Below 256 MiB available RAM or 1 GiB free disk it warns. These measurements do not predict workload demand. Verify backups, write access and migration compatibility separately.

## Deploy with reviewed values

```sh
glx env diff api --from .env.golivex --remote
glx deploy api --env-file .env.golivex --dry-run
glx deploy api --env-file .env.golivex
```

An explicit `--env-file .env.production` also works directly. Deploy applies no suggested rewrites. One file targets one project. Ordinary deployment without this flag retains the [existing server workflow](deployment.md#environment-and-deployment).

Remote diff and file-based deployment read the current server environment into client memory through SSH for comparison. Dry runs send no local values. Server-only keys and conflicting nonempty server values survive by default. To rotate credentials deliberately, review a dry run with `--replace-env` before using that flag on deployment. It authorizes **all** conflicting values in the selected file. `--force` controls service recreation only.

The client sends changed values through SSH stdin only at activation. A changed server environment invalidates the plan. The helper checks the release under lock and restores the previous environment if Compose configuration validation fails. A later migration or health failure can leave the new environment and a pending release. Inspect the host and journal before retrying. Keep separate protected backups of credentials and data.
