"""Portable cold backups of managed stacks. The client authenticates the
entire encrypted stream before sending trusted content to this helper."""
import ipaddress
import signal

if __name__ != "__main__":
    from deploy import (Path, json, os, re, secrets, contextlib, platform, subprocess, shutil,
                        tempfile, trusted, write, read, stamp, digest, docker, compose, compose_name,
                        progress, check, Failure, lock, UP, verify, runtime_tag, candidate, routed,
                        container, CADDY, NETWORK, BEGIN, setup_runner, stage_path)
    from operations import backup_stream, checksum, inventory_services, compose_args
    from snapshot import snapshot_active, snapshot_copy_tree, volume_paths, snapshot_switch_volumes


def recovery_roots(req, base):
    roots = [Path(p) for p in req["Roots"]]
    check(roots and len(set(roots)) == len(roots), "Select distinct projects")
    for root in roots:
        check(root.parent == base and re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_.-]*", root.name)
              and root.name != "caddy", "Invalid recovery path")
        trusted(root, True)
    return roots


def recovery_tar(directory, archive, extract=False):
    mode = "-xf" if extract else "-cf"
    args = ["tar", "--acls", "--xattrs", "--numeric-owner", "-C", str(directory), mode, str(archive)]
    if not extract:
        args.append(".")
    proc = subprocess.run(args, stdin=subprocess.DEVNULL, capture_output=True, timeout=21600)
    check(proc.returncode == 0, "Recovery archive failed. Check storage and file permissions")


def cold_backup(req, roots, stage):
    records, volumes, images, tags = {}, {}, set(), {}
    proxy = req["Recovery"]["Proxy"]
    missing = {}
    with contextlib.ExitStack() as locks:
        for root in roots:
            check(root.is_dir(), "Missing project "+root.name)
            locks.enter_context(lock(root))
            trusted(root/"images", True)
            check(not read(root/".glx-restore.json"), "Resolve interrupted restore first")
            active = snapshot_active(root)
            check(active and active["Env"] == stamp(root/".env"), "Missing or changed deployment "+root.name)
            check(proxy or not active.get("Routes"), "Choose the profile managing the Caddy routes")
            file = root/"docker-compose.yaml"
            rows = inventory_services(compose_args(root, {}))
            check(set(rows) == set(active["Images"]), "Service layout changed in "+root.name)
            verify(root, file, active["Images"], active["Checks"])
            runner = json.loads(read(root/".glx-hub.json") or "{}").get("Runner")
            volumes[root] = volume_paths(root, rows, runner)
            images.update(active["Images"].values())
            records[root.name] = active
            if runner:
                job = docker("image", "inspect", "-f", "{{.Id}}", "node:22-bookworm", optional=True)
                if job:
                    tags["node:22-bookworm"] = job
                else:
                    missing["node:22-bookworm"] = True
        if proxy:
            trusted(CADDY, True)
            locks.enter_context(lock(CADDY))
            cid = container()
            check(cid, "Expected running managed Caddy")
            tags["caddy:2-alpine"] = docker("inspect", "-f", "{{.Image}}", cid)
        images.update(tags.values())
        revision = digest(json.dumps([records, tags], sort_keys=True))
        if req["Dry"]:
            return dict(Revision=revision, Missing=missing, Report=[n+" · "+v["Release"] for n,v in records.items()])
        check(not missing or req["Recovery"].get("IncludeJob"), "Missing offline job image")
        check(req["Expected"] == revision, "Deployment changed after approval")
        progress("Exporting Docker images")
        docker("image", "save", "-o", str(stage/"images.tar"), *sorted(images), timeout=14400)
        (stage/"projects").mkdir()
        failed = []
        stopped = []
        previous = {}
        # A dropped SSH session must not interrupt the source restart.
        if __name__ == "__main__":
            for sig in (signal.SIGHUP, signal.SIGTERM, signal.SIGINT):
                previous[sig] = signal.signal(sig, signal.SIG_IGN)
        try:
            if proxy:
                docker("stop", cid)
            for root in reversed(roots):
                progress("Stopping "+root.name)
                stopped.append(root)
                compose(root, root/"docker-compose.yaml", "stop", timeout=300)
            for root in roots:
                progress("Copying "+root.name)
                target = stage/"projects"/root.name
                target.mkdir()
                for name in ("data", "images", "docker-compose.yaml", ".env", ".glx-hub.json",
                             ".glx-account.json", ".glx-runner"):
                    if (root/name).exists():
                        snapshot_copy_tree(root/name, target/name)
                (target/"volumes").mkdir()
                for key, path in volumes[root].items():
                    snapshot_copy_tree(path, target/"volumes"/key)
            if proxy:
                snapshot_copy_tree(CADDY, stage/"caddy")
        finally:
            for root in reversed(stopped):
                try:
                    with contextlib.suppress(OSError):
                        progress("Restarting "+root.name)
                    compose(root, root/"docker-compose.yaml", *UP, "--no-recreate", timeout=330)
                    active = records[root.name]
                    verify(root, root/"docker-compose.yaml", active["Images"], active["Checks"])
                except Exception:
                    failed.append(root.name)
            if proxy:
                try:
                    docker("start", cid)
                except Exception:
                    failed.append("caddy")
            for sig, handler in previous.items():
                signal.signal(sig, handler)
            check(not failed, "Check source services immediately: "+", ".join(failed))
        write(stage/".manifest", json.dumps(dict(Version=1, Roots=req["Roots"], Tags=tags,
                                                Machine=platform.machine(), Proxy=proxy)))


def recovery_destination(roots, proxy):
    for root in roots + ([CADDY] if proxy else []):
        check(not root.exists() and not root.is_symlink(), "Destination already exists: "+str(root))
    if shutil.which("docker"):
        for root in roots:
            name = compose_name(root, root/"docker-compose.yaml")
            check(not docker("ps", "-aq", "--filter", "label=com.docker.compose.project="+name),
                  "Destination has existing containers for "+root.name)
            check(not docker("volume", "ls", "-q", "--filter", "label=com.docker.compose.project="+name),
                  "Destination has existing volumes for "+root.name)
            check(not docker("network", "ls", "-q", "--filter", "label=com.docker.compose.project="+name),
                  "Destination has existing networks for "+root.name)
        if proxy:
            check(not container(False), "Caddy already exists")


def recovery_ip(root, ip, record):
    marker = root/".glx-hub.json"
    app = json.loads(read(marker) or "{}")
    if app.get("App") != "jitsi" or not ip or app["IP"] == ip:
        return
    address = str(ipaddress.ip_address(ip))
    file = root/"docker-compose.yaml"
    pattern = r"(?m)^(\s*JVB_ADVERTISE_IPS:\s*)['\"]?"+re.escape(app["IP"])+r"""['"]?[ \t]*$"""
    text, count = re.subn(pattern, lambda m: m[1]+address, read(file))
    check(count == 1, "Could not safely update the Jitsi media IP")
    write(file, text)
    write(stage_path(root, record["Release"])/"compose.yaml", text)
    record["Compose"] = digest(text)
    app["IP"] = address
    write(marker, json.dumps(app))


def cold_restore(req, roots, stage):
    opts = req["Recovery"]
    meta = json.loads(read(stage/".manifest"))
    check(meta["Version"] == 1 and meta["Machine"] == platform.machine()
          and meta["Proxy"] == opts["Proxy"] and set(req["Roots"]) <= set(meta["Roots"]),
          "Invalid archive selection or architecture")
    trusted(stage/"projects", True)
    records, images = {}, set()
    for root in roots:
        src = stage/"projects"/root.name
        for path in (src, src/"images", src/"volumes"):
            trusted(path, True)
        record = json.loads(read(src/"images"/"active.json"))
        check(record["Health"] == "passed" and digest(read(src/"docker-compose.yaml")) == record["Compose"]
              and not read(src/"images"/"pending.json"), "Invalid archived release")
        images.update(record["Images"].values())
        records[root] = record
    for tag, image in meta["Tags"].items():
        check(tag in ("caddy:2-alpine", "node:22-bookworm"), "Unexpected recovery tag")
        current = docker("image", "inspect", "-f", "{{.Id}}", tag, optional=True)
        check(not current or current == image, "Existing image tag differs: "+tag)
        images.add(image)
    for image in images:
        check(re.fullmatch("sha256:[a-f0-9]{64}", image), "Invalid image identifier")
    progress("Loading archived images")
    docker("image", "load", "-i", str(stage/"images.tar"), timeout=14400)
    for image in images:
        check(docker("image", "inspect", "-f", "{{.Id}}", image) == image, "Image identity mismatch")
        docker("image", "tag", image, runtime_tag(image))
    for tag, image in meta["Tags"].items():
        docker("image", "tag", image, tag)
    if opts["Proxy"]:
        if not docker("network", "inspect", NETWORK, optional=True):
            docker("network", "create", NETWORK)
        site = stage/"caddy"/"Caddyfile"
        # Keep custom Caddy directives and remove routes for omitted projects.
        text = read(site)
        from_marker = text.split(BEGIN, 1)
        owners = json.loads(from_marker[1].splitlines()[0]) if len(from_marker)>1 else {}
        for folder in owners:
            text = candidate(text, dict(Root=folder, Domain=req["Domain"], Routes=[]))
        for root, record in records.items():
            text = candidate(text, dict(Root=str(root), Domain=req["Domain"], Routes=record["Routes"]))
        write(site, text)
    # Install into previously unused directories. Never remove pre-existing data.
    for root in roots:
        progress("Restoring "+root.name)
        src = stage/"projects"/root.name
        record = records[root]
        recovery_ip(src, opts["IP"], record)
        src.rename(root)
        file = root/"docker-compose.yaml"
        record["Env"] = stamp(root/".env")
        write(stage_path(root, record["Release"])/"release.json", json.dumps(record))
        write(root/"images"/"active.json", json.dumps(record))
        compose(root, file, "up", "--no-start", "--no-build", "--pull", "never", timeout=300)
        runner = json.loads(read(root/".glx-hub.json") or "{}").get("Runner")
        snapshot_switch_volumes(root, root/"volumes", runner)
        shutil.rmtree(root/"volumes")
        compose(root, file, *UP[:-1], "300", timeout=330)
        verify(root, file, record["Images"], record["Checks"])
        if json.loads(read(root/".glx-hub.json") or "{}").get("Runner"):
            setup_runner(root, file)
    if opts["Proxy"]:
        (stage/"caddy").rename(CADDY)
        docker("compose", "--project-directory", str(CADDY), "-f", str(CADDY/"docker-compose.yaml"), *UP, timeout=160)
        for record in records.values():
            routed(record["Routes"])
    return dict(Report=["Restored "+root.name for root in roots])


def server_recovery(req, stream, base=Path("/opt")):
    trusted(base, True)
    roots = recovery_roots(req, base)
    opts = req["Recovery"]
    with lock(base), tempfile.TemporaryDirectory(dir=base, prefix=".glx-recovery-") as tmp:
        stage = Path(tmp)/"stage"
        stage.mkdir()
        archive = Path(tmp)/"archive"
        if req["Action"] == "server-backup":
            state = cold_backup(req, roots, stage)
            if req["Dry"]:
                return state
            progress("Packing recovery archive")
            recovery_tar(stage, archive)
            with archive.open("rb") as src:
                backup_stream(src, None, archive.stat().st_size)
            return dict(Checksum=checksum(archive))
        check(req["Action"] == "server-restore", "Unexpected recovery action")
        recovery_destination(roots, opts["Proxy"])
        check(opts["Size"] > 0 and shutil.disk_usage(base).free > 2*opts["Size"], "Insufficient recovery space")
        if req["Dry"]:
            return {}
        with archive.open("xb") as out:
            backup_stream(stream, out, opts["Size"])
        check(checksum(archive) == opts["Sum"], "Recovery upload checksum mismatch")
        recovery_tar(stage, archive, True)
        return cold_restore(req, roots, stage)
