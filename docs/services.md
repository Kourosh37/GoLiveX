# Service lifecycle and monitoring

Use these commands against a deployed project from the workspace. Each command selects the project's Compose stack over the same verified SSH connection as deployment.

```sh
glx service status backend
glx service status backend --json
glx service restart backend api --dry-run
glx service restart backend api
glx service stop backend worker
glx service start backend worker
glx logs backend api --tail 200 --follow
glx monitor backend --follow
```

Omit the service name to select the whole stack. Start, stop and restart require approval and recheck container identities before changing the project. They operate on existing containers. Use deploy to create containers or apply image and configuration changes. Check for shared databases and external clients before stopping services. Review status and application health after restarts.

Status includes container state, configured health, restart count and start time. Use `glx service logs` and `glx service monitor` for the same log and resource commands under the service group. The monitor samples CPU, RAM, network and block I/O. Use `--json` on status or monitor for newline-delimited records. For persistent host history, service uptime, scheduled probes and incident notifications, see [monitoring and alerts](monitoring.md).

The default log tail is 100 lines per service. Use Ctrl+C to stop following. Streams have a 24-hour session limit. Application logs can include secrets and personal data. Protect terminal output and redirected files. Multiple replicas of the same Compose service are outside the current scope.
