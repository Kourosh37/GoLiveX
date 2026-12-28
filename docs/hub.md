# GoLiveX Hub

Use an existing [workspace](workspaces.md) with a project and a trusted SSH connection. Set up a [server profile](fleet.md) first. Replace `iran` with its name or omit the flag for the selected profile. The CLI needs local Docker with Compose v2 for deployment. The target needs Ubuntu 22.04 or 24.04, Python 3 and the usual GoLiveX SSH privileges. Review setup prompts before approving changes.

```sh
glx app list
glx app search git
glx app info jitsi
glx app browse --server iran
glx app install forgejo --server iran
glx app install forgejo --name team-git --server iran
glx app install filebrowser --server iran
glx app install jitsi --advertise-ip 192.0.2.10 --server iran
glx app install rocketchat --domain chat.example.org --server iran
glx app installed --server iran
```

The dashboard Actions menu opens the browser. Choose a unique lowercase instance name starting with a letter, up to 48 letters, digits or hyphens. The installer writes generated files below `.golivex/hub`, registers a workspace project and reserves `/opt/glx-INSTANCE` on the target. Each instance has its own data, Compose project, environment and release state. Keep generated files intact. Retry with the same options after correcting a failed prerequisite. Check [recovery](reliability.md) if a release is pending.

## Resource checks

Before asking for the first account, GoLiveX compares the selected app's CPU, available RAM and free disk requirements with the host. The Forgejo estimate includes the optional runner when selected. RAM uses Linux `MemAvailable` and excludes swap.

If CPU or RAM falls short, review the table and type `y` to continue for that app. Press Enter to stop. A busy host can slow down or lose services to the Linux out-of-memory killer. The following commands accept that risk for a single install or every member of a pack.

```sh
glx app install rocketchat --domain chat.example.org --allow-low-resources
glx pack install developer --allow-low-resources
```

The flag does not change the estimates, allocate memory, bypass account prompts, or persist in the workspace. Free disk, supported architecture, and MongoDB's AVX requirement for Rocket.Chat on x86-64 remain mandatory. GLX checks resources again when reserving the server directory. If available resources changed, retry with the same instance name and options.

## First account

First-time installation requires an interactive terminal. Each new instance, including each app in a pack, asks for a username and a hidden password with confirmation. Use 1–32 ASCII letters or digits with optional internal hyphens or underscores. Passwords require at least 12 characters and at most 72 UTF-8 bytes. Updates and reinstalls with retained instance state preserve existing accounts. Use the app's recovery procedure to reset a forgotten password.

GoLiveX sends account data over SSH during activation. File Browser receives a bcrypt hash generated locally. Rocket.Chat receives the password in the temporary web container environment. Operators with Docker access can inspect it during setup. GoLiveX recreates that container without the initial credentials and checks login. New installs keep the chosen password out of the generated project and server `.env`.

To add another Forgejo administrator later, run `glx app admin team-git owner owner@example.org --server iran` in a private terminal and change the temporary password.

## Optional Forgejo Actions runner

During the first `glx app install forgejo` or pack installation, press **Enter** to skip the runner or answer **y** to install it. This choice stays with the instance across updates and reinstalls. Existing instances keep their current setup. The runner adds 1 GiB to the memory check and 4 GiB to the disk check. Plan additional space for workflow images and build artifacts.

Only enable this option for trusted repositories and workflows. The runner serves **all repositories on this Forgejo instance** and controls the host Docker daemon via its socket. A compromised runner could control the host. Job containers share the Forgejo network. They run without privileged mode, host volume permissions or an automatic Docker socket mount. Use a separate machine for untrusted jobs. Review [Forgejo Actions security](https://forgejo.org/docs/latest/admin/actions/security/) before enabling it.

GoLiveX starts the pinned runner 13.3.0, registers it through the [Forgejo CLI](https://forgejo.org/docs/latest/admin/actions/registration/) and checks the connection. The root-only directory `/opt/glx-INSTANCE/.glx-runner` holds the runner token and connection settings. Protect this directory separately when backing up the server. Check `glx app installed` for the selection and the instance administration page for live runner status.

Push this file as `.forgejo/workflows/smoke.yml` to a repository with Actions enabled.

```yaml
name: Smoke
on: [push]
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - run: node --version
```

The runner takes one job at a time. The labels `ubuntu-latest`, `linux`, `docker` and `self-hosted` all select the Debian-based `node:22-bookworm` container. Use a workflow container for other toolchains. The Hub bundle includes the optional runner image. Job images and external actions are separate dependencies. For offline use, preload job images on the server and host required actions locally.

## Network and app requirements

With Caddy, configure DNS for each name under the profile domain or use `--domain`. Without a proxy, Forgejo and File Browser bind the web port to loopback. Forward the displayed port via SSH. Review published SSH and UDP ports in the host firewall.

| App | Pinned release | First use and limits |
|---|---|---|
| [Forgejo](https://forgejo.org/docs/latest/admin/installation/docker/) | 15.0.4 | SQLite. Registration disabled. Enter an email for the first administrator. Git SSH has a separate TCP port. |
| [File Browser](https://filebrowser.org/) | 2.61.2 | Sign in as the administrator chosen during installation. Only data/files maps to /srv. |
| [Jitsi Meet](https://jitsi.github.io/handbook/docs/devops-guide/devops-guide-docker/) | stable-10655 | HTTPS required. Replace the example IP with the reachable media address. Forward the assigned UDP port unchanged. Choose a lowercase moderator username for Prosody. Guests can join. Test two clients across networks. TURN and STUN discovery are absent. |
| [Rocket.Chat](https://docs.rocket.chat/docs/deploy-with-docker-docker-compose) | 9.1.2 | HTTPS required. Enter an email and display name for the administrator. Single MongoDB 8.0.19 replica and private NATS. Check AVX on x86. Complete vendor registration and confirm air-gapped licensing before isolation. |

All ten Hub images have Linux amd64 and arm64 digest records. Runtime integration tests used amd64. A successful health check covers service readiness. It cannot certify media, delivery of email, license activation or external DNS.

## Operations

```sh
glx app installed
glx app import team-git
glx app status team-git
glx app config team-git
glx app logs team-git
glx app backup team-git --dry-run
glx app update team-git
glx app rollback team-git --to RELEASE_ID --dry-run
glx app uninstall team-git
```

Use import on another workstation with the same server profile. Start, stop, restart, backup, restore and rollback forward to the existing project commands. Check [backup requirements](project-backups.md), take an application-consistent backup and rehearse restoration before upgrades. Update uses the embedded release. Rollback cannot undo database migrations. Uninstall removes managed containers and routes after approval and retains data, environment and the reservation. The last workspace registration stays in place. See [server recovery](server-recovery.md) for whole-host backups including the optional runner.

## Disconnected targets

```sh
glx pack list
glx pack prepare emergency --platform linux/amd64
glx pack export emergency --platform linux/amd64 --include-runtime --server iran --dir ./bundle
glx offline install --dir ./bundle --server iran --dry-run
glx offline install --dir ./bundle --server iran
glx setup --offline --server iran
glx app install forgejo --offline --server iran
```

Use the target architecture. Runtime export queries the server and needs a matching Ubuntu container that can run locally. Without that flag export contains app images only. Keep the bundle private. See [offline HTTPS](offline-https.md) for certificates. Packs install sequentially. Review each instance after an interruption. Developer contains Forgejo, office includes File Browser and Rocket.Chat, communication includes Rocket.Chat and Jitsi, and emergency includes all four.

## Updating app definitions

Edit the versioned JSON in cmd/glx/hub. Record provenance, resource estimates, data ownership, health path, generated secret names and service definitions. Check upstream index, platform manifest and config hashes independently. Update internal/acquire/platforms.json. Run Go tests, then pre-load the images and run the Docker tests on a disposable machine.

```sh
GLX_TEST_DOCKER=1 go test ./cmd/glx -run Hub
GLX_TEST_DOCKER=1 GLX_TEST_HUB=1 python3 -B -m unittest discover -s cmd/glx/remote
```
