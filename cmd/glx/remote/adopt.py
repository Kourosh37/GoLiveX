"""One-host, explicit migration. Never execute source scripts or Compose files."""

import stat

if __name__ != "__main__":
    from deploy import (
        Path,
        Failure,
        check,
        compose_name,
        contextlib,
        dependency,
        digest,
        docker,
        environment,
        json,
        listeners,
        lock,
        os,
        progress,
        read,
        re,
        shutil,
        stamp,
        stats,
        subprocess,
        trusted,
        write,
    )


def legacy_inventory():
    result = {}
    if not shutil.which("docker"):
        return result
    ids = docker("ps", "-aq", "--no-trunc").split()
    check(len(ids) <= 512, "Inventory exceeds 512 containers")
    for start in range(0, len(ids), 32):
        for row in json.loads(
            docker("inspect", "--type", "container", *ids[start : start + 32])
        ):
            labels = row["Config"]["Labels"] or {}
            policy = row["HostConfig"]["RestartPolicy"]
            restart = policy["Name"] or "no"
            if restart == "on-failure" and policy["MaximumRetryCount"]:
                restart += ":" + str(policy["MaximumRetryCount"])
            result[row["Name"].lstrip("/")] = dict(
                cid=row["Id"],
                id=row["Image"],
                image=row["Config"]["Image"],
                networks=sorted((row["NetworkSettings"].get("Networks") or {}).keys()),
                ephemeral=labels.get("com.docker.compose.service") == "cache"
                and "redis" in row["Config"]["Image"]
                and any(
                    "--save ''" in x and "--appendonly no" in x
                    for x in row["Config"].get("Cmd") or []
                ),
                project=labels.get("com.docker.compose.project", ""),
                service=labels.get("com.docker.compose.service", ""),
                directory=labels.get("com.docker.compose.project.working_dir", ""),
                status=row["State"]["Status"],
                exit_code=row["State"]["ExitCode"],
                restart=restart,
                # Docker may reorder mounts between inspect calls. Keep the
                # source-to-target mapping so swaps still invalidate a plan.
                mounts=sorted(m["Source"] for m in row["Mounts"] if m.get("Source")),
                mountBindings=sorted(
                    (m.get("Source", ""), m["Destination"], m["Type"], m.get("RW"))
                    for m in row["Mounts"]
                ),
                volumeDestinations={
                    m["Destination"]: m["Name"] for m in row["Mounts"] if m.get("Name")
                },
                volumes=sorted(m["Name"] for m in row["Mounts"] if m.get("Name")),
                ports=sorted(
                    {
                        b["HostPort"]
                        for entries in (
                            row["NetworkSettings"].get("Ports") or {}
                        ).values()
                        for b in entries or []
                    }
                ),
            )
    return result


def legacy_scan():
    rows = ["Listening ports: " + ", ".join(sorted(listeners()))]
    if shutil.which("systemctl"):
        services = subprocess.run(
            [
                "systemctl",
                "list-units",
                "--type=service",
                "--state=running",
                "--plain",
                "--no-legend",
                "--no-pager",
            ],
            capture_output=True,
            timeout=15,
        )
        if not services.returncode:
            rows.append(
                "External services (manual): "
                + ", ".join(
                    line.split()[0]
                    for line in services.stdout.decode().splitlines()
                    if line.strip()
                )
            )
    if not shutil.which("docker"):
        rows.append("Docker unavailable. Review glx setup before adoption.")
    for name, item in sorted(legacy_inventory().items()):
        rows.append(
            name
            + " "
            + json.dumps(
                {k: v for k, v in item.items() if k != "cid"}, ensure_ascii=True
            )
        )
    rows.append(
        "Select exact names in projects.<name>.adopt. Review all mounts, external writers and proxy routes. See docs/adoption.md"
    )
    return dict(Report=rows)


def prepare_inventory():
    rows = legacy_inventory()
    meta = dict(containers=rows, internal={}, sources={})
    report = []
    for row in rows.values():
        folder = row["directory"]
        if (
            folder in meta["sources"]
            or folder == "/opt/caddy"
            or not re.fullmatch(r"/(opt|srv)/[a-zA-Z0-9][a-zA-Z0-9_.-]*", folder)
        ):
            continue
        base = Path(folder)
        try:
            for path in (base.parent, base, base / "data"):
                trusted(path, True)
            if not base.is_dir() or (base / "images" / "active.json").exists():
                continue
            children = (
                sorted(path.name for path in (base / "data").iterdir())
                if (base / "data").exists()
                else []
            )
            check(len(children) <= 1024, "Too many legacy data entries")
            meta["sources"][folder] = dict(env=(base / ".env").is_file(), data=children)
        except (ValueError, OSError):
            continue
    ids = docker("network", "ls", "--filter", "driver=bridge", "-q").split()
    check(len(ids) <= 512, "Too many Docker networks")
    for start in range(0, len(ids), 32):
        for network in json.loads(
            docker("network", "inspect", *ids[start : start + 32])
        ):
            meta["internal"][network["Name"]] = network["Internal"]
    if any(row["directory"] == "/opt/caddy" for row in rows.values()):
        report.append(
            "Preserve external Caddy, its certificates and its upstream networks. Verify private routes after cutover."
        )
    return dict(Metadata=meta, Report=report)


def legacy_directory(item, source):
    if source.startswith("volume:"):
        name = source[7:]
        check(re.fullmatch("[a-zA-Z0-9][a-zA-Z0-9_.-]*", name), "Invalid volume")
        volume = json.loads(docker("volume", "inspect", name))[0]
        check(
            volume["Driver"] == "local" and not volume.get("Options"),
            "Only local Docker volumes are supported",
        )
        path = Path(volume["Mountpoint"])
    else:
        check(re.fullmatch("[a-zA-Z0-9][a-zA-Z0-9_.-]*", source), "Invalid data source")
        base = Path(item["Root"]) / "data"
        trusted(base, True)
        path = base / source
    check(
        path.is_absolute() and path.is_dir() and path.resolve() == path,
        "Missing or linked data source",
    )
    return path


def overlaps(a, b):
    return a == b or a in b.parents or b in a.parents


def adoption_plan(targets, inventory, mode):
    containers = {}
    copies = []
    envs = {}
    stamps = []
    report = []
    free_ram = stats()[1] >> 20
    report.append(
        f"Available RAM {free_ram} MiB · sequential recreate · automatic cold backup of mapped data and source configuration"
    )
    if free_ram < 512:
        report.append(
            "Low available memory. Do not run both stacks concurrently. Check application limits."
        )
    required = {}
    for t in reversed(targets):
        root = Path(t["Root"])
        a = t["Legacy"]
        old = Path(a["Root"])
        trusted(old.parent, True)
        trusted(old, True)
        for config in (old / ".env", old / "docker-compose.yaml"):
            trusted(config)
            check(
                not config.exists() or config.stat().st_size <= 4 * 1024 * 1024,
                "Oversized legacy configuration",
            )
        check(
            (root / "data").stat().st_dev == root.stat().st_dev,
            "Use one filesystem for backup and destination",
        )
        check(
            old.is_dir() and not (old / "images" / "active.json").exists(),
            "Expected an unmanaged legacy directory",
        )
        check(
            not (root / ".glx-adoption-backup").exists()
            and not (root / ".glx-adoption-backup").is_symlink(),
            "Backup destination occupied",
        )
        check(
            not (old / "images" / ".pending.json").exists(),
            "Resolve interrupted legacy release first",
        )
        for network in t.get("External") or []:
            check(
                any(
                    network in row.get("networks", [])
                    for row in inventory.values()
                    if row.get("directory") == str(old)
                ),
                "Missing legacy network " + network,
            )
        check(not any((root / "data").iterdir()), "Use an empty GLX data directory")
        check(
            not any(
                (root / f).exists()
                for f in (
                    "docker-compose.yaml",
                    "images/pending.json",
                    "images/active.json",
                    ".glx-restore.json",
                )
            ),
            "Use a fresh GLX destination",
        )
        check(
            not any(
                row["project"] == compose_name(root, root / "docker-compose.yaml")
                for row in inventory.values()
            ),
            "GLX project identity already occupied",
        )
        report.append(f"{t['Name']}: {old} -> {root}")
        env = root / ".env"
        contents = read(env)
        if a["Env"]:
            check(
                not env.exists() or env.stat().st_mode & 0o077 == 0,
                "Restrict target .env to 0600",
            )
            src = old / ".env"
            check(
                src.is_file() and src.stat().st_size <= 1048576,
                "Missing or oversized legacy .env",
            )
            before = stamp(src)
            text = read(src)
            check(
                stamp(src) == before
                and (contents == text or (not contents and mode != "copy")),
                "Legacy or destination .env changed",
            )
            stamps.append(before)
            if not contents:
                envs[env] = text
            check(
                not any(line.startswith("COMPOSE_") for line in text.splitlines()),
                "Review COMPOSE_* controls before importing server .env",
            )
            contents = text
            report.append("  Import server .env privately (0600)")
        else:
            stamps.append(stamp(env))
        environment(contents, t)
        if a["Manual"]:
            report.append("  MANUAL: stop and disable all legacy writers before apply")
        for name in a["Containers"] or []:
            row = inventory.get(name)
            check(
                row
                and name not in containers
                and not re.fullmatch("glx[0-9a-f]{20}", row["project"])
                and row.get("directory") != "/opt/caddy"
                and name != "glx-caddy"
                and "/opt/caddy" not in [str(Path(m).parent) for m in row["mounts"]],
                "Unknown, duplicate or managed container: " + name,
            )
            check(
                row["status"] in ("running", "exited", "created"),
                "Unstable legacy container: " + name,
            )
            containers[name] = row
            report.append(
                "  Disable restart and stop "
                + name
                + " "
                + row["cid"][:12]
                + " · mounts "
                + json.dumps(row["mounts"])
            )
        selected = [containers[n] for n in a["Containers"] or []]
        for service, image in (t.get("Pinned") or {}).items():
            check(
                any(
                    row.get("service") == service and row.get("id") == image
                    for row in selected
                ),
                "Pinned legacy image changed for " + service,
            )
        known = {"volume:" + v for row in selected for v in row["volumes"]}
        data = old / "data"
        trusted(data, True)
        if data.exists():
            known.update(p.name for p in data.iterdir())
        excluded = set(a.get("Exclude") or [])
        mapped = set((a["Data"] or {}).values())
        missing = known - mapped - excluded
        check(
            not missing,
            "Map or explicitly exclude legacy data: " + json.dumps(sorted(missing)),
        )
        check(not mapped & excluded, "Conflicting data and exclude entries")
        for value in sorted(excluded):
            report.append("  Leave at source: " + value)
        for dst, source in sorted((a["Data"] or {}).items()):
            check(
                re.fullmatch("[a-zA-Z0-9][a-zA-Z0-9_.-]*", dst), "Invalid destination"
            )
            path = legacy_directory(a, source)
            check(
                all(not overlaps(path, other) for other, _ in copies),
                "Duplicate or overlapping source",
            )
            check(
                a["Manual"]
                or any(
                    overlaps(Path(m), path) for row in selected for m in row["mounts"]
                ),
                "Select the container mounting " + source,
            )
            if source.startswith("volume:"):
                check(source in known, "Select the owner of the named volume")
            usage = subprocess.run(
                ["du", "-sx", "--block-size=1", "--", str(path)], capture_output=True
            )
            check(usage.returncode == 0, "Unable to measure data size")
            size = int(usage.stdout.split()[0])
            device = (root / "data").stat().st_dev
            required[device] = required.get(device, 0) + size * 2
            check(
                required[device] + 16 * 1024 * 1024
                < shutil.disk_usage(root / "data").free,
                "Insufficient space for backup and data copy",
            )
            copies.append((path, root / "data" / dst))
            stamps.append(path.stat().st_ino)
            report.append(f"  Copy {size} bytes · {path} -> {root}/data/{dst}")
    projects = {row["project"] for row in containers.values() if row["project"]}
    for name, row in inventory.items():
        if name not in containers and row["project"] in projects:
            report.append("  Same Compose project, left untouched: " + name)
        for m in row["mounts"]:
            check(
                not any(overlaps(Path(m), Path(t["Root"])) for t in targets),
                "Destination exposed to container " + name,
            )
            if name not in containers:
                check(
                    not any(overlaps(Path(m), path) for path, _ in copies),
                    "Shared source also mounted by " + name,
                )
    revision = digest(
        json.dumps(
            [targets, containers, stamps, [(str(s), str(d)) for s, d in copies]],
            sort_keys=True,
        )
    )
    return dict(Revision=revision, Report=report), containers, copies, envs


def legacy_restore(containers):
    for name, row in reversed(list(containers.items())):
        docker("update", "--restart=" + row["restart"], row["cid"])
        if row["status"] == "running":
            docker("start", row["cid"], timeout=120)


def copy_legacy(src, dst):
    # Reject links and special files even inside container-owned trees.
    def fail(_):
        raise Failure("Cannot inspect legacy data")

    for base, dirs, files in os.walk(src, onerror=fail):
        for name in dirs + files:
            path = Path(base) / name
            mode = path.lstat().st_mode
            check(
                (stat.S_ISDIR(mode) or stat.S_ISREG(mode))
                and not os.path.ismount(path),
                "Legacy data contains links, mounts or special files. Use a reviewed export",
            )
    check(not dst.exists() and not dst.is_symlink(), "Data destination changed")
    result = subprocess.run(["cp", "-a", "--", str(src), str(dst)], capture_output=True)
    check(result.returncode == 0, "Data copy failed. Check free space and permissions")


def adoption_locked(req, roots):
    mode = req["Mode"]
    markers = [r / "images" / "adoption.json" for r in roots]
    records = [json.loads(read(m) or "{}") for m in markers]
    state = records[0]

    def save(phase):
        state["phase"] = phase
        for marker in reversed(markers) if phase in ("complete", "copied") else markers:
            write(marker, json.dumps(state))

    if mode == "status":
        if state:
            check(
                state["roots"] == list(map(str, roots)),
                "Use the original project group",
            )
        return dict(
            Revision=state.get("id", ""),
            Report=[
                str(r) + " · " + record.get("phase", "no journal")
                for r, record in zip(roots, records)
            ],
        )
    if mode in ("plan", "stage", "copy"):
        check(not any(records), "Existing adoption journal. Check glx adopt status")
        preview, containers, copies, envs = adoption_plan(
            req["Targets"], legacy_inventory(), mode
        )
        if mode == "plan":
            return preview
        check(
            req["Expected"] == preview["Revision"],
            "Legacy state changed. Re-run adoption plan",
        )
        if mode == "stage":
            for path, text in envs.items():
                write(path, text)
            return {}
        state = dict(
            id=req["Expected"], roots=list(map(str, roots)), containers=containers
        )
        save("stopping")
        try:
            for name, row in containers.items():
                progress("Stopping " + name)
                docker("update", "--restart=no", row["cid"])
                if row["status"] == "running":
                    docker("stop", "--time", "90", row["cid"], timeout=120)
            inventory = legacy_inventory()
            for name, row in containers.items():
                current = inventory.get(name, {})
                check(
                    current.get("cid") == row["cid"]
                    and current["status"] in ("exited", "created")
                    and current["restart"] == "no"
                    and (row["status"] != "running" or current["exit_code"] != 137),
                    "Legacy service changed, restarted or was killed",
                )
            for t in req["Targets"]:
                root = Path(t["Root"])
                old = Path(t["Legacy"]["Root"])
                vault = root / ".glx-adoption-backup"
                vault.mkdir(mode=0o700)
                (vault / "data").mkdir(mode=0o700)
                for name in (".env", "docker-compose.yaml"):
                    if (old / name).is_file():
                        write(vault / name, read(old / name))
            for src, dst in copies:
                check(
                    not any(
                        overlaps(Path(m), src)
                        for row in inventory.values()
                        if row["status"] == "running"
                        for m in row["mounts"]
                    ),
                    "Source still mounted by running service",
                )
                backup = dst.parent.parent / ".glx-adoption-backup" / "data" / dst.name
                progress("Cold backup " + str(src))
                copy_legacy(src, backup)
                progress("Copying " + str(src))
                copy_legacy(backup, dst)
            for root in roots:
                write(root / ".glx-adoption-backup" / "complete", state["id"])
        except Exception as exc:
            legacy_restore(containers)
            save("restored")
            raise Failure(
                "Cutover failed. Legacy restart settings restored. Inspect data and choose fresh targets"
            ) from exc
        save("copied")
        return dict(
            Report=["Data copied. Legacy containers retained and restart disabled."]
        )
    check(
        state
        and state["roots"] == list(map(str, roots))
        and state["id"] == req["Expected"]
        and all(not rec or rec["id"] == state["id"] for rec in records),
        "Use the original project group",
    )
    if mode == "rollback":
        check(
            state["phase"] in ("copied", "rolling-back"),
            "Only an unfinished activation can be reverted",
        )
        inventory = legacy_inventory()
        owned = []
        for r in reversed(roots):
            check(
                read(r / ".glx-adoption-backup" / "complete") == state["id"],
                "Missing complete cold backup",
            )
            releases = [
                json.loads(
                    read(r / "images" / file)
                    or read(r / ".glx-adoption-backup" / file)
                    or "{}"
                )
                for file in ("active.json", "pending.json")
            ]
            check(
                not any(rec.get("Routes") for rec in releases),
                "Review managed proxy routes before recovery",
            )
            for row in inventory.values():
                if row["project"] != compose_name(r, r / "docker-compose.yaml"):
                    continue
                check(
                    row["directory"] == str(r)
                    and any(
                        (rec.get("Images") or {}).get(row["service"]) == row["id"]
                        for rec in releases
                    ),
                    "Unexpected GLX container. Review manually",
                )
                owned.append(row)
        check(
            all(
                inventory.get(n, {}).get("cid") == row["cid"]
                for n, row in state["containers"].items()
            ),
            "Legacy containers changed",
        )
        save("rolling-back")
        for row in owned:
            docker("update", "--restart=no", row["cid"])
            if row["status"] == "running":
                docker("stop", "--time", "90", row["cid"], timeout=120)
        fresh = legacy_inventory()
        check(
            all(
                row["status"] in ("created", "exited")
                for row in fresh.values()
                if row["project"]
                in {compose_name(r, r / "docker-compose.yaml") for r in roots}
            ),
            "GLX services still running",
        )
        for r in roots:
            for file in ("active.json", "pending.json"):
                path = r / "images" / file
                if path.exists():
                    path.rename(r / ".glx-adoption-backup" / file)
        legacy_restore(state["containers"])
        save("restored")
        return dict(
            Report=[
                "Legacy containers restored. GLX data retained separately. Check traffic and reconcile writes."
            ]
        )
    if mode == "abort":
        check(
            state["phase"] not in ("complete", "restored", "rolling-back"),
            "Adoption closed or rollback in progress",
        )
        for r in roots:
            check(
                not any(
                    (r / f).exists()
                    for f in (
                        "images/active.json",
                        "images/pending.json",
                        "docker-compose.yaml",
                    )
                )
                and not docker(
                    "ps",
                    "-aq",
                    "--filter",
                    "label=com.docker.compose.project="
                    + compose_name(r, r / "docker-compose.yaml"),
                ),
                "GLX activation detected. Reconcile releases before restarting legacy writers",
            )
        save("recovering")
        legacy_restore(state["containers"])
        save("restored")
        return dict(
            Report=[
                "Legacy restart settings restored. Staged data retained. Use fresh targets for a new attempt."
            ]
        )
    check(
        state["phase"] == "copied"
        and all(rec.get("phase") in ("copied", "complete") for rec in records),
        "Copy incomplete or adoption closed",
    )
    inventory = legacy_inventory()
    for name, row in state["containers"].items():
        current = inventory.get(name, {})
        check(
            current.get("cid") == row["cid"]
            and current["status"] in ("exited", "created")
            and current["restart"] == "no",
            "Check legacy writers before resuming",
        )
    if mode == "retry":
        return {}
    check(mode == "finish", "Unknown adoption action")
    for root in roots:
        dependency(root)
    save("complete")
    return dict(
        Report=["GLX releases verified. Review traffic before retiring legacy files."]
    )


def adopt_action(req):
    if req["Mode"] == "prepare":
        return prepare_inventory()
    if req["Mode"] == "scan":
        return legacy_scan()
    if req["Mode"] in ("plan", "stage", "copy"):
        for t in req["Targets"]:
            old = Path(t["Legacy"]["Root"])
            check(
                re.fullmatch(r"/(opt|srv)/[a-zA-Z0-9][a-zA-Z0-9_.-]*", str(old))
                and old != Path("/opt/caddy")
                and all(str(old) != x["Root"] for x in req["Targets"]),
                "Choose a separate legacy root",
            )
            check(
                bool(t["Legacy"]["Containers"]) != t["Legacy"]["Manual"],
                "Missing source selection",
            )
    roots = [Path(t["Root"]) for t in req["Targets"]]
    check(roots and len(set(roots)) == len(roots), "Expected distinct projects")
    with contextlib.ExitStack() as stack:
        for root in sorted(roots):
            check(
                re.fullmatch("/opt/[a-zA-Z0-9][a-zA-Z0-9_.-]*", str(root))
                and root != Path("/opt/caddy"),
                "Invalid GLX target",
            )
            for folder in (root.parent, root, root / "images", root / "data"):
                trusted(folder, True)
                check(folder.is_dir(), "Run glx setup for fresh targets first")
            stack.enter_context(lock(root))
        return adoption_locked(req, roots)
