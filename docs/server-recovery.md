# Offline server recovery

`glx server backup` creates one encrypted file for the active GoLiveX deployments on a host. Restore works without the source machine, original workspace, Restic, a package mirror or a public container registry. Keep a compatible glx executable, the passphrase and independent SSH access to the destination.

## Plan a backup

Use a trusted workstation and the profile that owns the server's proxy. Check the printed list of remote directories against `glx app installed` and your workspace. By default the command includes active managed projects discovered on the host. Include a space-separated list of names or `--projects api,worker` to limit the scope. Registered dependencies are included. Import other profiles' projects first if their startup order matters.

```sh
glx server backup --server east --file east.glx --dry-run
read -rs -p 'Archive passphrase ' GLX_BACKUP_PASSWORD
export GLX_BACKUP_PASSWORD
glx server backup --server east --file east.glx
glx server verify --file east.glx
```

Set a unique passphrase of at least 16 characters. Keep it separately. The client uses age passphrase encryption. Verification authenticates the whole file locally and checks package hashes. Rehearse a restore on an isolated host to verify runtime compatibility.

The client normally downloads Ubuntu packages through a temporary Docker container before downtime. It must support the source CPU architecture. To prepare without network access, provide a trusted, complete directory of Ubuntu packages for the same release and architecture. Include docker.io, docker-compose-v2, curl, ca-certificates, containerd, runc and required dependencies. Keep the runner's default job image cached on the source or client when backing up Forgejo Actions.

```sh
glx server backup api worker --server east --packages ./ubuntu-debs --file team.glx
```

The operator confirms the host name. Pause outside writers, jobs and scheduled work before starting. GoLiveX saves active Docker images, stops managed Caddy if configured and stops the selected stacks in reverse dependency order. It copies persistent data, then attempts to restart and check the source before packing and downloading the archive. Other sites on the same proxy are unavailable during this window. Allow space for both staging and the archive on the server. Allow space for a decrypted temporary copy on the workstation during verification and restore. Use encrypted storage for temporary files.

The archive contains the workspace configuration, active Compose files and images, deployment metadata, environments, data directories, exclusive local Docker volumes, Hub identities, runner configuration and the managed Caddy directory including TLS material. Even a subset archive can contain **shared proxy credentials**. Treat the archive as privileged. Only restore trusted files. A restore executes packages and containers with host privileges.

This is application recovery. Keep independent copies of Git sources, SSH credentials, OS and firewall settings, timers, monitoring, historical backups, stopped or uninstalled applications, unrelated host files, external databases and storage. Active image layers are included. Historical releases may need older images to roll back. Shared or custom volumes, unmanaged bind mounts and external Docker networks require separate planning. Container writable layers are transient.

## Restore to a clean host

Prepare Ubuntu 22.04 or 24.04 with the **same release and architecture** as the source, systemd, Python 3, GNU tar, APT and SSH. Use root or noninteractive sudo. Verify the SSH host key independently and establish it in known_hosts. Local connectivity to SSH is required. Leave the project and proxy directories unused. Keep the old host isolated to prevent duplicate workers or conflicting writes.

```sh
glx server restore --file east.glx --host 192.0.2.44 --profile recovered --user deploy --identity ~/.ssh/recovery --dry-run
glx server restore --file east.glx --host 192.0.2.44 --profile recovered --user deploy --identity ~/.ssh/recovery
glx server use recovered
glx server status
unset GLX_BACKUP_PASSWORD
```

Use a new local profile name. The SSH port and username default to those of the source. Supply `--port`, `--user` and `--identity` as appropriate. The original private key is never packaged. The command authenticates the archive before changing the destination. It checks release, CPU, space and path conflicts, then requests the destination hostname as confirmation. It simulates and installs packages using only local files and empty APT sources, enables Docker, loads saved images, restores volumes and starts Compose with pulls and builds disabled. The dry run skips installation and service startup.

Select a single project or group from a larger archive on a **fresh** destination.

```sh
glx server restore api worker --file east.glx --host 192.0.2.45 --profile team
glx server restore jitsi --file east.glx --host meet-gateway.example.org --advertise-ip 192.0.2.46 --profile meetings
```

Jitsi uses the new destination IP unless overridden. Provide the public media IP explicitly for NAT or SSH hostnames. Review application-specific IPs in environment files and load-balancer upstreams manually. Update DNS, firewall rules and client trust after checking health. Valid cached certificates can be reused. New ACME issuance, renewal, external actions, third-party APIs and licensing may still require network access. Reconnect local repositories and manual certificate source paths before future deployments.

Restore refuses to overwrite an existing deployment. If a failure occurs after installation begins, packages, images and partially started stacks may remain. Keep the host isolated, inspect it and retry on a clean destination. The source and encrypted archive remain independent.

## Change a connection or uninstall services

```sh
glx server set-ip 192.0.2.50 --server east --port 2222 --user deploy --dry-run
glx server set-ip 192.0.2.50 --server east --port 2222 --user deploy
glx server set-ip 192.0.2.51 --server east --projects api,worker --profile team
glx project uninstall worker api --server east --dry-run
glx project uninstall worker api --server east
glx project uninstall --all --server east
glx app uninstall team-git --server east
```

`server set-ip` changes the local SSH destination. It does not configure a network interface, migrate data, edit DNS or rewrite application secrets. A subset requires a new profile so the source remains usable. Verify SSH keys for new hosts and review paths to manual certificates in cloned profiles.

Project uninstall requires typed confirmation, checks deployment revisions, removes managed routes and runs Compose down in reverse dependency order. Include dependent projects when removing a provider. The local project, data, environment, volumes and image history remain. Anonymous volumes may require manual remapping. `project remove` only forgets a local entry. `app uninstall` also removes the local Hub registration when another workspace entry remains.
