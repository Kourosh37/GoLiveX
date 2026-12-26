# Database operations

For complete disaster recovery including application files, images and volumes see [project backups](project-backups.md).

Start on a disposable [Compose deployment](deployment.md). The remote helper uses SSH, Python 3 and Docker on the configured host. It runs native tools inside the selected container. No public database port is required. Only run trusted workloads, SQL and backup files. Restoring a dump can execute arbitrary code with the privileges of the database account. See the [PostgreSQL restore guidance](https://www.postgresql.org/docs/current/app-pgrestore.html).

## Select a database

```sh
glx db list
glx db list backend --json
glx db backup backend --database main --dry-run
```

Discovery uses image names in production Compose. The helper resolves the database from an explicit name, a selected URL in the deployed .env, a matching service URL or container defaults. Explicit configuration is recommended for custom images. The URL selects a database name on a managed service. External database connections are outside this release. Connection checks use credentials already available in the container. A missing tool or failed probe can appear as unavailable.

Put this section beside deploy in the project's glx-deploy.yaml. Choose a unique alias per database. Commands require `--database ALIAS` when more than one exists. The remaining examples assume one database.

```yaml
version: 1
deploy:
  compose: compose.yaml
database:
  main:
    engine: postgres
    service: postgres
    url_env: DATABASE_URL
    environment: production
    backup:
      enabled: true
      schedule: "0 3 * * *"
      timezone: Asia/Tehran
      compression: gzip
      encryption: true
      password_env: GLX_BACKUP_PASSWORD
      retention: {daily: 7, weekly: 4, monthly: 12}
      before:
        deploy: true
        migration: true
        restore: true
        destructive_sql: true
    seeds:
      directory: database/seeds
      allow_production: false
    anonymize:
      users.email: email
      users.phone: "null"
      users.token: redact
```

Use a simple database identifier. For SQLite set `path` to an absolute database file inside the container.

## Backup and download

Ignore .golivex/ in the workspace and project before downloading or transferring. Keep private copies outside application build contexts. Store the passphrase in the protected .env of each host that needs to encrypt or decrypt. Use a strong random secret of at least 16 characters, keep a separate recovery copy and install GnuPG on those hosts. A service importing the complete .env can read this secret. Restrict its environment accordingly. Encryption applies to the stored archive. Temporary working files, metadata and retained PostgreSQL databases can contain sensitive data.

```sh
glx db backup backend --download --compress --encrypt
glx db backups backend
glx db backup info backend ID
glx db backup verify backend ID
glx db backup download backend ID --dir /private/offsite
glx db backup delete backend ID --dry-run
```

Each ID contains local date, time to microseconds, UTC offset and a random suffix. Backups live in `<remote>/backups/<alias>/<ID>/`. Downloads default to `.golivex/backups/<project>/<alias>/<ID>/` relative to the current directory. Each directory includes database.dump with optional .gz and .gpg suffixes, metadata.json and SHA256SUMS. Metadata includes engine version, deployment evidence when available, sizes, duration and reason. A verified download compares the streamed SHA-256 against the remote record before publishing the local directory. Checksums cannot establish provenance. Keep independent copies on different storage and test restores regularly.

The CLI reports phases and bytes transferred. It estimates speed and remaining time where byte counts are known. Allow space for raw, compressed and encrypted copies and for database growth on the data volume. The host free-space check is an estimate. Large operations are subject to the 30-minute request timeout. Use the same backup ID to download again into a fresh directory after a failed transfer.

## Restore

```sh
glx db restore backend ID --new-db review_copy --dry-run
glx db restore backend ID --new-db review_copy
glx db restore backend ID --replace --dry-run
glx db restore backend --file /private/backup/database.dump.gz.gpg --replace
```

Choose a new database for a trial restore where supported. Replacement requires `--replace` and typing the requested confirmation, such as `RESTORE backend/production`. New databases and SQL writes also require typed confirmation. No unattended approval flag bypasses these checks. Dry-run inspects the target and metadata. Uploaded files receive full transfer and format checks during application. Preserve the metadata next to a downloaded file so GLX can check its digest, engine and major version. External files without metadata have unknown provenance and version.

Replacement stops the other running Compose services in this project, including unrelated services in the same stack. **Stop external writers and consumers in other projects yourself.** A verified emergency backup must succeed before replacement. The helper restarts previously running services and checks the active release when available. It attempts recovery after failures. An interruption, active connections or a second failure can require manual recovery. Keep the maintenance window open until data, permissions, migration state, application health and client traffic are verified. Restoring a database does not rewind application releases, migration records or the legacy file seed ledger.

| Engine | Tools and limits |
| --- | --- |
| PostgreSQL | pg_dump custom format and pg_restore. Restore into a temporary database before renaming. The previous database remains under glx_previous_ for review and manual cleanup. Object ownership and ACLs are skipped. Restore roles and grants separately. Requires CREATE DATABASE and rename privileges. |
| MySQL and MariaDB | Native dump and client with root credentials. Single-transaction consistency depends on transactional tables and stable schema. Replacement drops and recreates the target directly. Use a trusted single-database dump. |
| SQLite | Python 3 and its [SQLite backup API](https://www.sqlite.org/backup.html) inside a dedicated maintenance service with a shared file. Integrity checks also use host SQLite. Stop all file writers. |
| Redis | redis-cli RDB snapshot of the entire instance. Requires redis-check-rdb. Replacement requires AOF disabled and /data/dump.rdb. The container is stopped and restarted. |
| MongoDB | mongosh, mongodump and mongorestore. Same-name single database archive. Replacement drops the target. Verify namespaces and use an isolated test instance first. |
| SQL Server | sqlcmd, a writable /var/opt/mssql/data and SA credentials. Native .bak with VERIFYONLY. Restore requires compatible file paths and exclusive access. |

Only PostgreSQL, MySQL and MariaDB support `--new-db` and schema-only transfers. PostgreSQL, SQLite and Redis have local Docker integration coverage. The remaining adapters require live validation before production use.

## SQL and seeds

```sh
glx db sql backend --query "SELECT COUNT(*) FROM users"
glx db sql backend --file ./maintenance.sql --dry-run
glx db sql backend --file ./maintenance.sql --transaction
glx db seed backend --list
glx db seed backend demo
```

Use UTF-8 SQL up to 8 MiB. Inline queries are visible in shell history. Protect query output and logs. Review the script itself. Keyword warnings cannot predict affected rows or guarantee safety. The CLI wraps simple PostgreSQL SELECT queries in a read-only transaction. Other operations request typed approval and an emergency backup. Explicit transaction wrapping is PostgreSQL-only. Client directives and backslashes are restricted. SQL and seeds require a relational database. Seed files live under the configured directory and use a .sql suffix. Production is the default environment and blocks seeds unless explicitly enabled. Successful content hashes are recorded per database. Make seeds idempotent because database commits and file journal updates are separate operations.

## Managed PostgreSQL datasets and resets

From v1.3.0 you can keep paired SQL scripts under version control. Define them in glx-deploy.yaml. Paths are relative to the project root. With datasets configured, only the listed names can be applied. Without datasets, directory discovery and the original file ledger continue to work.

```yaml
database:
  main:
    engine: postgres
    service: db
    environment: production
    seeds:
      allow_production: false
      datasets:
        demo:
          apply: database/seeds/demo.sql
          clear: database/cleanup/clear-demo.sql
          parameters: {app.currency: CURRENCY}
    reset:
      script: database/maintenance/reset-db.sql
      factory: database/maintenance/factory.sql
      parameters: {app.admin: BOOTSTRAP_LOGIN}
      stop_services: [api, worker]
      clear_redis: [queue, cache]
      redis_password_file: /run/secrets/redis_password
```

Omit optional fields that do not apply. Start on a disposable test stack with environment set to test. Production blocks managed apply, clear, refresh and reset with a seed unless allow_production is true. **Plain and factory resets are separately enabled by their SQL paths**, including in production. Omit reset entirely to disable them. Use a single database alias for each target.

```sh
glx db seed api --list
glx db seed status api
glx db seed api demo --dry-run
glx db seed api demo
glx db seed clear api demo --dry-run
glx db seed refresh api demo --dry-run
glx db reset api --dry-run
glx db reset api --seed demo --dry-run
glx db reset api --factory --dry-run
```

Append `--database main` if needed. Review the host, database, SQL files, hashes and maintenance window. Dry-run checks configuration and connectivity without executing the scripts. Remove `--dry-run` and type the displayed confirmation to proceed. Stop external writers first. Each mutation requires a verified PostgreSQL backup. Use `glx db backup download api ID` to keep a separate copy.

- Apply should record the primary keys and original values of inserted fixtures in project tables. Clear must check ownership, edits and new references, raise an error on conflicts and delete only unchanged fixtures. GLX cannot infer ownership from arbitrary SQL. Refresh runs clear and apply in one transaction. Both scripts must match the recorded fingerprint. To change versions, clear with the old pair before applying the new one.
- Reset runs the project's reset script. Write assertions in SQL for required invariants, such as exactly one retained administrator. The script must remove all managed fixtures and their application tracking rows. With `--seed`, GLX applies the selected dataset in the same transaction. Factory runs its own distinct script without normal reset parameters. It cannot be combined with a seed. GLX never generates a schema wipe.
- Parameters map custom PostgreSQL settings to simple values from the deployed .env. Read them with `current_setting('app.admin')`. Use non-secret values of 1–128 ASCII letters, digits or `_.@-`. Database logging may record SQL. Dataset parameters apply to both scripts. Use separate setting names for reset and dataset values.
- Scripts run as trusted SQL through PL/pgSQL EXECUTE inside one transaction. A single outer BEGIN and COMMIT pair is accepted. Avoid transaction control, psql commands, nontransactional operations and external side effects. Keep each script within 8 MiB. The database user needs permission to create the reserved glx_maintenance schema. Leave it intact.
- Status shows the recorded dataset state and last 20 events, including emergency backup IDs. The events table rolls back and restores with PostgreSQL. Manual SQL and older seeds have no managed ownership record. Review existing data before switching to managed datasets. File ledger entries are shown separately and cannot authorize managed cleanup.

Only reset and factory use stop_services and clear_redis. GLX stops listed running services before backup and checks them after restarting. Use clear_redis only for dedicated disposable instances. It runs **FLUSHDB SYNC on database 0** after SQL commit. Redis data is outside the PostgreSQL backup. The optional password path is inside each Redis container. Otherwise the command uses REDIS_PASSWORD_FILE, REDIS_PASSWORD or existing redis-cli authentication.

If the commit outcome is uncertain with Redis configured, or flushing fails, GLX leaves writers stopped. Inspect seed status and the database, verify Redis state and complete any required cleanup before restarting previously active services with `glx service start api SERVICE`. Check `glx service status api` and application traffic. Use the verified backup ID for recovery if needed.

## Local transfer

```sh
glx db pull backend --new-db local_review --anonymize
glx db pull backend --new-db empty_review --schema-only
glx db push backend --new-db staging_review
```

Both sides need a running Compose service and compatible engine versions. The local helper requires Linux, Python 3 and a trusted local Docker context. It uses the project Compose file and current Compose project selection. Check the target before confirming. Transfer creates a source backup and verified download, then restores the selected destination. A cancelled restore leaves these copies available. Use `--replace` only after reviewing the destination.

Anonymization is opt-in for PostgreSQL pulls. GLX restores a temporary server database, masks configured public schema columns and exports the copy before download. Modes include email, hash (random UUID), redact and null. Review constraints, triggers, unrelated tables, large objects and free-text data. Unlisted fields are unchanged. Test rules before handling real personal data.

## Automatic backups

```sh
glx db schedule enable backend --dry-run
glx db schedule enable backend
glx db schedule status backend
glx db schedule disable backend
```

The scheduler accepts a daily minute and hour with three wildcards and an IANA timezone. Enabling installs a private helper in the remote project and a persistent systemd timer. It runs while the workstation is offline. Re-enable after changing configuration or upgrading the CLI. Check systemd logs for failures. Retention keeps the union of daily, weekly and monthly representatives after a successful scheduled run. Zero across all periods disables pruning. Manual and emergency backups are excluded.

Enabled pre-deploy and pre-migration rules run under the deployment lock against the existing database before environment updates. First deployment has no managed database to back up. A required migration backup blocks migration when its database is unavailable. Native pre-migration backup can satisfy `deploy.migrations.backup: required`. If a custom backup command is also configured it runs too. Emergency backups before replacement and potential SQL writes are always enforced.
