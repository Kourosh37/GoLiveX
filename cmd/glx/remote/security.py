"""Defensive checks and guarded Ubuntu access-policy changes."""

if __name__ != "__main__":
    from deploy import (
        Path,
        json,
        os,
        re,
        secrets,
        time,
        subprocess,
        docker,
        digest,
        read,
        write,
        trusted,
        check,
        lock,
        Failure,
    )

import ipaddress
import stat
import shutil

SEC_DIR = Path("/var/lib/golivex/security")
SEC_SSH = Path("/etc/ssh/sshd_config.d/00-golivex.conf")
SEC_UFW = Path("/etc/ufw")
SEC_DEFAULT = Path("/etc/default/ufw")
SEC_CONTENT = """# Managed by GoLiveX
PubkeyAuthentication yes
AuthenticationMethods publickey
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitRootLogin no
"""


def sec_run(*args, optional=False):
    try:
        p = subprocess.run(
            args,
            stdin=subprocess.DEVNULL,
            capture_output=True,
            text=True,
            timeout=15,
            env={
                "PATH": "/usr/sbin:/usr/bin:/sbin:/bin",
                "LC_ALL": "C",
                "HOME": "/root",
            },
        )
        if p.returncode == 0:
            return p.stdout.strip()
    except (OSError, subprocess.TimeoutExpired):
        pass
    if optional:
        return ""
    raise Failure(
        args[0] + " failed. Review server prerequisites and the system journal"
    )


def sec_sshd(optional=False):
    return [
        s.split()
        for s in sec_run("sshd", "-T", optional=optional).splitlines()
        if s.strip()
    ]


def sec_firewall(optional=False):
    text = sec_run("ufw", "status", "verbose", optional=optional)
    if text.startswith("Status: active"):
        return "active"
    if text.startswith("Status: inactive"):
        return "inactive"
    check(optional, "UFW unavailable. Install ufw on Ubuntu and inspect status first")
    return "unknown"


def sec_container(item, target, add):
    host = item["HostConfig"]
    user = (item["Config"].get("User") or "").split(":")[0]
    if not user.strip("0") or user == "root":
        add(
            "warning", target, "container-user", "Review default or root container user"
        )
    if (
        host.get("Privileged")
        or host.get("PidMode") == "host"
        or host.get("NetworkMode") == "host"
    ):
        add(
            "error",
            target,
            "host-access",
            "Remove privileged mode and host namespace sharing",
        )
    if not host.get("ReadonlyRootfs"):
        add(
            "warning",
            target,
            "writable-root",
            "Use a read-only root filesystem when compatible",
        )
    if host.get("CapAdd") or "ALL" not in (host.get("CapDrop") or []):
        add(
            "warning",
            target,
            "capabilities",
            "Review added and retained Linux capabilities",
        )
    options = host.get("SecurityOpt") or []
    if not any(
        x in ("no-new-privileges", "no-new-privileges:true", "no-new-privileges=true")
        for x in options
    ):
        add("warning", target, "privileges", "Enable no-new-privileges")
    if any("unconfined" in opt for opt in options):
        add("error", target, "sandbox", "Restore the container security profile")
    if (host.get("PidsLimit") or 0) <= 0:
        add("warning", target, "process-limit", "Set a service process limit")
    for m in item.get("Mounts", []):
        source = m.get("Source", "")
        if source in (
            "/",
            "/proc",
            "/sys",
            "/etc",
            "/var/run",
            "/run",
            "/dev",
            "/var/lib/docker",
        ) or source.endswith("/docker.sock"):
            add("error", target, "mount", "Remove sensitive host mounts")
    for port, bindings in (item["NetworkSettings"].get("Ports") or {}).items():
        if any(b.get("HostIp") not in ("127.0.0.1", "::1") for b in bindings or []):
            add(
                "warning",
                target,
                "docker-port",
                "Check non-loopback publishing for " + port + " separately from UFW",
            )


def sec_env(root):
    trusted(root.parent, True)
    trusted(root, True)
    env = root / ".env"
    if not env.exists() and not env.is_symlink():
        return None
    info = env.lstat()
    check(
        stat.S_ISREG(info.st_mode) and info.st_uid == 0 and info.st_nlink == 1,
        "Refusing linked or non-root-owned remote .env",
    )
    return [info.st_dev, info.st_ino, info.st_ctime_ns, stat.S_IMODE(info.st_mode)]


def sec_audit(op):
    rows = []

    def add(level, target, code, msg):
        rows.append(dict(Level=level, Target=target, Check=code, Advice=msg))

    ssh = sec_sshd(True)
    if not ssh:
        add("error", "host", "sshd", "Cannot verify SSH policy")
    else:
        for key, value in (
            ("permitrootlogin", "no"),
            ("passwordauthentication", "no"),
            ("kbdinteractiveauthentication", "no"),
            ("pubkeyauthentication", "yes"),
        ):
            if [key, value] not in ssh:
                add("warning", "host", "ssh", "Review effective " + key + " setting")
    if sec_firewall(True) != "active":
        add(
            "warning",
            "host",
            "firewall",
            "UFW inactive or unavailable. Verify upstream filtering",
        )
    elif 'DEFAULT_INPUT_POLICY="DROP"' not in read(SEC_DEFAULT).splitlines():
        add("warning", "host", "firewall", "Check the default inbound policy")
    owners = {}
    for name, path in op["Projects"].items():
        root = Path(path)
        owners["glx" + digest(path)[:20]] = name
        try:
            info = sec_env(root)
            if info is None:
                add("warning", name, "environment", "No remote .env found")
            elif info[-1] != 0o600:
                add(
                    "error",
                    name,
                    "environment",
                    "Restrict the root-owned .env to mode 0600",
                )
            for file in (
                root / "docker-compose.yaml",
                root / "images",
                root / "backups",
                root / ".glx-snapshots",
            ):
                trusted(file, file.name != "docker-compose.yaml")
                if (
                    file.exists()
                    and file.name in ("backups", ".glx-snapshots")
                    and file.stat().st_mode & 0o077
                ):
                    add("warning", name, "storage", "Restrict access to " + file.name)
        except (ValueError, Failure, OSError):
            add(
                "error",
                name,
                "ownership",
                "Inspect ownership, links and permissions manually",
            )
    try:
        ids = docker("ps", "-aq", timeout=10).split()
        seen = set()
        for start in range(0, len(ids), 32):
            for item in json.loads(
                docker("inspect", *ids[start : start + 32], timeout=15)
            ):
                labels = item["Config"].get("Labels") or {}
                name = owners.get(labels.get("com.docker.compose.project"))
                if not name:
                    continue
                if (
                    labels.get("com.docker.compose.project.working_dir")
                    != op["Projects"][name]
                ):
                    add(
                        "error",
                        name,
                        "ownership",
                        "Unexpected Compose working directory",
                    )
                    continue
                seen.add(name)
                service = labels.get("com.docker.compose.service", "")
                sec_container(
                    item,
                    name
                    + "/"
                    + (
                        service
                        if re.fullmatch("[a-zA-Z0-9_-]+", service)
                        else "unknown"
                    ),
                    add,
                )
        for name in sorted(set(op["Projects"]) - seen):
            add("warning", name, "containers", "No managed containers found")
    except Exception:
        add("error", "host", "docker", "Cannot complete managed container audit")
    return dict(Findings=rows)


def sec_permissions(req):
    op = req["Security"]
    files = {}
    for path in op["Projects"].values():
        info = sec_env(Path(path))
        if info and info[-1] != 0o600:
            files[path] = info
    if not files:
        return dict(Report=["No managed .env permissions need changes"])
    revision = digest(json.dumps(files, sort_keys=True))
    if req["Dry"]:
        return dict(
            Revision=revision,
            Report=[
                p + "/.env · " + oct(info[-1]) + " → 0600" for p, info in files.items()
            ]
            + [
                "Only root-owned regular files. The timestamp changes and can require redeployment. No automatic permission reversal"
            ],
        )
    check(req["Expected"] == revision, "Permissions changed. Preview again")
    for path, info in files.items():
        root = Path(path)
        with lock(root):
            check(sec_env(root) == info, "Environment changed during permission repair")
            fd = os.open(root / ".env", os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
            try:
                st = os.fstat(fd)
                check(
                    [st.st_dev, st.st_ino, st.st_ctime_ns] == info[:3],
                    "Environment file replaced",
                )
                os.fchmod(fd, 0o600)
            finally:
                os.close(fd)
    return dict(
        Report=[
            "Restricted "
            + str(len(files))
            + " environment files. Inspect release status before redeploying"
        ]
    )


def sec_files(scope):
    if scope == "ssh":
        return [SEC_SSH]
    check(scope == "firewall", "Invalid scope")
    return [SEC_UFW / name for name in ("ufw.conf", "user.rules", "user6.rules")]


def sec_capture(scope):
    files = {}
    for path in sec_files(scope):
        trusted(path.parent, True)
        trusted(path)
        if path.exists():
            st = path.stat()
            check(
                st.st_nlink == 1 and st.st_size < 2**20,
                "Review linked or large policy files manually",
            )
            files[path.name] = [stat.S_IMODE(st.st_mode), read(path)]
        else:
            files[path.name] = None
    return dict(files=files, active=scope == "firewall" and sec_firewall() == "active")


def sec_hash(state):
    return digest(json.dumps(state, sort_keys=True))


def sec_restore(scope, state):
    if scope == "firewall" and not state["active"]:
        sec_run("ufw", "--force", "disable")
    for path in sec_files(scope):
        data = state["files"][path.name]
        if data is None:
            path.unlink(missing_ok=True)
        else:
            write(path, data[1], data[0])
    if scope == "ssh":
        sec_run("sshd", "-t")
        sec_run("systemctl", "reload", "ssh.service")
    elif state["active"]:
        sec_run("ufw", "--force", "enable")
        sec_run("ufw", "reload")
    check(sec_capture(scope) == state, "Policy restore needs manual verification")


def sec_watchdog(token):
    with lock(SEC_DIR, wait=True):
        marker = SEC_DIR / "pending.json"
        task = json.loads(read(marker) or "{}")
        if task.get("token") == token:
            sec_restore(task["scope"], task["before"])
            marker.unlink()
        (SEC_DIR / (token + ".py")).unlink(missing_ok=True)


def sec_arm(token):
    script = SEC_DIR / (token + ".py")
    source = globals()["helper"].decode().rsplit("\nserve()", 1)[0]
    write(script, source + "\nos.umask(0o077)\nsec_watchdog(" + repr(token) + ")\n")
    sec_run(
        "systemd-run",
        "--unit=glx-guard-" + token,
        "--on-active=180s",
        "--timer-property=AccuracySec=1s",
        "/usr/bin/python3",
        "-I",
        str(script),
    )
    sec_run("systemctl", "is-active", "--quiet", "glx-guard-" + token + ".timer")


def hardened_ssh(ssh):
    return all(
        pair in ssh
        for pair in [
            ["pubkeyauthentication", "yes"],
            ["authenticationmethods", "publickey"],
            ["permitrootlogin", "no"],
            ["passwordauthentication", "no"],
            ["kbdinteractiveauthentication", "no"],
        ]
    )


def sec_apply(op):
    if op["Scope"] == "ssh":
        write(SEC_SSH, SEC_CONTENT, 0o600)
        sec_run("sshd", "-t")
        ssh = sec_sshd()
        check(
            hardened_ssh(ssh),
            "SSH overrides conflict. Check sshd_config include order",
        )
        sec_run("systemctl", "reload", "ssh.service")
    else:
        if sec_firewall() == "inactive":
            sec_run(
                "ufw",
                "allow",
                "from",
                op["SSHFrom"],
                "to",
                "any",
                "port",
                str(op["Port"]),
                "proto",
                "tcp",
            )
        for port in op["TCP"]:
            if port != op["Port"]:
                sec_run("ufw", "allow", str(port) + "/tcp")
        if sec_firewall() == "inactive":
            sec_run("ufw", "--force", "enable")
        check(sec_firewall() == "active", "UFW is not active")


def sec_access(req):
    op = req["Security"]
    scope = op["Scope"]
    action = op["Action"]
    marker = SEC_DIR / "pending.json"
    backup = SEC_DIR / (scope + ".json")
    if action == "status":
        report = [
            "Pending recovery · " + json.loads(read(marker))["scope"]
            if marker.exists()
            else "No pending changes"
        ]
        for name in ("ssh", "firewall"):
            report.append(
                name
                + " · "
                + (
                    "rollback available"
                    if (SEC_DIR / (name + ".json")).exists()
                    else "no saved policy"
                )
            )
        return dict(Report=report)
    check(scope in ("ssh", "firewall"), "Invalid access policy")
    check(action in ("confirm", "rollback", scope), "Invalid policy action")
    if action == "confirm":
        task = json.loads(read(marker) or "{}")
        check(
            task.get("token") == req["Expected"]
            and task.get("scope") == scope
            and time.time() < task["deadline"],
            "Verification expired or stale",
        )
        check(
            task["after"] == sec_hash(sec_capture(scope)),
            "Access settings changed during verification",
        )
        if task["undo"]:
            backup.unlink(missing_ok=True)
        else:
            write(backup, json.dumps(task))
        marker.unlink()
        return dict(
            Report=["Fresh SSH and administrator access verified. Recovery disarmed"]
        )
    check(
        not marker.exists(),
        "Pending change. Verify console access and check security status",
    )
    before = sec_capture(scope)
    undo = action == "rollback"
    previous = read(backup)
    ssh = sec_sshd()
    check(
        ["port", str(op["Port"])] in ssh,
        "SSH port differs from the server listener. Review forwarding manually",
    )
    check(
        shutil.which("systemd-run") and shutil.which("systemctl"),
        "Need systemd-run and systemctl for timed recovery",
    )
    if undo:
        saved = json.loads(previous or "{}")
        check(
            saved.get("after") == sec_hash(before),
            "No matching saved policy or settings changed. Inspect manually",
        )
        report = [
            "Restore previous "
            + scope
            + " configuration. This may reopen access or restrict connections"
        ]
    elif scope == "ssh":
        check(op["User"] != "root", "Use a non-root administrator")
        check(SEC_SSH.parent.is_dir(), "Missing sshd_config.d directory")
        check(
            not SEC_SSH.exists() or read(SEC_SSH) == SEC_CONTENT,
            "Unmanaged SSH drop-in. Review manually",
        )
        check(
            not any(
                pair[0] == "authenticationmethods"
                and pair[1:] not in (["any"], ["publickey"])
                for pair in ssh
            ),
            "Custom authentication or MFA configured. Review SSH policy manually",
        )
        sec_run("sshd", "-t")
        sec_run("systemctl", "is-active", "--quiet", "ssh.service")
        if hardened_ssh(ssh):
            return dict(Report=["SSH defaults already hardened"])
        report = [
            "Install " + str(SEC_SSH) + " and reload ssh.service",
            "Global SSH defaults · public keys required, root, password and keyboard-interactive logins disabled",
            "Review Match overrides and MFA requirements before continuing",
        ]
    else:
        check(
            'DEFAULT_INPUT_POLICY="DROP"' in read(SEC_DEFAULT).splitlines(),
            "Set and review UFW default deny incoming first",
        )
        check(
            op["Port"] in op["TCP"]
            and all(isinstance(p, int) and 1 <= p <= 65535 for p in op["TCP"]),
            "Invalid TCP ports",
        )
        if before["active"]:
            check(
                not op["SSHFrom"],
                "UFW is already active. Existing SSH rules are preserved. Omit --ssh-from",
            )
            access = "UFW active · existing SSH rules preserved"
        else:
            check(
                op["SSHFrom"],
                "For inactive UFW specify --ssh-from ADMIN_CIDR for the source network seen by the host",
            )
            ipaddress.ip_network(op["SSHFrom"], strict=True)
            access = (
                "Enable UFW · allow TCP " + str(op["Port"]) + " from " + op["SSHFrom"]
            )
        public = [str(port) for port in op["TCP"] if port != op["Port"]]
        for rule in sec_run("ufw", "show", "added").splitlines():
            if re.search(r"\b(deny|reject|limit)\b", rule) and any(
                re.search(r"(?<![0-9])" + str(port) + r"(?![0-9])", rule)
                for port in op["TCP"]
            ):
                raise Failure("Review conflicting UFW restrictions before adding rules")
        if not public and before["active"]:
            return dict(Report=["UFW already active. No additional TCP ports selected"])
        report = [
            access,
            "Public TCP additions · " + (", ".join(public) or "none"),
            "No rule reset. Review conflicting rules and other required ports. Docker published ports require separate filtering",
        ]
    revision = sec_hash(
        [before, previous, op, ssh, read(SEC_DEFAULT) if scope == "firewall" else ""]
    )
    if req["Dry"]:
        return dict(
            Revision=revision,
            Report=report
            + [
                "Keep an independent console available. Automatic rollback after 180s unless fresh public-key SSH and sudo succeed",
                "One saved rollback per policy. Scope is the entire host",
            ],
        )
    check(req["Expected"] == revision, "Access plan changed. Preview again")
    token = secrets.token_hex(16)
    task = dict(
        scope=scope, token=token, before=before, undo=undo, deadline=time.time() + 150
    )
    sec_arm(token)
    write(marker, json.dumps(task))
    try:
        if undo:
            sec_restore(scope, saved["before"])
        else:
            sec_apply(op)
        after = sec_capture(scope)
        if after == before:
            marker.unlink()
            return dict(Report=["Access policy unchanged"], Active="unchanged")
        task["after"] = sec_hash(after)
        write(marker, json.dumps(task))
    except Exception:
        sec_restore(scope, before)
        marker.unlink()
        raise Failure("Access change failed. Previous configuration restored")
    return dict(
        Revision=token, Report=["Temporary policy applied. Verifying a new SSH session"]
    )


def security_action(req):
    op = req["Security"]
    check(
        op["Action"]
        in ("audit", "permissions", "status", "confirm", "rollback", "ssh", "firewall"),
        "Invalid security operation",
    )
    if op["Action"] == "audit":
        return sec_audit(op)
    if op["Action"] == "permissions":
        return sec_permissions(req)
    for path in (SEC_DIR.parent, SEC_DIR):
        trusted(path, True)
    if req["Dry"]:
        return sec_access(req)
    SEC_DIR.mkdir(parents=True, mode=0o700, exist_ok=True)
    with lock(SEC_DIR):
        return sec_access(req)
