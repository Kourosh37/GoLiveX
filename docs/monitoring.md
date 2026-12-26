# Monitoring, uptime and incident alerts

Use `glx monitor PROJECT` for live container statistics. The `glx observe` commands record and query workspace history on a selected Linux host. They require the same verified SSH and sudo access as [deployment](deployment.md), Python 3 with sqlite3, Linux procfs and Docker. Periodic collection uses systemd. The client can disconnect after installation.

## Try a single sample

```sh
glx server current
glx observe collect --server staging
glx observe history --server staging --since 6h --limit 20
glx observe uptime --server staging --since 168h
glx observe alerts --server staging --json
glx observe status --all
```

Omit `--server` to use the current workspace or use `--env` for a single-host environment. Collection writes to the remote history, evaluates rules and retries queued deliveries when the selected workspace has a configured webhook. For temporary monitoring, `glx observe watch` repeats collection after one minute until interrupted. Avoid running watch alongside an installed timer because every collection counts toward alert thresholds.

All commands except enable and disable support `--all` and `--json`. A fleet query uses up to six concurrent SSH sessions. Unreachable hosts appear as errors alongside successful results. Watch retries failed hosts on its next iteration. JSON output contains one array per invocation or watch iteration. Review individual server errors and alert states separately. A successful query may report unhealthy checks.

## Set thresholds

Add this optional top-level section to the selected workspace YAML. Set thresholds separately for each [server profile](fleet.md). The example assumes a project called `api` and a database alias called `primary`.

```yaml
monitoring:
  interval_seconds: 60
  retention_days: 30
  cpu_percent: 90
  ram_percent: 90
  disk_percent: 90
  certificate_days: 21
  failures: 2
  backup_hours:
    api: 30
    api/primary: 26
```

The example shows the defaults except for `backup_hours`, which is empty by default. Omit backup entries for projects without a backup policy. Use `glx config validate` after editing. Zero in a numeric threshold field selects the default. Allowed ranges are 30–86400 seconds, 1–365 retention or certificate days, 1–100 percent, 1–100 successive failures and 1–8760 backup hours.

- CPU is a short sample from /proc/stat. RAM uses available memory. Disk usage is measured on the root filesystem. JSON includes available RAM and free disk bytes. RX and TX are cumulative bytes across non-loopback interfaces. Virtual interfaces can double count traffic and counters can reset.
- Each project needs an active GoLiveX deployment. GLX checks the managed Compose identity, image ID, running state and available Docker health status. Restart counts appear in JSON. Define [HTTP checks](deployment.md) to detect application failures inside running containers.
- HTTP checks contact the container directly. Route probes use loopback with the configured Caddy host and TLS name. They accept 2xx or 3xx. HTTPS checks validate the certificate, track remaining days and compare the leaf for manual TLS. Internal and offline certificates use their configured trust roots. A peer can serve a load-balanced route while a local service is down.
- GLX checks installed project and database backup timer state and the last systemd service result. Configure age rules too, so missing schedules and overdue backups are detected. A project rule checks the newest local Restic snapshot file timestamp. A database rule checks full, unmasked local backup metadata and matching file size. Missing or unreadable evidence triggers an alert. Age checks cannot prove recoverability or check an external replica. Rehearse [restores](project-backups.md) separately.

## Enable scheduled checks

```sh
glx observe enable --server staging --dry-run
glx observe enable --server staging
glx observe status --server staging
glx observe disable --server staging --dry-run
```

Review the host, project list, thresholds, interval and notification setting. Type the displayed confirmation to apply. GLX installs a root-owned Python collector, private settings and a systemd oneshot service and timer. The timer starts after about five seconds. The configured interval runs from the end of one collection to the next start. A run is limited to 120 seconds. Check status and the system journal when a workspace has many slow probes. Status reports the timer name, latest sample, stale data, configuration drift, webhook presence and queue length.

The workspace name and environment determine the monitoring ID on each host. Profiles with identical names and environments on the same host share storage. Keep these fields stable. Disable the old timer before renaming. After editing project membership or policy, run enable again to refresh the settings and collector. Re-enable after upgrading GLX to update installed code. Manual collection refuses conflicting saved settings.

History lives in `/var/lib/golivex/observe/ID/history.sqlite`. A successful collection prunes samples and transition records older than the retention window. Open incidents remain until cleared. SQLite may reuse freed space without shrinking the file. Disable removes the timer, service, collector and webhook settings and retains the database.

## Notifications

Without a webhook, alerts remain on the host. For delivery, provide a trusted HTTPS receiver reachable from the monitored server. A private endpoint works on a disconnected network with a trusted CA. In Bash, enter the URL without putting it into shell history.

```bash
read -rsp 'HTTPS webhook URL ' GLX_ALERT_WEBHOOK
export GLX_ALERT_WEBHOOK
glx observe enable --server staging --webhook --dry-run
glx observe enable --server staging --webhook
unset GLX_ALERT_WEBHOOK
```

The URL travels over SSH after approval and is saved in root-only settings on the target. Avoid credential-bearing user info. Protect endpoint tokens and use a receiver authorized to see workspace, host, project and route identifiers. Enabling without `--webhook` removes the previous endpoint. Changing or removing it cancels pending deliveries to that receiver.

A rule starts pending. After the configured consecutive failures it emits one firing event. A healthy sample clears the incident and emits one resolved event. Delivery uses an HTTPS JSON POST with up to 100 queued transitions per sample. For example, a disk incident can produce this payload.

```json
{"workspace":"shop@stage.example.org/staging","events":[{"at":1798289700,"name":"disk","state":"firing","detail":"93.1% used"}]}
```

Respond with HTTP 2xx. Redirects and errors leave events queued until another collection or retention expiry. Receivers should tolerate duplicates after interrupted acknowledgements. Inspect `glx observe alerts --since 48h` for current incidents and recent transitions. History and alert queries default to 100 recent records over 24 hours. Use up to 1000 records and a lookback of 8760 hours.

Uptime is the fraction of successful recorded probes per check. Missing samples are unknown. This collector cannot report total host loss while the machine is down or verify public DNS and external reachability. Use an independent external probe when those failures must trigger immediate notifications.
