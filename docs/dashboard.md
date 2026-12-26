# Terminal dashboard

Run `glx dashboard` or `glx tui` in an interactive terminal. Use `glx dashboard --server staging --read-only --interval 10s` for a monitoring session. The active workspace opens first. Valid neighboring profiles are available without changing the saved selection. Reopen after configuration changes.

| Key | Effect |
| --- | --- |
| `[` / `]` | Switch hosts |
| `j` / `k` | Select a project |
| Tab, arrows or 1–7 | Host, services, metrics, logs, releases, alerts and actions |
| Up / Down, Page Up / Page Down | Scroll output or select an action |
| Space / `r` | Pause automatic polling or refresh immediately |
| Enter / `y` | Select an action and confirm a change |
| `q` or Ctrl+C | Exit |

The current tab polls the selected server every five seconds by default. Choose an interval from 2s through 5m. Requests time out after 30 seconds. When a refresh fails, the last successful data remains visible with a warning. Host lists recorded deployment states. Services checks current containers. Metrics shows Docker usage. Logs shows the recent tail with a 128 KiB display buffer. Application logs can include secrets. Releases lists recorded versions. Alerts shows the workspace's stored incidents and last day of transitions. Enable [scheduled monitoring](monitoring.md) separately.

The actions menu offers project deploy, rollback, service start, stop and restart, backup and deployment and rollback previews. Review the selected host and project. A change requires `y`. Other keys cancel. The dashboard suspends while running the normal CLI with the selected workspace. Existing approval and recovery checks still apply. Use the regular CLI for additional flags, custom backup options and host access changes. The read-only mode hides this menu and only requests reports.
