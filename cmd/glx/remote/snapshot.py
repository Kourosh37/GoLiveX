"""Encrypted, project-scoped disaster recovery. Loaded after operations.py."""

import tarfile
import datetime

if __name__ != "__main__":
    from deploy import (
        Path,
        os,
        re,
        json,
        shutil,
        tempfile,
        subprocess,
        time,
        secrets,
        docker,
        progress,
        check,
        Failure,
        lock,
        trusted,
        write,
        read,
        digest,
        verify,
        compose,
        compose_name,
        stamp,
        stage_compose,
        runtime_tag,
        restore,
        proxy_change,
        candidate,
        cert_directory,
        cert_version,
        cert_meta,
        certificates,
        CADDY,
        SITE,
        platform,
        inventory,
        container,
        UP,
    )
    from operations import (
        Database,
        checksum,
        backup_stream,
        compose_args,
        inventory_services,
        ZoneInfo,
        run_db,
    )


def restic_run(opts, repo, *args, cwd=None, readonly=False):
    check(shutil.which("restic"), "Install Restic 0.18+ on the server before managing project backups")
    env = dict(
        PATH=os.environ["PATH"],
        HOME=os.environ.get("HOME", "/root"),
        RESTIC_PASSWORD=opts["Password"],
        RESTIC_FROM_PASSWORD=opts["Password"],
        AWS_ACCESS_KEY_ID=opts.get("Key", ""),
        AWS_SECRET_ACCESS_KEY=opts.get("Secret", ""),
        AWS_DEFAULT_REGION=opts.get("Region", ""),
    )
    result = subprocess.run(
        ["restic", "--no-cache", "-r", str(repo), *(["--no-lock"] if readonly else []), *map(str, args)],
        stdin=subprocess.DEVNULL,
        capture_output=True,
        env=env,
        cwd=cwd,
        timeout=21600,
    )
    check(
        result.returncode == 0,
        "Restic " + args[0] + " failed. Check passphrase, repository, available storage and access",
    )
    return result.stdout.decode()


def snapshot_records(opts, repo, project):
    if isinstance(repo, Path) and not (repo / "config").is_file():
        return []
    items = json.loads(restic_run(opts, repo, "snapshots", "--json", "--host", project, readonly=True))
    return sorted(
        (m for m in items if "golivex-v1" in m.get("tags", [])), key=lambda m: m["time"], reverse=True
    )


def snapshot_pick(opts, repo, project, requested):
    check(re.fullmatch("[0-9a-f]{8,64}", requested), "Invalid snapshot ID")
    matches = [m for m in snapshot_records(opts, repo, project) if m["id"].startswith(requested)]
    check(len(matches) == 1, "Snapshot missing or ambiguous. Use glx backup list")
    return matches[0]


def snapshot_copy(opts, src, dest, project, key):
    restic_run(opts, dest, "copy", "--from-repo", src, key)
    matches = [
        m for m in snapshot_records(opts, dest, project) if m["id"] == key or m.get("original") == key
    ]
    if not matches:
        original = snapshot_pick(opts, src, project, key)
        matches = [
            m
            for m in snapshot_records(opts, dest, project)
            if m["tree"] == original["tree"] and m["time"] == original["time"]
        ]
    check(matches, "Snapshot copy missing at destination")
    return matches[0]["id"]


def snapshot_export(root, opts, repo, name, key):
    """Export a one-snapshot repository. No dependency on previous downloads."""
    dest = repo.parent / (key + ".glx")
    trusted(dest)
    if dest.exists():
        return dest
    progress("Preparing standalone encrypted repository")
    with tempfile.TemporaryDirectory(dir=repo.parent) as tmp:
        tmp = Path(tmp)
        portable = tmp / "repo"
        restic_run(opts, portable, "init", "--from-repo", repo, "--copy-chunker-params")
        snapshot_copy(opts, repo, portable, name, key)
        restic_run(opts, portable, "check", "--read-data")
        with tarfile.open(tmp / "archive", "w") as tar:
            for entry in sorted(portable.rglob("*")):
                if entry.is_file():
                    tar.add(entry, arcname=entry.relative_to(portable), recursive=False)
        os.replace(tmp / "archive", dest)
    return dest


def unpack_snapshot(file, repo):
    for folder in ("data", "index", "keys", "snapshots", "locks"):
        (repo / folder).mkdir(parents=True, mode=0o700)
    with tarfile.open(file, "r:") as archive:
        for member in archive:
            check(
                member.isfile()
                and not member.issparse()
                and re.fullmatch(
                    r"config|(?:keys|snapshots|index|data/[a-f0-9]{2})/[a-f0-9]{64}", member.name
                ),
                "Unexpected archive member",
            )
            out = repo / member.name
            out.parent.mkdir(exist_ok=True, mode=0o700)
            with out.open("xb") as target, archive.extractfile(member) as source:
                shutil.copyfileobj(source, target, 1 << 20)
    check(
        (repo / "config").is_file() and len(list((repo / "snapshots").iterdir())) == 1,
        "Expected a standalone .glx archive",
    )


def snapshot_copy_tree(src, dest):
    check(not src.is_symlink() and src.exists() and not dest.exists(), "Invalid snapshot path")
    run = subprocess.run(["cp", "-a", "--reflink=auto", "--", src, dest], capture_output=True, timeout=7200)
    check(run.returncode == 0, "Could not stage files. Check permissions and disk space")


def volume_paths(root, rows, runner=False):
    result = {}
    for service, row in rows.items():
        check(re.fullmatch("[A-Za-z0-9-]+", service), "Unexpected service name")
        for mount in row["Mounts"]:
            if mount["Type"] == "tmpfs":
                continue
            if mount["Type"] == "bind":
                if runner and service == "runner" and (mount["Source"], mount["Destination"]) in (
                    ("/var/run/docker.sock", "/var/run/docker.sock"), (str(root/".glx-runner"), "/etc/glx")
                ):
                    continue
                check(
                    Path(mount["Source"]).resolve().is_relative_to(root / "data"),
                    "Unmanaged bind mount outside data/",
                )
                continue
            check(mount["Type"] == "volume" and mount["Driver"] == "local", "Unsupported volume driver")
            detail = json.loads(docker("volume", "inspect", mount["Name"]))[0]
            check(not detail.get("Options"), "Remote or custom volume mounts require separate backup")
            users = docker("ps", "-aq", "--no-trunc", "--filter", "volume=" + mount["Name"]).split()
            check(users == [row["Id"]], "Volume is shared with another container")
            key = digest(service + "\n" + mount["Destination"])
            path = Path(detail["Mountpoint"])
            check(path.is_dir() and not path.is_symlink() and path.name == "_data", "Unsafe volume storage")
            result[key] = path
    return result


def snapshot_tls(active, stage):
    slots = {r["Slot"] for r in active.get("Routes") or [] if r.get("TLS") == "manual"}
    if not slots:
        return
    with lock(CADDY, wait=True):
        for slot in slots:
            folder = cert_directory(slot)
            trusted(folder, True)
            current = cert_version(folder, "live")
            check(current, "Missing live manual TLS certificate")
            cert_meta(folder, current)
            snapshot_copy_tree(folder / current, stage / slot)


def snapshot_active(root):
    check(
        not read(root / "images" / "pending.json"), "Resolve pending deployment before backup or recovery"
    )
    active = json.loads(read(root / "images" / "active.json") or "{}")
    if active:
        check(
            active.get("Health") == "passed"
            and digest(read(root / "docker-compose.yaml")) == active["Compose"],
            "Active release is unhealthy or Compose has changed",
        )
        stage_compose(root, active)
    else:
        check(not (root / "docker-compose.yaml").exists(), "Unmanaged Compose file")
    return active


def snapshot_rows(root, active):
    check(active, "No active managed release to back up")
    trusted(root / ".env")
    rows = inventory_services(compose_args(root, {}))
    check(set(rows) == set(active["Images"]), "Service layout changed. Reconcile the deployment first")
    for name, row in rows.items():
        check(
            row["Image"] == active["Images"][name] and row["State"]["Running"],
            "Start all managed services before creating a snapshot",
        )
    return rows


def capture_project(root, req, repo, active, reason):
    opts = req["Snapshot"]
    name = req["ProjectName"]
    check(active, "No active managed release to back up")
    rows = snapshot_rows(root, active)
    volumes = volume_paths(root, rows)
    dbs = req.get("Databases") or {}
    check(
        all(spec["Service"] in rows for spec in dbs.values()),
        "Database settings do not match active services",
    )
    for spec in dbs.values():
        check(
            rows[spec["Service"]]["Mounts"],
            "Database has no persistent mount. Configure durable storage before project backup",
        )
    if not (repo / "config").exists():
        restic_run(opts, repo, "init")
    parents = snapshot_records(opts, repo, name)
    with tempfile.TemporaryDirectory(dir=repo.parent) as work:
        stage = Path(work)
        for folder in ("databases", "tls", "volumes", "runtime"):
            (stage / folder).mkdir(mode=0o700)
        info = dict(
            Format=1,
            Root=str(root),
            Project=name,
            Platform=platform.machine(),
            Release=active["Release"],
            Created=time.time_ns(),
            Volumes=sorted(volumes),
            Databases={},
            EnvMatched=stamp(root / ".env") == active["Env"],
        )
        snapshot_tls(active, stage / "tls")
        args = compose_args(root, {})
        images = sorted(set(active["Images"].values()))
        progress("Saving immutable Docker images")
        docker("image", "save", "-o", str(stage / "images.tar"), *images, timeout=7200)
        writers = sorted(set(rows) - {v["Service"] for v in dbs.values()})
        try:
            if writers:
                progress("Stopping application writers")
                docker(*args, "stop", *writers, timeout=240)
            for alias, spec in dbs.items():
                check(re.fullmatch("[A-Za-z0-9-]+", alias), "Invalid database alias")
                db = Database(root, dict(DB=spec, Alias=alias, Project=name), rows[spec["Service"]])
                progress("Exporting database " + alias)
                path = stage / "databases" / alias
                db.dump(path)
                db.validate(path)
                info["Databases"][alias] = dict(
                    Engine=db.engine, Version=db.version, Database=db.name, Checksum=checksum(path)
                )
            progress("Stopping the stack for consistent file and volume copies")
            docker(*args, "stop", timeout=240)
            for key, src in volumes.items():
                snapshot_copy_tree(src, stage / "volumes" / key)
            for item in (".env", "data", "images", "docker-compose.yaml"):
                snapshot_copy_tree(root / item, stage / "runtime" / item)
        finally:
            progress("Starting the original project and checking health")
            compose(root, root / "docker-compose.yaml", *UP, "--no-recreate")
            verify(root, root / "docker-compose.yaml", active["Images"], active["Checks"])
        (stage / "manifest.json").write_text(json.dumps(info))
        command = ["backup", "--json", "--host", name, "--tag", "golivex-v1," + reason]
        if parents and opts.get("Incremental"):
            command += ["--parent", parents[0]["id"]]
        else:
            command += ["--force"]
        progress("Encrypting and deduplicating snapshot")
        summary = json.loads(restic_run(opts, repo, *command, ".", cwd=stage).splitlines()[-1])
        key = summary["snapshot_id"]
    progress("Verifying encrypted repository data")
    restic_run(opts, repo, "check", "--read-data")
    progress(
        "Verified "
        + key
        + " · "
        + str(summary["total_bytes_processed"])
        + " bytes · added "
        + str(summary.get("data_added_packed", summary["data_added"]))
        + " bytes"
    )
    return key


def snapshot_manifest(stage, root, name):
    for folder in ("runtime", "runtime/images", "runtime/data", "volumes", "tls", "databases"):
        path = stage / folder
        check(path.is_dir() and not path.is_symlink(), "Invalid snapshot directory")
    for file in (
        "manifest.json",
        "runtime/.env",
        "runtime/docker-compose.yaml",
        "runtime/images/active.json",
        "images.tar",
    ):
        path = stage / file
        check(path.is_file() and not path.is_symlink(), "Invalid snapshot file")
    for folder in ("runtime/images", "tls", "databases"):
        check(not any(p.is_symlink() for p in (stage / folder).rglob("*")), "Unsafe control path")
    info = json.loads((stage / "manifest.json").read_text())
    check(
        info["Format"] == 1 and info["Project"] == name and info["Root"] == str(root),
        "Snapshot project or remote path mismatch",
    )
    check(info["Platform"] == platform.machine(), "Snapshot architecture differs from destination")
    runtime = stage / "runtime"
    active = json.loads((runtime / "images" / "active.json").read_text())
    check(
        active["Release"] == info["Release"]
        and digest((runtime / "docker-compose.yaml").read_text()) == active["Compose"],
        "Snapshot Compose mismatch",
    )
    check(not (runtime / "images" / "pending.json").exists(), "Snapshot contains an incomplete deployment")
    for alias, spec in info["Databases"].items():
        check(
            re.fullmatch("[A-Za-z0-9-]+", alias)
            and checksum(stage / "databases" / alias) == spec["Checksum"],
            "Database checksum mismatch",
        )
    check(
        sorted(p.name for p in (stage / "volumes").iterdir()) == info["Volumes"]
        and all(re.fullmatch("[a-f0-9]{64}", v) for v in info["Volumes"]),
        "Volume manifest mismatch",
    )
    return info, active


def snapshot_import_dbs(root, stage, info, active):
    result = []
    base = root / "backups"
    trusted(base, True)
    base.mkdir(exist_ok=True, mode=0o700)
    for alias, spec in info["Databases"].items():
        folder = base / alias
        trusted(folder, True)
        folder.mkdir(exist_ok=True, mode=0o700)
        created = datetime.datetime.fromtimestamp(info["Created"] / 1e9, datetime.timezone.utc)
        key = created.strftime("%Y-%m-%d_%H-%M-%S_%f%z") + "-" + secrets.token_hex(4)
        src = stage / "databases" / alias
        meta = dict(
            spec,
            ID=key,
            Created=created.isoformat(),
            Project=info["Project"],
            Filename="database.dump",
            Bytes=src.stat().st_size,
            Release=active["Release"],
            Reason="project-restore",
        )
        with tempfile.TemporaryDirectory(dir=folder) as temp:
            path = Path(temp)
            snapshot_copy_tree(src, path / "database.dump")
            write(path / "metadata.json", json.dumps(meta))
            write(path / "SHA256SUMS", meta["Checksum"] + "  database.dump\n")
            path.rename(folder / key)
        result.append(alias + " · " + key + " · review with glx db backup verify")
    return result or ["No database dumps in snapshot"]


def snapshot_load_images(stage, target):
    progress("Loading archived Docker images without registry pulls")
    docker("image", "load", "-i", str(stage / "images.tar"), timeout=7200)
    for image in set(target["Images"].values()):
        check(
            docker("image", "inspect", "-f", "{{.Id}}", image) == image, "Archived image identity mismatch"
        )
        docker("image", "tag", image, runtime_tag(image))


def snapshot_switch_volumes(root, folder, runner=False):
    rows = inventory_services(compose_args(root, {}))
    volumes = volume_paths(root, rows, runner)
    check(set(volumes) == {item.name for item in folder.iterdir()}, "Restored volume layout mismatch")
    for key, path in volumes.items():
        check((folder / key).is_dir() and not (folder / key).is_symlink(), "Unsafe volume folder")
        check(not any(row["State"]["Running"] for row in rows.values()), "Volume in use")
        for child in path.iterdir():
            if child.is_symlink() or not child.is_dir():
                child.unlink()
            else:
                shutil.rmtree(child)
        run = subprocess.run(
            ["cp", "-a", "--", str(folder / key) + "/.", path], capture_output=True, timeout=7200
        )
        check(run.returncode == 0, "Volume recovery failed")


def snapshot_rollback(root, domain):
    marker = root / ".glx-restore.json"
    state = json.loads(read(marker))
    check(re.fullmatch(r"\.glx-old-[0-9a-f]{16}", state["Folder"]), "Invalid recovery journal")
    folder = root / state["Folder"]
    trusted(folder, True)
    check(folder.is_dir(), "Missing recovery files")
    file = root / "docker-compose.yaml"
    if state["Phase"] == "activating" and file.exists():
        compose(root, file, "stop", timeout=240)
    for key in state["Paths"]:
        check(key in (".env", "images", "docker-compose.yaml", "data"), "Invalid recovery entry")
        dest = root / key
        if (folder / key).exists():
            if dest.exists():
                dest.rename(folder / ("failed-" + key))
            (folder / key).rename(dest)
        elif key in state["Absent"] and dest.exists():
            dest.rename(folder / ("failed-" + key))
    if state["Previous"]:
        old = json.loads(read(root / "images" / "active.json"))
        if state["Volumes"]:
            compose(root, file, "create", "--no-build", "--pull", "never", "--force-recreate", timeout=240)
            snapshot_switch_volumes(root, folder / "volumes")
        if state["Match"]:
            old["Env"] = stamp(root / ".env")
        restore(root, old, stage_compose(root, old), domain)
    elif state["Phase"] == "activating" and (folder / "failed-docker-compose.yaml").is_file():
        # A failed first install has no previous containers to restart.
        docker(
            "compose",
            "-p",
            compose_name(root, file),
            "--project-directory",
            str(root),
            "--env-file",
            str(folder / "failed-.env"),
            "-f",
            str(folder / "failed-docker-compose.yaml"),
            "rm",
            "-s",
            "-f",
            timeout=180,
        )
    marker.unlink()
    return dict(Report=["Previous state restored · retained diagnostics " + str(folder)])


def apply_project_snapshot(root, req, stage, previous):
    opts = req["Snapshot"]
    info, target = snapshot_manifest(stage, root, req["ProjectName"])
    part = opts.get("Only") or "full"
    check(part in ("full", "env", "data", "images", "databases"), "Unsupported restore component")
    if part == "databases":
        return dict(Report=snapshot_import_dbs(root, stage, info, target))
    if part == "images":
        snapshot_load_images(stage, target)
        return dict(Report=["Verified archived image IDs"])
    check(previous or part == "full", "Partial restore requires an existing deployment")
    check(not previous or opts["Replace"], "Existing project requires --replace")
    check(
        not previous or previous["Images"].keys() == target["Images"].keys(),
        "Service layout differs. Use an empty target",
    )
    check(
        part == "full" or target["Compose"] == previous["Compose"],
        "Partial restore requires matching Compose",
    )
    routes = target.get("Routes") or []
    if part != "full":
        target = dict(previous)
        routes = target.get("Routes") or []
    check(
        not opts.get("Offline")
        or all(r.get("TLS", "auto") != "auto" for r in routes + (previous.get("Routes") or [])),
        "Offline recovery requires manual, internal or HTTP routes",
    )
    if routes or previous.get("Routes"):
        trusted(CADDY, True)
        check(container(), "Start Caddy before restoration")
        candidate(read(SITE), dict(Domain=req["Domain"], Root=str(root), Routes=routes))
    if not previous:
        check(
            not docker(
                "ps",
                "-aq",
                "--filter",
                "label=com.docker.compose.project=" + compose_name(root, root / "docker-compose.yaml"),
            ),
            "Unmanaged containers use the destination project name",
        )
    if target.get("Bindings"):
        taken = inventory([str(root)])["Ports"]
        for identity, port in target["Bindings"].items():
            check(taken.get(port) in (None, identity), "Target port conflict on " + port)
    if not previous:
        check(
            not read(root / ".env")
            and not any((root / "data").iterdir())
            and not any((root / "images").iterdir()),
            "Destination contains unmanaged files. Use an empty prepared project",
        )
    if part == "full":
        snapshot_load_images(stage, target)
        for cert in (stage / "tls").iterdir():
            slot = cert.name
            folder = cert_directory(slot)
            trusted(folder, True)
            version = cert_version(folder, "live")
            meta = json.loads(read(cert / "meta.json"))
            check(
                not version or version == meta["Sum"], "Destination certificate differs. Reconcile manually"
            )
            if not version:
                payload = dict(
                    meta,
                    Slot=slot,
                    Expected="",
                    Chain=read(cert / "fullchain.pem"),
                    Key=read(cert / "privkey.pem"),
                    CA=read(cert / "ca.pem"),
                )
                certificates(dict(Action="cert-install", Cert=payload))
    runtime = stage / "runtime"
    paths = (
        [".env", "data", "images", "docker-compose.yaml"]
        if part == "full"
        else [".env" if part == "env" else "data"]
    )
    file = root / "docker-compose.yaml"
    if previous:
        rows = snapshot_rows(root, previous)
        volumes = volume_paths(root, rows)
        check(part == "env" or sorted(volumes) == info["Volumes"], "Volume layout differs")
    else:
        volumes = {}
    folder = root / (".glx-old-" + secrets.token_hex(8))
    folder.mkdir(mode=0o700)
    marker = root / ".glx-restore.json"
    state = dict(
        Folder=folder.name,
        Paths=paths,
        Previous=bool(previous),
        Match=previous.get("Env") == stamp(root / ".env"),
        Absent=[k for k in paths if not (root / k).exists()],
        Phase="staging",
        Volumes=False,
    )
    write(marker, json.dumps(state))
    try:
        if previous:
            progress("Stopping destination and retaining previous project files")
            compose(root, file, "stop", timeout=240)
            if volumes and part != "env":
                (folder / "volumes").mkdir(mode=0o700)
                for key, path in volumes.items():
                    snapshot_copy_tree(path, folder / "volumes" / key)
                state["Volumes"] = True
                write(marker, json.dumps(state))
        for key in paths:
            if (root / key).exists():
                (root / key).rename(folder / key)
            (runtime / key).rename(root / key)
        if part == "full" and info["EnvMatched"]:
            target["Env"] = stamp(root / ".env")
        if part == "env":
            target["Env"] = (
                stamp(root / ".env")
                if info["EnvMatched"] and info["Release"] == target["Release"]
                else "changed"
            )
        stage_compose(root, target)
        compose(root, file, "config", "--quiet")
        state["Phase"] = "activating"
        write(marker, json.dumps(state))
        if info["Volumes"] and part != "env":
            compose(root, file, "create", "--no-build", "--pull", "never", "--force-recreate", timeout=300)
            snapshot_switch_volumes(root, stage / "volumes")
        progress("Starting restored stack and checking service health")
        restore(root, target, file, req["Domain"])
        if previous.get("Routes") and not routes:
            proxy_change(dict(Domain=req["Domain"], Root=str(root), Routes=[]))
        marker.unlink()
    except Exception as exc:
        try:
            snapshot_rollback(root, req["Domain"])
        except Exception:
            raise Failure(
                "Recovery incomplete. Inspect the protected journal and use glx restore PROJECT --abort"
            )
        raise Failure(
            "Restore failed. Previous files recovered and previous deployment restarted if present"
        ) from exc
    return dict(
        Report=["Restored " + part + " · " + target["Release"], "Previous files retained in " + str(folder)]
    )


def snapshot_timer(root, req, revision):
    opts = req["Snapshot"]
    action = opts["Action"]
    name = "glx-project-" + digest(str(root))[:20]
    script = root / (name + ".py")
    base = Path("/etc/systemd/system")
    timer = base / (name + ".timer")
    unit = base / (name + ".service")
    keyfile = root / (name + ".json")
    if action == "status":
        report = subprocess.run(
            ["systemctl", "show", timer.name, "-p", "ActiveState", "-p", "NextElapseUSecRealtime"],
            capture_output=True,
            text=True,
        )
        return dict(Report=[report.stdout or "Timer unavailable"])
    if req["Dry"]:
        return dict(
            Revision=revision,
            Report=[action + " " + timer.name]
            + (
                [
                    "Daily downtime at "
                    + opts["Schedule"]
                    + " "
                    + opts["Timezone"]
                    + " · keep "
                    + str(opts["Keep"]),
                    "Stores passphrase and optional S3 credentials in a root-only file on the server",
                ]
                if action == "enable"
                else []
            ),
        )
    if action == "enable":
        check(
            re.fullmatch(r"(?:[01]\d|2[0-3]):[0-5]\d", opts["Schedule"])
            and re.fullmatch("[a-zA-Z0-9_+/-]+", opts["Timezone"]),
            "Invalid daily schedule",
        )
        ZoneInfo(opts["Timezone"])
        task = dict(
            Action="snapshot",
            Root=str(root),
            ProjectName=req["ProjectName"],
            Databases=req.get("Databases"),
            Snapshot=dict(opts, Action="scheduled", Incremental=True),
            Dry=False,
        )
        write(keyfile, json.dumps(task))
        source = globals()["helper"].decode().rsplit("\nserve()", 1)[0]
        write(
            script,
            source
            + "\nos.umask(0o077)\nproject_snapshot(json.loads(read(Path("
            + repr(str(keyfile))
            + "))),None)\n",
        )
        write(
            unit,
            f"""[Unit]
Description=GoLiveX encrypted project backup
After=docker.service
[Service]
Type=oneshot
UMask=0077
ExecStart=/usr/bin/python3 -I {script}
""",
            0o644,
        )
        write(
            timer,
            f"""[Unit]
Description=GoLiveX scheduled project backup
[Timer]
OnCalendar=*-*-* {opts["Schedule"]}:00 {opts["Timezone"]}
Persistent=false
[Install]
WantedBy=timers.target
""",
            0o644,
        )
    else:
        run_db(["systemctl", "disable", "--now", timer.name])
        for path in (script, keyfile, unit, timer):
            path.unlink(missing_ok=True)
    run_db(["systemctl", "daemon-reload"])
    if action == "enable":
        run_db(["systemctl", "enable", timer.name])
        run_db(["systemctl", "restart", timer.name])
    return dict(Report=[timer.name + " · " + action])


def project_snapshot(req, stream):
    root = Path(req["Root"])
    opts = req["Snapshot"]
    action = opts["Action"]
    name = req["ProjectName"]
    trusted(root.parent, True)
    trusted(root, True)
    check(root.is_dir(), "Prepare the server with glx setup first")
    store = root / ".glx-snapshots"
    repo = store / "repo"
    external = opts.get("Repository")
    marker = root / ".glx-restore.json"
    for folder in (store, repo, root / "data", root / "images"):
        trusted(folder, True)
    with lock(root):
        if action == "abort":
            check(marker.is_file(), "No interrupted restoration")
            revision = digest(read(marker))
            if req["Dry"]:
                return dict(
                    Revision=revision,
                    Active="ABORT " + name,
                    Report=["Reinstate previous project files and services"],
                )
            check(req["Expected"] == revision, "Journal changed")
            return snapshot_rollback(root, req["Domain"])
        check(not marker.exists(), "Interrupted restore. Run glx restore PROJECT --abort")
        for path in (root / "data", root / "images"):
            check(path.is_dir(), "Run glx setup first")
        if action not in ("status", "disable"):
            check(
                len(opts["Password"]) >= 16 and shutil.which("restic"),
                "Install Restic 0.18+ and set GLX_BACKUP_PASSWORD",
            )
            version = subprocess.run(
                ["restic", "version"], capture_output=True, text=True, timeout=10
            ).stdout
            match = re.match(r"restic (\d+)\.(\d+)", version)
            check(
                match and tuple(map(int, match.groups())) >= (0, 18),
                "Upgrade Restic to 0.18+ on the server",
            )
        if external:
            check(
                re.fullmatch(r"s3:https://[A-Za-z0-9.:-]+/[a-zA-Z0-9._/-]+", external),
                "Invalid external repository",
            )
            external = external.rstrip("/") + "/" + name
        revision = digest(
            str(
                [
                    stamp(root / "images" / "active.json"),
                    stamp(root / ".env"),
                    stamp(root / "docker-compose.yaml"),
                    stamp(root / "data"),
                ]
            )
        )
        if action not in ("scheduled",) and not req["Dry"]:
            check(req.get("Expected") == revision, "Project changed. Review again")
        if action in ("enable", "disable", "status"):
            if action == "enable":
                snapshot_rows(root, snapshot_active(root))
                snapshot_records(opts, repo, name)
                if external:
                    snapshot_records(opts, external, name)
            return snapshot_timer(root, req, revision)
        if action == "init":
            check(external, "External repository required")
            if req["Dry"]:
                return dict(Revision=revision, Report=["Initialize encrypted repository " + external])
            restic_run(opts, external, "init")
            return dict(Report=["Initialized " + external])
        if action == "list":
            return dict(
                Report=[
                    m["id"] + " · " + m["time"] + " · " + ",".join(m["tags"])
                    for m in snapshot_records(opts, external or repo, name)
                ]
                or ["No snapshots"]
            )
        if action in ("create", "migrate", "scheduled"):
            active = snapshot_active(root)
            if external:
                snapshot_records(opts, external, name)
            if req["Dry"]:
                rows = snapshot_rows(root, active)
                vols = volume_paths(root, rows)
                for spec in (req.get("Databases") or {}).values():
                    check(
                        spec["Service"] in rows and rows[spec["Service"]]["Mounts"],
                        "Database needs an active persistent mount",
                    )
                snapshot_records(opts, repo, name)
                return dict(
                    Revision=revision,
                    Report=[
                        "Encrypted snapshot · downtime for " + ", ".join(sorted(rows)),
                        "Includes data/, "
                        + str(len(vols))
                        + " Docker volumes, .env, release history, active images, manual TLS and databases: "
                        + ", ".join(req.get("Databases") or {}),
                        "Free space "
                        + str(shutil.disk_usage(root).free)
                        + " bytes · stop external writers separately",
                    ],
                )
            store.mkdir(mode=0o700, exist_ok=True)
            reason = "scheduled" if action == "scheduled" else "manual"
            key = capture_project(root, req, repo, active, reason)
            report = ["Snapshot " + key]
            if external:
                report.append("External snapshot " + snapshot_copy(opts, repo, external, name, key))
            if action == "scheduled" and opts["Keep"]:
                restic_run(
                    opts,
                    repo,
                    "forget",
                    "--host",
                    name,
                    "--tag",
                    "scheduled",
                    "--group-by",
                    "host",
                    "--keep-last",
                    str(opts["Keep"]),
                    "--prune",
                )
            if action == "migrate":
                snapshot_export(root, opts, repo, name, key)
            return dict(BackupID=key, Report=report)
        source = external if external and action in ("verify", "restore", "fetch") else repo
        if action in ("restore", "destination"):
            previous = snapshot_active(root)
            part = opts.get("Only") or "full"
            if part in ("full", "data", "env"):
                check(not previous or opts["Replace"], "Destination already deployed. Review --replace")
            if action == "destination":
                if not previous:
                    check(
                        not read(root / ".env")
                        and not any((root / "data").iterdir())
                        and not any((root / "images").iterdir()),
                        "Destination contains unmanaged files",
                    )
                return dict(
                    Report=["Destination prepared · " + ("replacement" if previous else "new project")]
                )
        if opts.get("ID"):
            record = snapshot_pick(opts, source, name, opts["ID"])
            key = record["id"]
        else:
            check(action == "restore" and opts["Size"] > 0, "Select a snapshot or encrypted file")
            key = ""
        if action == "verify":
            if req["Dry"]:
                return dict(Revision=revision, Report=["Verify all repository data and materialize " + key])
            restic_run(opts, source, "check", "--read-data")
        if action == "download":
            cached = store / (key + ".glx")
            trusted(cached)
            if req["Dry"]:
                return dict(
                    Revision=revision,
                    BackupID=key,
                    ArchiveBytes=cached.stat().st_size if cached.exists() else 0,
                    Checksum=checksum(cached) if cached.exists() else "",
                    Report=["Export standalone encrypted snapshot " + key],
                )
            file = snapshot_export(root, opts, repo, name, key)
            try:
                with file.open("rb") as src:
                    backup_stream(src, None, file.stat().st_size)
                return dict(Checksum=checksum(file))
            finally:
                file.unlink(missing_ok=True)
        if req["Dry"]:
            confirm = {
                "restore": "RESTORE " + name + "/" + part if action == "restore" else "",
                "delete": "DELETE " + key,
            }.get(action, "")
            report = [action + " " + (key or opts["Sum"])]
            if action == "restore":
                report.append(
                    "Component "
                    + part
                    + " · "
                    + (
                        "downtime and replacement"
                        if previous and part in ("full", "env", "data")
                        else "stage and verify before activation"
                    )
                )
                if part == "databases":
                    report.append(
                        "Extracts unencrypted protected dumps to the database backup store. No live database changes"
                    )
            return dict(Revision=revision, Active=confirm, Report=report)
        if action == "delete":
            restic_run(opts, repo, "forget", key, "--prune")
            (store / (key + ".glx")).unlink(missing_ok=True)
            return dict(Report=["Removed " + key])
        if action in ("copy", "fetch"):
            dest = repo if action == "fetch" else external
            if action == "fetch" and not (repo / "config").exists():
                store.mkdir(exist_ok=True, mode=0o700)
                restic_run(opts, repo, "init", "--from-repo", external, "--copy-chunker-params")
            return dict(Report=["Copied " + snapshot_copy(opts, source, dest, name, key)])
        check(action in ("restore", "verify"), "Unknown snapshot action")
        with tempfile.TemporaryDirectory(dir=root) as work:
            temp = Path(work)
            if not key:
                check(shutil.disk_usage(root).free > opts["Size"] * 2, "Insufficient staging space")
                file = temp / "input.glx"
                with file.open("wb") as target:
                    backup_stream(stream, target, opts["Size"])
                check(checksum(file) == opts["Sum"], "Transfer checksum mismatch")
                source = temp / "repo"
                unpack_snapshot(file, source)
                records = snapshot_records(opts, source, name)
                check(len(records) == 1, "Wrong project or invalid archive")
                record = records[0]
                key = record["id"]
            check(
                shutil.disk_usage(root).free
                > record.get("summary", {}).get("total_bytes_processed", 0) + (32 << 20),
                "Insufficient restore space",
            )
            stage = temp / "stage"
            progress("Restoring to isolated staging and verifying files")
            restic_run(opts, source, "restore", key, "--target", stage, "--verify")
            if action == "verify":
                snapshot_manifest(stage, root, name)
                return dict(Report=["Verified snapshot " + key])
            return apply_project_snapshot(root, req, stage, previous)
