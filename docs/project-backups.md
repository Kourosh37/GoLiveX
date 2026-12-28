# Encrypted project backups and migration

For a single encrypted archive with Ubuntu runtime packages, selective offline recovery and SSH address changes, see [server recovery](server-recovery.md).

Use `glx backup` for a deployed project and [glx db backup](databases.md) for a single logical database dump. Practice on a disposable deployment before scheduling production downtime.

## Requirements

- Prepare each Linux host with `glx setup`, a working Docker Engine, recent Compose v2 and Restic 0.18 or newer on the server PATH. Install Restic separately on each host, including offline targets. The client uses the existing verified SSH connection. No storage daemon is required.
- Use the workspace and glx-deploy.yaml corresponding to the running deployment. Resolve pending migrations, start all project services and verify the database aliases, tools and persistent mounts first.
- Set a strong, independently stored `GLX_BACKUP_PASSWORD` in the local CLI environment. The minimum length is 16 characters. Keep an offline recovery copy separate from both servers. Losing this password can prevent recovery. Use the same password for a project's local and external repositories.
- Reserve a maintenance window. Stop external writers and consumers in other projects before the snapshot. Take extra care with shared databases. Keep enough free space for the staged data, native dumps, uncompressed image export, encrypted repository and any standalone copy. Restore also needs temporary extraction space and space for previous files.

Example for Bash, with the passphrase omitted from shell history.

```sh
read -rs -p 'Backup passphrase ' GLX_BACKUP_PASSWORD
export GLX_BACKUP_PASSWORD
glx backup backend --dry-run
glx backup backend --download
glx backup backend --incremental
glx backup --all --incremental
glx backup list
glx backup verify backend SNAPSHOT_ID
glx backup download backend SNAPSHOT_ID --dir /private/offsite
```

Replace SNAPSHOT_ID with an unambiguous prefix of at least eight hexadecimal digits or the full ID. The CLI asks for approval before taking a project offline. The project lock serializes changes. With --all the CLI processes projects in dependency order. Each project has a separate recovery point. Keep writes paused across the entire operation for interdependent projects.

## Contents and integrity

The encrypted Restic repository lives under `<remote>/.glx-snapshots/repo`. Each snapshot includes the deployed Compose definition, .env, data/ (including uploads), local volume contents, release metadata and migration history, active image IDs and image archives, logical database dumps and active manual TLS material. Managed Caddy routes, port bindings and network definitions come from the release. Custom Caddy sites, unrelated certificates, the Caddy internal root, automatic ACME state, historical image layers, previous backup archives, server accounts and local Git sources are outside this snapshot. Keep workspace configuration and source control independently.

The helper saves images and stops application writers before running native database exports. It stops the stack while copying files and volumes, then starts and checks the original services before encrypting staged data. A full restore uses the cold storage copy for the live database. Logical dumps are available separately. Confirm database files live on persistent storage. Files in container writable layers are excluded. Supported storage consists of project bind mounts below data/ and exclusive local Docker volumes. Shared, remote and custom volume drivers require separate recovery procedures.

All snapshots use encrypted deduplicated storage. The incremental option selects the latest parent and allows Restic to reuse unchanged content. Both modes stage the complete project and need downtime. Temporary staging, restored files and retained previous files are sensitive plaintext protected by host filesystem permissions. Use encrypted disks where needed. A scheduled helper also needs access to its password.

Verification checks repository data, restores to an isolated directory and validates the manifest and database checksums. Rehearse a real restoration to test service compatibility. Download creates an independent encrypted single-snapshot repository in a .glx archive, verifies its SHA-256 during transfer and refuses to overwrite an existing file. Download defaults to .golivex/snapshots in the current directory. Existing exports remain usable after `glx backup delete backend SNAPSHOT_ID` removes the selected local snapshot and prunes unused data.

## Restore and disaster recovery

Use a trusted archive. Its Compose file, images and application data will run on the target. An uploaded file is hashed locally during planning and verified and decrypted on the server only after confirmation.

```sh
glx restore backend SNAPSHOT_ID --replace --dry-run
glx restore backend SNAPSHOT_ID --replace
glx restore backend --file /private/offsite/backend-ID.glx --offline
glx restore backend SNAPSHOT_ID --only data --replace
glx restore backend SNAPSHOT_ID --only env --replace
glx restore backend SNAPSHOT_ID --only images
glx restore backend SNAPSHOT_ID --only databases
```

A fresh destination needs an empty managed directory with data/ and images/ from setup. Use the original project alias, /opt path and CPU architecture. An existing deployment requires --replace for a full, data or environment switch. Partial data and environment restores require matching Compose content. A full replacement also requires the same set of service names. Prepare an empty target when the topology has changed. Check shared networks and deploy providers before consumers.

The CLI requires typed confirmation. Image-only recovery imports Docker images. Database-only recovery places plaintext dumps in the protected [database backup store](databases.md) for review and a separate explicit `glx db restore`. Data-only replaces all persistent project files including physical database contents and local volumes.

A full switch retains previous files under a private .glx-old-* directory. It checks container health and configured routes, then attempts to restore the previous stack on failure. If interrupted, inspect the protected journal and containers before running the following.

```sh
glx restore backend --abort --dry-run
glx restore backend --abort
```

Keep previous files and the journal until services, data, routes, permissions and client access are verified. An abort may need manual intervention if a previous image, volume or network is no longer available. Review disk usage and securely retire retained files after acceptance. Imported Docker images and newly installed certificate versions can remain after a failed switch.

## Move between hosts

```sh
glx setup -c destination.yaml --dry-run
glx migrate backend --to destination.yaml --dry-run
glx migrate backend --to destination.yaml --offline
glx migrate --all --to new-server
```

A short target name resolves through the [server profile directory](fleet.md) at `.golivex/servers/NAME.yaml`. For example, preview a transfer with `glx migrate backend --server old-server --to new-server --dry-run`. Prepare and verify the destination before applying. GLX creates a source snapshot and relays the encrypted archive over two SSH connections through the client without saving a workstation copy. Both hosts need to be reachable from the client. The servers need no direct connection to each other. With disconnected networks, download the .glx file and carry it to the destination instead.

Offline restoration imports images without registry pulls and rejects automatic TLS routes. Prepare the destination proxy and use manual, internal or HTTP routes. A conflicting manual certificate requires explicit reconciliation. Internal CA trust must be configured for the destination. Applications may still attempt network access. The source remains running and DNS is unchanged. Prevent duplicate workers or writes, check data and client routing, then cut traffic over deliberately. A failed multi-project move leaves already completed projects in place.

## External storage and scheduling

For S3 or MinIO, use a trusted HTTPS endpoint and a bucket with scoped credentials. Set AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY and optionally AWS_DEFAULT_REGION in the workstation environment. The CLI forwards credentials to the server through SSH input. It appends the project name to the repository prefix. Initialize each destination once. See [Restic repository preparation](https://restic.readthedocs.io/en/stable/030_preparing_a_new_repo.html).

```sh
repo=s3:https://storage.example.com/backups/production
glx backup init backend --repository "$repo"
glx backup backend --repository "$repo"
glx backup copy backend SNAPSHOT_ID --repository "$repo"
glx backup list backend --repository "$repo"
glx backup verify backend EXTERNAL_ID --repository "$repo"
glx backup fetch backend EXTERNAL_ID --repository "$repo"
glx restore backend EXTERNAL_ID --repository "$repo" --replace
```

Use the ID shown for each repository. Keep independent retention and deletion controls on external storage. A failed external copy can leave a valid source snapshot. Check the source list before retrying.

```sh
glx backup schedule enable backend --at 03:00 --timezone Asia/Tehran --keep 7
glx backup schedule status backend
glx backup schedule disable backend
unset GLX_BACKUP_PASSWORD
```

The systemd timer schedules daily downtime. Missed runs do not trigger surprise downtime on boot. Enabling stores the passphrase and optional external credentials in a root-only file under the project on the server. Re-enable after changing database configuration, credentials or the CLI helper. Review systemd logs for failures. The default retention keeps seven scheduled snapshots. A keep count of zero disables expiry. Manual snapshots are excluded from scheduled pruning. Disabling removes the timer, helper and stored credentials while preserving snapshots.
