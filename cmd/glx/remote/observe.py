"""Workspace monitoring in the SSH helper and optional systemd timer."""

import contextlib
import datetime
import urllib.parse

if __name__ != "__main__":
    from deploy import (
        Path,
        json,
        re,
        time,
        socket,
        ssl,
        http,
        subprocess,
        docker,
        digest,
        read,
        write,
        trusted,
        check,
        lock,
        stats,
        cpu,
        compose_name,
        CADDY,
        cert_directory,
        Failure,
    )

OBS_ROOT = Path("/var/lib/golivex/observe")
OBS_UNITS = Path("/etc/systemd/system")


def observed_http(host, port, path):
    conn = http.client.HTTPConnection(host, port, timeout=3)
    try:
        conn.request("GET", path)
        return 200 <= conn.getresponse().status < 400
    finally:
        conn.close()


def observed_route(route, now):
    host = route["Domain"]
    mode = route.get("TLS") or "auto"
    if mode == "off":
        conn = http.client.HTTPConnection("127.0.0.1", 80, timeout=4)
        days = None
    else:
        ca = None
        if mode == "internal":
            ca = CADDY / "data/certs/caddy/pki/authorities/local/root.crt"
        elif mode == "manual":
            folder = cert_directory(route["Slot"]) / "live"
            if (folder / "ca.pem").stat().st_size:
                ca = folder / "ca.pem"
        ctx = ssl.create_default_context(cafile=str(ca) if ca else None)
        conn = http.client.HTTPConnection(host, 443, timeout=4)
        with socket.create_connection(("127.0.0.1", 443), timeout=4) as raw:
            conn.sock = ctx.wrap_socket(raw, server_hostname=host)
        try:
            days = int(
                (ssl.cert_time_to_seconds(conn.sock.getpeercert()["notAfter"]) - now)
                // 86400
            )
            if mode == "manual":
                leaf = (
                    (folder / "fullchain.pem")
                    .read_text()
                    .split("-----END CERTIFICATE-----")[0]
                )
                check(
                    conn.sock.getpeercert(True)
                    == ssl.PEM_cert_to_DER_cert(leaf + "-----END CERTIFICATE-----"),
                    "TLS mismatch",
                )
        except Exception:
            conn.close()
            raise
    try:
        conn.request("GET", route["Path"], headers={"Host": host})
        return 200 <= conn.getresponse().status < 400, days
    finally:
        conn.close()


def observed_project(root, name, now, row):
    probes, certs = row["checks"], row["cert_days"]
    trusted(root.parent, True)
    trusted(root, True)
    trusted(root / "images", True)
    active = json.loads(read(root / "images" / "active.json") or "{}")
    check(active.get("Images"), "No active deployment")
    stack = compose_name(root, root / "docker-compose.yaml")
    ids = docker(
        "ps", "-aq", "--filter", "label=com.docker.compose.project=" + stack, timeout=10
    ).split()
    containers = {}
    for item in json.loads(docker("inspect", *ids, timeout=10)) if ids else []:
        labels = item["Config"]["Labels"]
        if labels.get("com.docker.compose.project.working_dir") == str(root):
            containers.setdefault(labels["com.docker.compose.service"], []).append(item)
    for service, image in active["Images"].items():
        key = name + "/service/" + service
        items = containers.get(service, [])
        healthy = False
        if len(items) == 1:
            item = items[0]
            state = item["State"]
            healthy = bool(
                state["Running"]
                and item["Image"] == image
                and state.get("Health", {}).get("Status", "healthy") == "healthy"
            )
            if item["Config"]["Labels"].get("io.golivex.job") == "completion":
                healthy = item["Image"] == image and state.get("Status") == "exited" and state.get("ExitCode") == 0
            row["restarts"][key] = item.get("RestartCount", 0)
        probes[key] = healthy
        for ep in active.get("Checks") or []:
            if ep["Service"] != service:
                continue
            probe = name + "/http/" + service + ":" + str(ep["Port"]) + ep["Path"]
            probes[probe] = False
            if healthy:
                try:
                    networks = item["NetworkSettings"]["Networks"]
                    address = networks.get(stack + "_default") or next((v for v in networks.values() if v.get("IPAddress")), {})
                    ip = address.get("IPAddress")
                    if ip:
                        probes[probe] = observed_http(ip, ep["Port"], ep["Path"])
                except (KeyError, OSError, http.client.HTTPException):
                    pass
    for route in active.get("Routes") or []:
        key = name + "/route/" + route["Domain"] + route["Path"]
        probes[key] = False
        cert = name + "/" + route["Domain"]
        try:
            ok, days = observed_route(route, now)
            probes[key] = ok
            if days is not None:
                certs[cert] = days
        except (ssl.SSLError, Failure, FileNotFoundError):
            certs[cert] = -1
        except (OSError, http.client.HTTPException):
            pass
    probes[name + "/deployment"] = True


def observed_backup(root, alias, now):
    trusted(root, True)
    if not alias:
        parent = root / ".glx-snapshots"
        store = parent / "repo" / "snapshots"
        for folder in (parent, parent / "repo", store):
            trusted(folder, True)
        latest = max(
            (
                p.stat().st_mtime
                for p in store.glob("*")
                if re.fullmatch("[a-f0-9]{64}", p.name)
                and not p.is_symlink()
                and p.is_file()
                and p.stat().st_size
            ),
            default=0,
        )
    else:
        store = root / "backups" / alias
        trusted(store.parent, True)
        trusted(store, True)
        latest = 0
        for folder in store.glob("*"):
            if not re.fullmatch(r"[0-9_-]+[+-]\d{4}-[a-f0-9]{8}", folder.name):
                continue
            trusted(folder, True)
            meta = json.loads(read(folder / "metadata.json"))
            file = folder / meta["Filename"]
            if file.parent != folder or meta.get("SchemaOnly") or meta.get("Masked"):
                continue
            trusted(file)
            if file.is_file() and file.stat().st_size == meta["Bytes"] > 0:
                latest = max(
                    latest, datetime.datetime.fromisoformat(meta["Created"]).timestamp()
                )
    if not latest or latest > now + 60:
        return None
    return max(0, now - int(latest))


def observed_timers(root, name, probes):
    # The presence of a managed schedule is independent of the age policy.
    for script in root.glob("glx-*.py"):
        unit = script.stem
        if not re.fullmatch("glx-(project|db)-[0-9a-f]{20}", unit):
            continue
        key = name + "/backup-timer/" + unit
        probes[key] = False
        if not (OBS_UNITS / (unit + ".timer")).is_file():
            continue
        timer = subprocess.run(
            ["systemctl", "is-active", "--quiet", unit + ".timer"],
            timeout=5,
            capture_output=True,
        )
        service = subprocess.run(
            ["systemctl", "show", unit + ".service", "-p", "Result", "--value"],
            timeout=5,
            capture_output=True,
        )
        probes[key] = (
            timer.returncode == 0
            and service.returncode == 0
            and service.stdout.strip() == b"success"
        )


def observe_sample(opts):
    total, available, _, _, disk, free = stats()
    first, idle = cpu()
    time.sleep(0.3)
    last, end = cpu()
    rx = tx = 0
    for line in Path("/proc/net/dev").read_text().splitlines()[2:]:
        device, values = line.split(":", 1)
        if device.strip() != "lo":
            fields = values.split()
            rx += int(fields[0])
            tx += int(fields[8])
    now = int(time.time())
    row = dict(
        at=now,
        cpu=round(100 * (1 - (end - idle) / max(1, last - first)), 2),
        ram=round(100 * (1 - available / total), 2),
        disk=round(100 * (1 - free / disk), 2),
        free_bytes=free,
        available_bytes=available,
        rx_bytes=rx,
        tx_bytes=tx,
        checks={},
        cert_days={},
        backup_seconds={},
        restarts={},
    )
    for name, path in opts["Projects"].items():
        root = Path(path)
        row["checks"][name + "/deployment"] = False
        try:
            observed_project(root, name, now, row)
            observed_timers(root, name, row["checks"])
        except Exception:
            continue
    for ref in opts["Policy"]["Backups"] or {}:
        name, _, alias = ref.partition("/")
        try:
            row["backup_seconds"][ref] = observed_backup(
                Path(opts["Projects"][name]), alias, now
            )
        except Exception:
            row["backup_seconds"][ref] = None
    return row


def observed_issues(row, policy):
    issues = {}
    for field in ("cpu", "ram", "disk"):
        if row[field] >= policy["Disk" if field == "disk" else field.upper()]:
            issues[field] = str(row[field]) + "% used"
    for probe, ok in row["checks"].items():
        if not ok:
            issues[probe] = "check failed"
    for key, days in row["cert_days"].items():
        if days <= policy["Certificate"]:
            issues["tls/" + key] = (
                "invalid certificate" if days < 0 else str(days) + " days left"
            )
    for key, age in row["backup_seconds"].items():
        if age is None or age >= policy["Backups"][key] * 3600:
            issues["backup/" + key] = (
                "missing or invalid" if age is None else str(age // 3600) + " hours old"
            )
    return issues


def observe_db(path):
    import sqlite3

    trusted(path)
    db = sqlite3.connect(path)
    db.executescript("""
        CREATE TABLE IF NOT EXISTS samples(at INTEGER, data TEXT);
        CREATE INDEX IF NOT EXISTS samples_at ON samples(at);
        CREATE TABLE IF NOT EXISTS incidents(name TEXT PRIMARY KEY, since INTEGER, failures INTEGER, detail TEXT, active INTEGER);
        CREATE TABLE IF NOT EXISTS events(at INTEGER, name TEXT, state TEXT, detail TEXT, pending INTEGER);
        CREATE INDEX IF NOT EXISTS events_at ON events(at);
    """)
    return db


def observe_record(db, row, policy, notify):
    now = row["at"]
    issues = observed_issues(row, policy)
    with db:
        db.execute("INSERT INTO samples VALUES(?,?)", (now, json.dumps(row)))
        for key, since, count, detail, active in list(
            db.execute("SELECT * FROM incidents")
        ):
            if key in issues:
                continue
            # A failed deployment probe leaves child checks unknown.
            if (
                "/" in key
                and row["checks"].get(key.split("/")[0] + "/deployment") is False
            ):
                continue
            if key.startswith("tls/") and key[4:] not in row["cert_days"]:
                project, domain = key[4:].split("/", 1)
                if row["checks"].get(project + "/deployment") is False or any(
                    k.startswith(project + "/route/" + domain + "/")
                    for k in row["checks"]
                ):
                    continue
            db.execute("DELETE FROM incidents WHERE name=?", (key,))
            if active:
                db.execute(
                    "INSERT INTO events VALUES(?,?,?,?,?)",
                    (now, key, "resolved", detail, notify),
                )
        for key, detail in issues.items():
            previous = db.execute(
                "SELECT since,failures,active FROM incidents WHERE name=?", (key,)
            ).fetchone()
            since, count, active = previous or (now, 0, False)
            count += 1
            if not active and count >= policy["Failures"]:
                active = True
                db.execute(
                    "INSERT INTO events VALUES(?,?,?,?,?)",
                    (now, key, "firing", detail, notify),
                )
            db.execute(
                "INSERT OR REPLACE INTO incidents VALUES(?,?,?,?,?)",
                (key, since, count, detail, active),
            )
        cutoff = now - policy["Retain"] * 86400
        db.execute("DELETE FROM samples WHERE at<?", (cutoff,))
        db.execute("DELETE FROM events WHERE at<?", (cutoff,))
    return issues


def observe_send(url, payload):
    target = urllib.parse.urlsplit(url)
    check(
        target.scheme == "https"
        and target.hostname
        and not target.username
        and not target.fragment,
        "Invalid webhook URL",
    )
    conn = http.client.HTTPSConnection(target.hostname, target.port or 443, timeout=6)
    try:
        path = urllib.parse.urlunsplit(("", "", target.path or "/", target.query, ""))
        conn.request(
            "POST",
            path,
            body=json.dumps(payload).encode(),
            headers={"Content-Type": "application/json"},
        )
        check(200 <= conn.getresponse().status < 300, "Webhook rejected delivery")
    finally:
        conn.close()


def observe_deliver(db, opts):
    if not opts.get("Webhook"):
        return
    events = list(
        db.execute(
            "SELECT rowid,at,name,state,detail FROM events WHERE pending=1 ORDER BY rowid LIMIT 100"
        )
    )
    if events:
        observe_send(
            opts["Webhook"],
            dict(
                workspace=opts["Name"],
                events=[
                    dict(at=at, name=name, state=state, detail=detail)
                    for _, at, name, state, detail in events
                ],
            ),
        )
        with db:
            db.execute("UPDATE events SET pending=0 WHERE rowid<=?", (events[-1][0],))


def observe_time(at):
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(at))


def observe_summary(row):
    failed = [key for key, ok in row["checks"].items() if not ok]
    return (
        f"{observe_time(row['at'])} · CPU {row['cpu']}% · RAM {row['ram']}% · disk {row['disk']}% · "
        f"RX/TX {row['rx_bytes']}/{row['tx_bytes']} B · {len(failed)}/{len(row['checks'])} failed"
    )


def observe_query(db, opts, now):
    action = opts["Action"]
    cutoff = now - opts["Since"]
    rows = []
    report = []
    if action == "history":
        for (data,) in db.execute(
            "SELECT data FROM samples WHERE at>=? ORDER BY at DESC,rowid DESC LIMIT ?",
            (cutoff, opts["Limit"]),
        ):
            row = json.loads(data)
            rows.append(row)
            report.append(observe_summary(row))
    elif action == "uptime":
        totals = {}
        for (data,) in db.execute("SELECT data FROM samples WHERE at>=?", (cutoff,)):
            for key, ok in json.loads(data)["checks"].items():
                item = totals.setdefault(key, dict(name=key, passed=0, total=0))
                item["passed"] += int(ok)
                item["total"] += 1
        for key in sorted(totals):
            item = totals[key]
            item["percent"] = round(item["passed"] * 100 / item["total"], 3)
            rows.append(item)
            report.append(
                f"{key} · {item['percent']}% · {item['passed']}/{item['total']} probes"
            )
    else:
        for key, at, count, detail, active in db.execute(
            "SELECT * FROM incidents ORDER BY name"
        ):
            state = "open" if active else "pending"
            rows.append(
                dict(name=key, state=state, since=at, failures=count, detail=detail)
            )
            report.append(f"{state} · {key} · {detail} since {observe_time(at)}")
        for at, key, state, detail, pending in db.execute(
            "SELECT * FROM events WHERE at>=? ORDER BY at DESC,rowid DESC LIMIT ?",
            (cutoff, opts["Limit"]),
        ):
            rows.append(
                dict(at=at, name=key, state=state, detail=detail, queued=bool(pending))
            )
            report.append(
                f"{observe_time(at)} · {state} · {key} · {detail}"
                + (" · queued" if pending else "")
            )
    return dict(Observations=rows, Report=report or ["No records"])


def observe_system(*args):
    result = subprocess.run(["systemctl", *args], capture_output=True, timeout=30)
    check(
        result.returncode == 0,
        "systemctl failed. Inspect the monitoring timer and journal",
    )


def observe_timer(req, folder, unit):
    opts = req["Observation"]
    enable = opts["Action"] == "enable"
    timer = OBS_UNITS / (unit + ".timer")
    service = OBS_UNITS / (unit + ".service")
    script = folder / "collect.py"
    settings = folder / "settings.json"
    previous = read(settings)
    policy = opts["Policy"]
    marker = "# Managed by GoLiveX monitoring\n"
    for file in (timer, service):
        check(
            not file.exists() or read(file).startswith(marker),
            "Unmanaged monitoring unit",
        )
    revision = digest(previous + read(timer) + read(service))
    if req["Dry"]:
        report = [opts["Action"] + " " + timer.name + " · root · " + str(folder)]
        if enable:
            report.append("Checks " + ", ".join(sorted(opts["Projects"])))
            report.append(
                "Thresholds CPU {CPU}% · RAM {RAM}% · disk {Disk}% · TLS {Certificate} days · {Failures} consecutive failures".format(
                    **policy
                )
            )
            report.append(
                "Backup age in hours · "
                + json.dumps(policy["Backups"] or {}, sort_keys=True)
            )
            report.append(
                f"Every {policy['Interval']}s · retain {policy['Retain']} days · {len(opts['Projects'])} projects · replaces previous settings"
            )
            report.append(
                "Store private HTTPS webhook and send alert transitions"
                if opts["Notify"]
                else "Webhook disabled, remove any previous endpoint"
            )
        else:
            report.append(
                "Stop timer and remove settings and webhook. History stays on disk"
            )
        if previous and json.loads(previous).get("Webhook"):
            report.append(
                "Removing or changing the endpoint cancels its pending deliveries"
            )
        return dict(Revision=revision, Report=report)
    check(req["Expected"] == revision, "Monitoring settings changed. Preview again")
    # Pending deliveries belong only to the endpoint that was originally approved.
    old_hook = json.loads(previous or "{}").get("Webhook")
    if (
        old_hook
        and (not enable or old_hook != opts.get("Webhook"))
        and (folder / "history.sqlite").exists()
    ):
        with contextlib.closing(observe_db(folder / "history.sqlite")) as db, db:
            db.execute("UPDATE events SET pending=0 WHERE pending=1")
    if enable:
        check(bool(opts.get("Webhook")) == opts["Notify"], "Webhook selection changed")
        source = globals()["helper"].decode().rsplit("\nserve()", 1)[0]
        write(
            script,
            source + "\nos.umask(0o077)\nobserve_tick(" + repr(str(folder)) + ")\n",
        )
        write(settings, json.dumps(opts))
        write(
            service,
            marker
            + f"""[Unit]
Description=GoLiveX monitoring
After=docker.service network-online.target
[Service]
Type=oneshot
UMask=0077
TimeoutStartSec=120
ExecStart=/usr/bin/python3 -I {script}
""",
            0o644,
        )
        write(
            timer,
            marker
            + f"""[Unit]
Description=GoLiveX health checks
[Timer]
OnActiveSec=5s
OnUnitInactiveSec={policy["Interval"]}s
AccuracySec=1s
[Install]
WantedBy=timers.target
""",
            0o644,
        )
        observe_system("daemon-reload")
        observe_system("enable", timer.name)
        observe_system("restart", timer.name)
    else:
        if timer.exists():
            observe_system("disable", "--now", timer.name)
        for path in (timer, service, script, settings):
            path.unlink(missing_ok=True)
        observe_system("daemon-reload")
    return dict(Report=[unit + " · " + opts["Action"] + " completed"])


def observe_collect(folder, opts):
    row = observe_sample(opts)
    with contextlib.closing(observe_db(folder / "history.sqlite")) as db:
        issues = observe_record(db, row, opts["Policy"], bool(opts.get("Webhook")))
        report = [observe_summary(row)] + [
            key + " · " + detail for key, detail in sorted(issues.items())
        ]
        try:
            observe_deliver(db, opts)
        except Exception:
            report.append(
                "Webhook failed. Delivery queued for next scheduled collection"
            )
        queued = db.execute("SELECT COUNT(*) FROM events WHERE pending=1").fetchone()[0]
        return dict(
            Report=report, Observations=[dict(row, issues=issues, queued=queued)]
        )


def observe_tick(path):
    folder = Path(path)
    trusted(folder, True)
    with lock(folder):
        opts = json.loads(read(folder / "settings.json"))
        for line in observe_collect(folder, opts)["Report"]:
            print(line)


def observe(req):
    opts = req["Observation"]
    check(re.fullmatch("[a-f0-9]{20}", opts["ID"]), "Invalid monitoring id")
    unit = "glx-monitor-" + opts["ID"]
    folder = OBS_ROOT / opts["ID"]
    action = opts["Action"]
    for path in (OBS_ROOT.parent, OBS_ROOT, folder):
        trusted(path, True)
    if action == "enable":
        import importlib.util

        check(
            importlib.util.find_spec("sqlite3") is not None,
            "Install Python sqlite3 for monitoring",
        )
    if action in ("enable", "disable") and req["Dry"]:
        return observe_timer(req, folder, unit)
    if action in ("enable", "disable", "collect"):
        folder.mkdir(parents=True, mode=0o700, exist_ok=True)
    data = folder / "history.sqlite"
    trusted(data)
    if action == "status":
        timer = unit + ".timer"
        installed = (OBS_UNITS / timer).exists()
        running = (
            installed
            and subprocess.run(
                ["systemctl", "is-active", "--quiet", timer],
                capture_output=True,
                timeout=10,
            ).returncode
            == 0
        )
        saved = json.loads(read(folder / "settings.json") or "{}")
        drift = installed and any(
            saved.get(key) != opts[key] for key in ("Projects", "Policy", "Name")
        )
        last = None
        queued = 0
        if data.exists():
            with contextlib.closing(observe_db(data)) as db:
                last = db.execute("SELECT MAX(at) FROM samples").fetchone()[0]
                queued = db.execute(
                    "SELECT COUNT(*) FROM events WHERE pending=1"
                ).fetchone()[0]
        stale = installed and (
            not last
            or time.time() - last
            > 2 * saved.get("Policy", opts["Policy"])["Interval"] + 120
        )
        row = dict(
            timer=timer,
            installed=installed,
            running=running,
            changed=drift,
            last=last,
            stale=stale,
            queued=queued,
            webhook=bool(saved.get("Webhook")),
        )
        return dict(
            Observations=[row],
            Report=[
                timer
                + " · "
                + ("running" if running else "inactive")
                + " · last "
                + (observe_time(last) if last else "never"),
                f"webhook {row['webhook']} · queued {queued} · stale {stale} · settings changed {drift}",
            ],
        )
    if action in ("history", "uptime", "alerts"):
        if not data.exists():
            return dict(
                Report=["No samples. Run glx observe collect or enable"],
                Observations=[],
            )
        with contextlib.closing(observe_db(data)) as db:
            return observe_query(db, opts, int(time.time()))
    with lock(folder):
        if action in ("enable", "disable"):
            return observe_timer(req, folder, unit)
        check(action == "collect", "Unknown observation action")
        saved = json.loads(read(folder / "settings.json") or "{}")
        if saved:
            check(
                all(saved[key] == opts[key] for key in ("Policy", "Projects", "Name")),
                "Monitoring configuration changed. Run observe enable again",
            )
            opts = saved
        return observe_collect(folder, opts)
