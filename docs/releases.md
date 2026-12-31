# Incremental deployment and recovery

```sh
glx diff api --env-file .env.production
glx deploy api --resume --auto-rollback --env-file .env.production
glx releases api --limit 10
glx release info api RELEASE_ID
glx rollback api --to RELEASE_ID --dry-run
```

Diff compares captured file checksums, topology, migrations and runtime key names without printing values. Image layer comparisons and compressed estimates depend on cached images and manifests. Unknown sizes require a build or export. Use `--json` for structured output. For deployment automation pair it with `--require-ci` when a current CI result is available.

## Transfer

Exact image IDs already present skip transfer. GoLiveX splits Docker save output at OCI blobs, Docker layer archives and large archive members, then into chunks up to 4 MiB before compression. The client sends missing or damaged compressed chunks over SSH, retries interrupted batches and shows transfer progress and speed on an interactive terminal. The upload counter shows compressed bytes sent against the missing bytes for that image. Successful progress bars remain at 100% in the terminal. Offline bundle uploads and backup restores also show sent and total bytes. Small chunks share a bounded SSH batch. The transfer helper is compressed separately. The server verifies the reassembled archive and loaded image identity. Reuse depends on matching GoLiveX chunks. Arbitrary layers in the Docker store cannot supply missing archive bytes.

Update downloads, verified package downloads and backup downloads show received and total bytes. A question mark means the source has not provided the length. The final counter uses the measured size. Docker pull counters add up the compressed layers for which Docker reports byte counts. The total can grow as new layers start. Cached or very small layers may have no counters. If the Docker CLI cannot provide interactive output, GoLiveX keeps the stage indicator.

Rerun the same deployment with `--resume` to reuse a verified local archive manifest for the same immutable image ID. Resolve any pending activation first. Schedule cleanup away from transfers.

```sh
glx cache status
glx cache status --remote
glx cache clean --older-than 7 --dry-run
glx cache clean --remote --older-than 7 --dry-run
glx releases prune api --keep 5 --dry-run
```

Chunk caches live in the user cache under golivex/chunks-v1 and in /var/cache/golivex/chunks-v1 on the server. Treat them as private image content. Release pruning removes project release files and protects the active and previous releases. Resolve pending work before pruning. These commands leave Docker images and persistent volumes intact.

## Activation and rollback

The default strategy is `recreate`. For independent stateless routed services with HTTP checks, use `--strategy blue-green` for a parallel stack or `--strategy rolling` for one service at a time. Both need extra capacity and a healthy compatible deployment. First activation starts normally. Published ports, mounts, shared networks, dependencies and migrations preclude staged switching. Traffic moves through temporary aliases while canonical containers are replaced. Test long-lived connections and tolerate possible interruption.

Each project's images directory holds active.json, pending.json during activation and release directories containing Compose, manifest and release metadata. History records the source fingerprint, available Git commit, image IDs, activation duration, transferred bytes and health. A commit alone cannot identify uncommitted changes.

Use `glx rollback api` for the previous release or select an ID. Check the preview before applying. Restore needs retained images, compatible storage, ports, routes, environment and schema. Older records without compatibility evidence can be ineligible. Environment values and persistent data are never restored from history. Automatic rollback after failed health checks uses the same safeguards and still returns a deployment error.

After interruption inspect `glx recovery status api` and actual containers, routes and database state. Preview `glx recovery resume api --dry-run` to finish activation without repeating migrations or `glx recovery abort api --dry-run` to restore the previous healthy version. Omit dry-run after review. An uncertain migration, an interrupted traffic switch or changed environment may require manual reconciliation. Preserve the journal and backups until verified.

## Migrations

Add a migrations block under deploy in glx-deploy.yaml. Supply your own tested scripts in the image.

```yaml
deploy:
  migrations:
    service: api
    command: ./bin/migrate
    paths: [migrations]
    backup: required
    backup_command: ./bin/backup
    rollback: ./bin/migrate-down
    backward_compatible: false
```

An enabled [native pre-migration backup](databases.md) can also satisfy the required backup policy. If both are configured, both must succeed.

Custom commands run via the service shell before activation. Write backups to durable mounted storage or a trusted external destination. Verify restore independently. A failed backup stops migration and restores the original environment file. A successful exit cannot prove backup integrity.

The migration ledger fingerprints configuration and captured files under paths, or all captured files if omitted. Include every migration input. Previously applied fingerprints are skipped even with `--force`. Keep scripts idempotent and safe alongside existing writers. Set backward_compatible only when the old application can use the migrated database.

For a schema reversal, verify the backup and review `glx rollback api --migration-rollback --dry-run`. Only the immediate previous release and matching recorded rollback command qualify. Applying requires separate interactive approval even with `--yes`. Automatic rollback never executes a database reversal.

## Automatic cleanup

From v1.10.0, a successful deployment or recovery resume runs server cleanup after health verification and activation. The project keeps the active release and its immediate predecessor for rollback. Older managed release directories are removed, so export any history you need before upgrading. Directories with unexpected files are left alone. Failed deployments and pending activation do not trigger cleanup.

GLX tracks which compressed chunks belong to each image. Chunks shared by retained images stay reusable regardless of age. Other projects' journals and pending images also protect their content. Transfers reserve their image for 24 hours across SSH connections. Unindexed legacy chunks age out after seven days, so the first few deployments after an upgrade may transfer more data. A deployment that skips image transfer cannot reconstruct a missing index.

Only matching obsolete `glx-runtime:<digest>` tags are removed, without force. Docker may keep shared layers and images with other references. Cleanup leaves databases, volumes, backups, secrets, certificates, migration ledgers and local build caches alone. A busy cache or failed cleanup does not undo a verified release. The next successful deployment retries housekeeping.
