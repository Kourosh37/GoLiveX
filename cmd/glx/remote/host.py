"""Ephemeral Ubuntu host operations. Invoked with python3 -I - via OpenSSH."""
import base64
import fcntl
import json
import os
import platform
import shutil
import stat
import subprocess
import sys
import tempfile
import time
from pathlib import Path

CADDY = Path("/opt/caddy")
COMPOSE = CADDY / "docker-compose.yaml"
SITE = CADDY / "Caddyfile"
ENGINE = Path("/etc/docker/daemon.json")
SWAP = Path("/glx.swap")
NETWORK = "glx-proxy"
IMAGE = "caddy:2-alpine"
MARK = "# Managed by GoLiveX"
STACK = f"""{MARK}
services:
  caddy:
    image: {IMAGE}
    restart: unless-stopped
    ports:
      - "80:80"
      - "443:443"
      - "443:443/udp"
    volumes:
      - ./Caddyfile:/etc/caddy/Caddyfile:ro
      - ./data/certs:/data
      - ./certificates:/certificates:ro
      - ./data/config:/config
    networks: [edge]
networks:
  edge:
    external: true
    name: {NETWORK}
"""


def require(ok, message):
    if not ok:
        raise ValueError(message)


def run(*args, optional=False, timeout=30):
    try:
        p = subprocess.run(args, stdin=subprocess.DEVNULL, capture_output=True,
                           text=True, errors="replace", timeout=timeout)
    except FileNotFoundError:
        if optional:
            return ""
        raise
    if p.returncode:
        if optional:
            return ""
        detail = (p.stderr or p.stdout).strip()[-700:]
        raise ValueError(f"{args[0]} failed ({p.returncode}) {detail}")
    return p.stdout.strip()


def stats():
    mem = {}
    for line in Path("/proc/meminfo").read_text().splitlines():
        key, value, *_ = line.split()
        mem[key[:-1]] = int(value) * 1024
    disk = shutil.disk_usage("/")
    return (mem["MemTotal"], mem["MemAvailable"], mem["SwapTotal"],
            mem["SwapFree"], disk.total, disk.free)


def overview():
    system = platform.freedesktop_os_release()["PRETTY_NAME"]
    ram, _, swap, _, _, free = stats()
    return (f"{system} · {platform.machine()} · {os.cpu_count()} CPUs · "
            f"{ram/2**30:.1f} GiB RAM · {swap/2**30:.1f} GiB swap · "
            f"{free/2**30:.1f} GiB free on /")


def cpu():
    v = [int(x) for x in Path("/proc/stat").read_text().splitlines()[0].split()[1:9]]
    return sum(v), v[3] + v[4]


def status():
    print(overview())
    first, idle = cpu()
    time.sleep(.4)
    last, now = cpu()
    ram, available, swap, unused, disk, free = stats()
    for name, total, left in (("CPU", last-first, now-idle), ("RAM", ram, available),
                              ("Disk", disk, free), ("Swap", swap, unused)):
        if not total:
            print(f"{name:6} unavailable")
            continue
        pct = round(100 * (total-left) / total)
        bars = round(pct / 5)
        print(f"{name:6} {'━'*bars}{'·'*(20-bars)} {pct:3}%")
    print(run("uptime", "-p"))
    print("Docker", run("systemctl", "is-active", "docker", optional=True) or "inactive")
    print(run("docker", "compose", "version", optional=True) or "Compose unavailable")
    print(run("docker", "ps", "-a", "--format", "table {{.Names}}\t{{.Status}}",
              optional=True) or "Container status unavailable")


def audit(r):
    checks = [
        ("Firewall · review inbound rules", ["ufw", "status", "verbose"]),
        ("Listeners · restrict public ports", ["ss", "-lntu"]),
        ("Docker · review published ports separately", ["docker", "ps", "--format",
                                                        "{{.Names}} {{.Ports}}"]),
    ]
    for title, args in checks:
        print(title, run(*args, optional=True) or "unknown or unavailable", sep="\n")
    ssh = run("sshd", "-T", optional=True)
    print("SSH defaults · review root and password login")
    print("\n".join(x for x in ssh.splitlines() if x.startswith(
        ("permitrootlogin ", "passwordauthentication ", "kbdinteractiveauthentication ")))
        or "unknown")
    updates = run("apt-get", "-s", "upgrade", optional=True)
    count = sum(x.startswith("Inst ") and "security" in x.lower() for x in updates.splitlines())
    print("Security updates (cached APT metadata only) ·", count if updates else "unknown")
    if count:
        print("Review pending security updates before deployment.")
    if "permitrootlogin yes" in ssh or "passwordauthentication yes" in ssh:
        print("Review SSH login policy after verifying a second key-based admin session.")
    for path in [ENGINE, SITE, COMPOSE] + [Path(d)/".env" for d in r["Dirs"]]:
        if path.is_symlink() or path.parent.is_symlink():
            print("Review symlink", path)
        elif path.exists():
            mode = stat.S_IMODE(path.stat().st_mode)
            warn = mode & (0o077 if path.name == ".env" else 0o022)
            print(f"{path} · {mode:04o}", "restrict access" if warn else "OK")


def trusted(path, directory=False):
    require(not path.is_symlink(), f"Refusing symlink {path}")
    if path.exists():
        info = path.stat()
        require(info.st_uid == 0 and not info.st_mode & 0o022 and
                (path.is_dir() if directory else path.is_file()),
                f"Expected root-owned, non-writable by others: {path}")


def write(path, text, mode=0o600):
    trusted(path)
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False, mode="w") as f:
        try:
            f.write(text)
            f.flush()
            os.fchmod(f.fileno(), mode)
            os.fsync(f.fileno())
            os.replace(f.name, path)
        finally:
            Path(f.name).unlink(missing_ok=True)


def rotation():
    trusted(ENGINE.parent, True)
    trusted(ENGINE)
    data = json.loads(ENGINE.read_text()) if ENGINE.exists() else {}
    if data.get("log-driver", "json-file") != "json-file":
        return None
    opts = data.setdefault("log-opts", {})
    if "max-size" in opts and "max-file" in opts:
        return None
    opts.setdefault("max-size", "10m")
    opts.setdefault("max-file", "3")
    return json.dumps(data, indent=2) + "\n"


def configure_logs():
    text = rotation()
    if not text:
        return
    ENGINE.parent.mkdir(exist_ok=True)
    old = ENGINE.read_text() if ENGINE.exists() else None
    mode = stat.S_IMODE(ENGINE.stat().st_mode) if ENGINE.exists() else 0o600
    with tempfile.NamedTemporaryFile(dir=ENGINE.parent, mode="w") as f:
        f.write(text)
        f.flush()
        run("dockerd", "--validate", "--config-file", f.name)
    write(ENGINE, text, mode)
    try:
        run("systemctl", "restart", "docker", timeout=120)
        run("docker", "info", "--format", "{{.ServerVersion}}")
    except Exception:
        if old is None:
            ENGINE.unlink()
        else:
            write(ENGINE, old, mode)
        run("systemctl", "restart", "docker", timeout=120)
        raise


def add_swap():
    require(shutil.disk_usage("/").free > 4*2**30, "Need over 4 GiB free to create swap")
    with SWAP.open("xb") as f:
        os.fchmod(f.fileno(), 0o600)
    active = False
    try:
        run("dd", "if=/dev/zero", f"of={SWAP}", "bs=1M", "count=2048", timeout=240)
        run("mkswap", str(SWAP))
        run("swapon", str(SWAP))
        active = True
        with open("/etc/fstab", "a") as f:
            f.write(f"\n{SWAP} none swap sw 0 0\n")
    except Exception:
        if active:
            run("swapoff", str(SWAP))
        SWAP.unlink()
        raise


def container(running=True):
    ids = run("docker", "ps", *([] if running else ["-a"]),
              "--filter", "label=com.docker.compose.project.working_dir=/opt/caddy",
              "--filter", "label=com.docker.compose.service=caddy", "-q")
    require(len(ids.splitlines()) <= 1, "Ambiguous Caddy service")
    return ids


def proxy(action):
    cid = container(False)
    require(cid, "No /opt/caddy Compose service named caddy")
    if action == "proxy status":
        print(run("docker", "inspect", "-f", "{{.Name}} {{.State.Status}} {{.Config.Image}}", cid))
    elif action == "proxy logs":
        logs = subprocess.run(["docker", "logs", "--tail", "100", cid],
                              stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                              stderr=subprocess.STDOUT, text=True, errors="replace",
                              check=True, timeout=30)
        print("".join(x for x in logs.stdout if x.isprintable() or x in "\n\t"))
    else:
        for verb in (["validate", "reload"] if action == "proxy reload" else ["validate"]):
            run("docker", "exec", cid, "caddy", verb, "--config",
                "/etc/caddy/Caddyfile", "--adapter", "caddyfile")
            print("✓ Caddy", verb)


def start_proxy(offline=False, sources=()):
    require(COMPOSE.read_text() in (STACK, STACK.replace("      - ./certificates:/certificates:ro\n", "")), "Caddy Compose file changed")
    trusted(CADDY / ".env")
    if not offline and sources and not run("docker", "image", "inspect", "-f", "{{.Id}}", IMAGE, optional=True):
        for ref in sources:
            try:
                run("docker", "pull", ref, timeout=120)
            except (ValueError, subprocess.TimeoutExpired):
                continue
            run("docker", "tag", ref, IMAGE)
            break
        else:
            raise ValueError("No verified Caddy image available")
    run("docker", "compose", "--project-directory", str(CADDY), "-f", str(COMPOSE),
        "up", "-d", "--pull", "never" if offline else "missing", timeout=360)
    proxy("proxy validate")


def packages(names, mirrors):
    # Finish downloads before dpkg. Never retry a partially applied installation.
    flags = ["-o", "Acquire::Retries=1", "-o", "Acquire::https::Timeout=15",
             "-o", "Acquire::http::Timeout=15"]
    install = ["install", "-y", "--no-remove", *names]
    def fetch(options):
        run("apt-get", *options, "-o", "APT::Update::Error-Mode=any", "update", timeout=300)
        run("apt-get", *options, "--download-only", *install, timeout=600)

    with tempfile.TemporaryDirectory() as tmp:
        try:
            fetch(flags)
        except (ValueError, subprocess.TimeoutExpired):
            release = platform.freedesktop_os_release()
            suite = release.get("VERSION_CODENAME")
            if release["ID"] != "ubuntu" or suite not in ("jammy", "noble") or platform.machine() != "x86_64":
                raise
            source = Path(tmp)/"ubuntu.list"
            flags += ["-o", "Dir::Etc::sourcelist=" + str(source), "-o", "Dir::Etc::sourceparts=-",
                      "-o", "APT::Get::List-Cleanup=0"]
            for base in mirrors:
                source.write_text("".join(
                    "deb [signed-by=/usr/share/keyrings/ubuntu-archive-keyring.gpg] "
                    + base + " " + suite + suffix +
                    " main restricted universe multiverse\n" for suffix in ("", "-updates", "-security")))
                try:
                    fetch(flags)
                    break
                except (ValueError, subprocess.TimeoutExpired):
                    continue
            else:
                raise
        run("apt-get", *flags, "--no-download", *install, timeout=600)


def network_exists():
    if NETWORK not in run("docker", "network", "ls", "--format", "{{.Name}}").splitlines():
        return False
    require(run("docker", "network", "inspect", "-f", "{{.Driver}}", NETWORK) == "bridge",
            "glx-proxy exists but is not a bridge")
    return True


def inspect(r):
    osinfo = platform.freedesktop_os_release()
    require(osinfo["ID"] == "ubuntu" and osinfo["VERSION_ID"] in ("22.04", "24.04")
            and platform.machine() in ("x86_64", "aarch64"),
            "Setup supports Ubuntu 22.04/24.04 on AMD64 and ARM64")
    steps = {}

    def add(title, fn, *args, **kwargs):
        steps[title] = lambda: fn(*args, **kwargs)

    def directory(d):
        trusted(d, True)
        if not d.exists():
            add(f"Create {d} (0750)", d.mkdir, mode=0o750)

    zone = r["Timezone"]
    require((Path("/usr/share/zoneinfo") / zone).is_file(), "Unknown server timezone")
    if run("timedatectl", "show", "-p", "Timezone", "--value") != zone:
        add("Set timezone " + zone, run, "timedatectl", "set-timezone", zone)
    if run("timedatectl", "show", "-p", "NTP", "--value") != "yes":
        if run("timedatectl", "show", "-p", "CanNTP", "--value") == "no":
            add("Install systemd-timesyncd via APT", packages, ["systemd-timesyncd"], r.get("UbuntuMirrors", []))
        add("Enable NTP", run, "timedatectl", "set-ntp", "true")
    ram, _, swap, *_ = stats()
    if r["Swap"] == "auto" and ram < 4*2**30 and not swap:
        require(shutil.disk_usage("/").free > 4*2**30, "Low disk space. Review swap or set swap: off")
        require(not SWAP.exists() and not SWAP.is_symlink() and
                str(SWAP) not in Path("/etc/fstab").read_text(),
                "Existing glx.swap is inactive. Review /etc/fstab before retrying")
        add("Create and persist 2 GiB swap", add_swap)

    installed = shutil.which("docker")
    if r.get("Offline"):
        require(r["Domain"] == "" or r.get("HTTPS") != "auto", "Offline setup needs manual, internal or off HTTPS")
        require(installed and run("docker", "compose", "version", optional=True), "Run glx offline install with Docker and Compose first")
        require(not any("via APT" in title for title in steps), "Missing time synchronization packages for offline setup")
    compose = installed and run("docker", "compose", "version", optional=True)
    ready = installed and run("systemctl", "is-active", "docker", optional=True) == "active"
    if not installed or not compose or not ready:
        require(r["Docker"], "Docker and Compose must already be running with setup.docker=false")
    if not installed:
        add("Install docker.io and docker-compose-v2 via APT", packages,
            ["docker.io", "docker-compose-v2"], r.get("UbuntuMirrors", []))
    elif not compose:
        ce = run("dpkg-query", "-W", "-f=${Status}", "docker-ce", optional=True)
        pkg = "docker-compose-plugin" if "install ok installed" in ce else "docker-compose-v2"
        add("Install " + pkg + " via APT", packages, [pkg], r.get("UbuntuMirrors", []))
    if r["Docker"] and (not ready or run("systemctl", "is-enabled", "docker", optional=True) != "enabled"):
        add("Enable and start Docker", run, "systemctl", "enable", "--now", "docker", timeout=120)
    if r["Docker"] and r["Rotation"] and rotation():
        add("Set log rotation defaults and restart Docker (may interrupt containers)", configure_logs)
    if r.get("Offline") and r["Domain"]:
        require(ready and run("docker", "image", "inspect", IMAGE, "--format", "{{.Id}}", optional=True),
                "Load caddy:2-alpine first with glx offline install")
    if ready:
        run("docker", "info", "--format", "{{.ServerVersion}}")
    if not ready or not network_exists():
        add("Ensure shared bridge " + NETWORK, ensure_network)

    trusted(Path("/opt"), True)
    for name in r["Dirs"]:
        d = Path(name)
        directory(d)
        for sub in ("images", "data"):
            child = d/sub
            require(not child.is_symlink(), f"Refusing symlink {child}")
            if not child.exists():
                directory(child)
            else:
                require(child.is_dir(), f"Expected directory {child}")
        env = d/".env"
        require(not env.is_symlink() and (not env.exists() or env.is_file()), f"Invalid {env}")
        if not env.exists():
            add(f"Create empty {env} (0600)", env.touch, mode=0o600, exist_ok=False)

    if r["Domain"]:
        directory(CADDY)
        for sub in ("images", "data", "data/certs", "data/config", "certificates"):
            directory(CADDY/sub)
        trusted(COMPOSE)
        trusted(SITE)
        domain = r["Domain"]
        site = f'{MARK}\n{domain} {{\n    respond "Service unavailable" 503\n}}\n'
        mode = r.get("HTTPS") or "auto"
        if mode != "auto":
            site = MARK + "\n:80 {\n    respond \"Service unavailable\" 503\n}\n"
        legacy = STACK.replace("      - ./certificates:/certificates:ro\n", "")
        upgrade = COMPOSE.exists() and COMPOSE.read_text() == legacy and mode == "manual"
        if COMPOSE.exists() and COMPOSE.read_text() not in (STACK, legacy):
            require(ready and container(), "Existing Caddy stack is unmanaged and not running. Start it manually")
            print("Keeping existing Caddy stack unchanged", file=sys.stderr)
        else:
            if SITE.exists():
                require(SITE.read_text() == site or COMPOSE.exists(),
                        "Existing Caddyfile found without managed Compose. Review manually")
                if SITE.read_text() != site:
                    print("Keeping existing Caddyfile. Verify the configured domain manually", file=sys.stderr)
            else:
                add("Create HTTPS placeholder for " + domain, write, SITE, site)
            if not COMPOSE.exists():
                add("Create standalone Caddy Compose file", write, COMPOSE, STACK)
            if upgrade:
                add("Mount read-only TLS directory and recreate managed Caddy", write, COMPOSE, STACK)
                add("Restart Caddy with certificate mount", start_proxy, True)
            elif ready and container():
                require(SITE.exists() and COMPOSE.exists(), "Running Caddy is missing its host files")
            else:
                if not ready or not container(False):
                    busy = run("ss", "-H", "-lntu", "sport = :80 or sport = :443")
                    require(not busy, "Caddy needs ports 80/443. Review existing listeners first")
                add("Start Caddy on 80/443 (pull image if missing, request TLS)" if mode == "auto"
                    else "Start Caddy with cached image on 80/443", start_proxy, mode != "auto" or r.get("Offline", False), r.get("CaddySources", []))
    return steps


def ensure_network():
    if not network_exists():
        run("docker", "network", "create", "--driver", "bridge", NETWORK)


def setup(r):
    if r["Action"] == "setup":
        print(json.dumps(dict(System=overview(), Steps=list(inspect(r)))))
        return
    with open("/run/golivex-setup.lock", "a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        steps = inspect(r)
        require(list(steps) == r["Approved"], "Plan changed. Run setup again")
        for i, (name, apply) in enumerate(steps.items(), 1):
            print(f"[{i}/{len(steps)}] {name}", flush=True)
            started = time.monotonic()
            apply()
            print(f"  ✓ {time.monotonic() - started:.1f}s", flush=True)
        pending = inspect(r)
        require(not pending, "Pending changes: " + ", ".join(pending))
        print("✓ Server ready")


def main(encoded):
    os.environ.update(LC_ALL="C.UTF-8", DEBIAN_FRONTEND="noninteractive",
                      PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
    for key in ("DOCKER_HOST", "DOCKER_CONTEXT", "COMPOSE_FILE", "COMPOSE_PROJECT_NAME"):
        os.environ.pop(key, None)
    os.environ["DOCKER_HOST"] = "unix:///var/run/docker.sock"
    os.chdir("/")
    r = json.loads(base64.b64decode(encoded))
    action = r["Action"]
    try:
        if action in ("apply", "setup"):
            setup(r)
        elif action == "info":
            print(overview())
            print(run("uptime", "-p"))
            print("Kernel", platform.release())
        elif action == "status":
            status()
        elif action == "security":
            audit(r)
        elif action.startswith("proxy "):
            proxy(action)
    except (ValueError, OSError, subprocess.SubprocessError) as err:
        sys.exit(f"GoLiveX · {err}")
