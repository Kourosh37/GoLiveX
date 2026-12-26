# Security checks and server hardening

Start on a disposable Ubuntu host. Review all affected applications and administrators. Keep an independent provider console and an existing admin session open throughout access changes. Confirm that you can restore access through that console before making changes. These operations affect the whole host, including other [profiles](fleet.md) pointing to it.

## Audit before changing anything

```sh
glx security audit --local
glx security audit --remote --server staging
glx security audit --all --json
glx security audit --server staging --strict
glx server security --server staging
```

By default the audit checks the local workspace and selected server. Use `--all` for registered profiles. The report lists a level, target, check and recommendation. Errors produce a failing exit status. With `--strict`, warnings also fail. Findings include paths, service and environment key names. Keep these operational details private. Values, Docker inspection payloads and private key contents are omitted.

The local audit reviews deployment files, analyzer warnings, Git exclusions and permissions. It checks project-root runtime env files, .key files, id_rsa and id_ed25519, and configured SSH identities and manual TLS keys. Keep secret files outside Git with owner-only access. Review Windows ACLs separately. Key-name checks for inline credentials are heuristic. Review build arguments, commands, history and images for secrets too. Rotate credentials if exposed.

The remote audit checks SSH defaults, UFW status, project ownership, file modes, Docker Compose ownership and container settings. It flags root or unspecified users, extra capabilities, privileged mode, shared host namespaces, sensitive mounts, writable filesystems, unconfined profiles, missing process limits and non-loopback ports. The existing `glx server security` command gives additional read-only details on listeners, UFW rules and cached APT updates.

## Opt in to deployment checks

Use the following top-level settings in a workspace or profile after correcting the findings. Both options default to false.

```yaml
security:
  protect_secrets: true
  require_isolation: true
```

The first option blocks deployment on local private file findings and recognized inline Compose credentials. Put runtime values in a protected [environment file](environment.md). The second requires each service to declare a non-root user, a read-only root filesystem, a process limit, dropped capabilities and no privilege escalation. Deployment, group preflight and promotion check these settings. Run the separate audit to review existing remote state.

Example service for an application with a compatible image and writable data directory follows.

```yaml
services:
  app:
    image: example/app:1.0
    user: "10001:10001"
    read_only: true
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    pids_limit: 128
    env_file: [.env]
    volumes: ["./data/app:/app/data"]
```

Test real startup, migrations and backup commands with the selected UID and limits. Check ownership of mounted directories. Review image-specific requirements before enabling enforcement across a workspace. The supported [Compose service settings](https://docs.docker.com/reference/compose-file/services/) intentionally exclude adding capabilities, privileged mode and unconfined security options.

## Repair remote env permissions

```sh
glx security permissions --server staging --dry-run
glx security permissions --server staging
```

After typed confirmation, GLX checks the approved file identities again and sets existing root-owned regular .env files in the selected workspace to 0600. It refuses symbolic links, hard links and untrusted parent directories. The command keeps file contents intact. Changing permissions changes the timestamp used to detect deployment drift. Review `glx deploy --dry-run` before reconciling affected releases. Repairs run separately per project. Earlier changes can persist if a later file changes. GLX never restores previously loose permissions automatically.

## Change SSH defaults

```sh
glx security ssh --server staging --dry-run
glx security ssh --server staging
```

Use a non-root administrator with verified public-key access and noninteractive sudo. GLX uses independent OpenSSH sessions and the configured SSH port must be a server listener. The helper requires an active ssh.service, an existing sshd_config.d directory, Python 3 and systemd-run. It checks the current defaults and refuses a custom multi-factor AuthenticationMethods policy. Review all Include and Match blocks before proceeding, especially on hosts with per-user requirements.

GLX adds `/etc/ssh/sshd_config.d/00-golivex.conf`, checks syntax with `sshd -t`, verifies global defaults with `sshd -T` and reloads the SSH service. The drop-in requires public keys and disables root, password and keyboard-interactive login by default. Existing keys and user accounts stay in place. A conflicting drop-in blocks the change. Review [Ubuntu OpenSSH guidance](https://documentation.ubuntu.com/server/how-to/security/openssh-server/) and [OpenSSH authentication methods](https://man.openbsd.org/sshd_config#AuthenticationMethods).

## Manage inbound TCP rules

Inspect current UFW and provider firewall rules first. GLX expects UFW installed with the default inbound policy set to DROP. For an inactive UFW, supply the real administrative source CIDR as seen by the host. The address below is reserved for documentation. Replace it before previewing. Account for VPNs, NAT and alternate administration paths.

```sh
glx security firewall --server staging --ssh-from 192.0.2.10/32 --dry-run
```

GLX plans an inbound SSH allow rule for that source and enables UFW. On an already active firewall omit `--ssh-from`. GLX leaves current SSH rules in place. Caddy workspaces request public TCP ports 80 and 443. Only add other public TCP ports when necessary.

```sh
glx security firewall --server staging --allow-tcp 8443 --dry-run
```

Review the ports and remove `--dry-run` to request confirmation. GLX checks for common conflicting restrictions. It does not reset existing rules. Pre-existing broad grants, custom chains, rule ordering and outside firewalls still require review. Read [Ubuntu firewall configuration](https://documentation.ubuntu.com/server/how-to/security/firewalls/). [Docker-published ports can bypass UFW](https://docs.docker.com/engine/network/packet-filtering-firewalls/#docker-and-ufw). Keep internal services on private networks or loopback. Inspect exposure separately.

## Verification and recovery

SSH and firewall changes require typed confirmation, including rollback. GLX rechecks the plan and arms a transient 180-second systemd timer before writing access policy. A fresh public-key connection must confirm the same change and administrator access within 150 seconds. Without confirmation, the timer attempts to restore the previous policy. A successful confirmation disarms the restore by clearing its pending record. The scheduled job then cleans up its temporary script. Verify other required login paths independently.

```sh
glx security status --server staging
glx security rollback ssh --server staging --dry-run
glx security rollback firewall --server staging --dry-run
```

GLX retains one previous policy per scope in root-only files under `/var/lib/golivex/security`. SSH recovery covers the managed drop-in. UFW recovery covers ufw.conf, user.rules, user6.rules and activation state. A successful manual rollback consumes that scope's saved copy. A changed policy blocks manual rollback. Restoring previous settings may re-enable old login methods or disable UFW if it was previously inactive.

Keep the machine running during verification. A reboot can interrupt a transient timer. Avoid editing policy concurrently. If the connection fails or the pending state persists, use the independent console to inspect the `glx-guard-*` timer and service journal, SSH configuration, firewall state and pending record. Resolve the incident before retrying. Never rely on the same SSH path as the only recovery mechanism.
