"""Deployment operations appended to host.py in the ephemeral SSH process."""
import base64
import contextlib
import hashlib
import http.client
import re
import secrets
import ssl
import socket
import gzip
import io

if __name__ != "__main__":
    from host import (CADDY, SITE, MARK, NETWORK, Path, container, fcntl, json,
                      os, platform, require, shutil, subprocess, sys, tempfile,
                      time, trusted, write, stats, cpu)


def progress(step):
    if __name__ == "__main__":
        print(json.dumps(dict(Step=step)), flush=True)


class Failure(Exception):
    """Only these messages are safe to send to the client."""


def check(ok, message):
    if not ok:
        raise Failure(message)


def docker(*args, optional=False, stdin=None, timeout=60):
    p = subprocess.run(["docker", *args], capture_output=True, timeout=timeout,
                       stdin=stdin or subprocess.DEVNULL)
    if p.returncode:
        if optional:
            return ""
        raise Failure("Docker operation failed: " + args[0] + " (inspect host privately)")
    return p.stdout.decode().strip()


def digest(text):
    return hashlib.sha256(text.encode()).hexdigest()


@contextlib.contextmanager
def lock(directory, wait=False):
    fd = os.open(directory, os.O_DIRECTORY | os.O_RDONLY)
    try:
        try:
            fcntl.flock(fd, fcntl.LOCK_EX if wait else fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise Failure("Concurrent operation in " + str(directory))
        yield
    finally:
        os.close(fd)


def read(file):
    trusted(file)
    return file.read_text() if file.exists() else ""


def environment(text, req, fill=False):
    values = {}
    for line in text.splitlines():
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        key, sep, value = line.partition("=")
        check(sep and re.fullmatch("[A-Za-z_][A-Za-z_0-9]*", key) and key not in values,
              "Invalid or duplicate .env assignment")
        values[key] = value.strip() not in ("", "''", '""')
    for key in req["Required"] or []:
        check(values.get(key), "Missing .env key " + key)
    for key in req["Generate"] or []:
        if not values.get(key):
            check(key not in values, "Empty generated key " + key + " needs explicit correction")
            if fill:
                text += ("\n" if text and not text.endswith("\n") else "") + key + "=" + secrets.token_hex(32) + "\n"
    return text


def proposed_env(text, req, activate=False):
    keys = req.get("EnvKeys") or []
    patch = req.get("EnvPatch") or {}
    if activate:
        check(sorted(patch) == sorted(keys), "Environment plan changed")
    if not keys:
        return text
    # Inspect, inventory and upload receive names only.
    environment(text, dict(Required=[], Generate=[]))
    lines = text.splitlines(keepends=True)
    positions = {line.partition("=")[0]: i for i, line in enumerate(lines)}
    for key in keys:
        value = patch.get(key, "planned")
        check(re.fullmatch("[A-Za-z_][A-Za-z_0-9]*", key) and
              value.splitlines() == [value] and value.strip() not in ("", "''", '""'),
              "Invalid environment change")
        assignment = key + "=" + value + "\n"
        if key in positions:
            i = positions[key]
            check(req.get("ReplaceEnv") or lines[i].partition("=")[2].strip() in ("", "''", '""'),
                  "Conflicting server value for " + key)
            lines[i] = assignment
        else:
            if lines and not lines[-1].endswith("\n"):
                lines.append("\n")
            lines.append(assignment)
    return "".join(lines)


def stamp(file):
    return str(file.stat().st_ctime_ns) if file.exists() else ""


def compose_name(root, file):
    identity = str(root)
    if file.name == "preview.yaml":
        identity += "/" + file.parent.name
    return "glx" + digest(identity)[:20]


def compose(root, file, *args, timeout=120):
    return docker("compose", "-p", compose_name(root, file),
                  "--project-directory", str(root), "--env-file", str(root/".env"),
                  "-f", str(file), *args, timeout=timeout)


def runtime_tag(image):
    return "glx-runtime:" + image.split(":")[1]


def verify(root, file, images, checks):
    for service, image in images.items():
        cid = compose(root, file, "ps", "-q", service)
        if not cid:
            cid = compose(root, file, "ps", "-aq", service)
            check(cid and "\n" not in cid, "Missing service " + service)
            data = json.loads(docker("inspect", cid))[0]
            check(data["Image"] == image and
                  (data["Config"]["Labels"] or {}).get("io.golivex.job") == "completion" and
                  data["State"]["Status"] == "exited" and data["State"]["ExitCode"] == 0,
                  "Stopped service or failed completion job: " + service)
            continue
        check("\n" not in cid, "Expected one running container for " + service)
        data = json.loads(docker("inspect", cid))[0]
        state = data["State"]
        check((data.get("Config", {}).get("Labels") or {}).get("io.golivex.job") != "completion",
              "Completion job still running: " + service)
        check(data["Image"] == image and state["Running"] and
              state.get("Health", {}).get("Status", "healthy") == "healthy",
              "Service not healthy: " + service)
        for endpoint in checks or []:
            if endpoint["Service"] != service:
                continue
            network = compose_name(root, file) + "_default"
            networks = data["NetworkSettings"]["Networks"]
            address = networks.get(network) or next((v for v in networks.values() if v.get("IPAddress")), {})
            ip = address.get("IPAddress")
            check(ip, "No reachable service address")
            deadline = time.monotonic() + 30
            while True:
                conn = http.client.HTTPConnection(ip, endpoint["Port"], timeout=3)
                try:
                    if endpoint.get("WebSocket"):
                        conn.request("GET", endpoint["Path"], headers={
                            "Upgrade": "websocket", "Connection": "Upgrade",
                            "Sec-WebSocket-Protocol": "xmpp", "Sec-WebSocket-Version": "13",
                            "Sec-WebSocket-Key": base64.b64encode(secrets.token_bytes(16)).decode()})
                        if conn.getresponse().status == 101:
                            break
                    else:
                        conn.request("GET", endpoint["Path"])
                        if 200 <= conn.getresponse().status < 400:
                            break
                except (OSError, http.client.HTTPException):
                    pass
                finally:
                    conn.close()
                check(time.monotonic() < deadline, "HTTP check failed: " + service)
                time.sleep(1)


BEGIN = "# GoLiveX routes "
END = "# End GoLiveX routes"


def managed_routes(site):
    if BEGIN not in site:
        return []
    owners = json.loads(site.split(BEGIN, 1)[1].splitlines()[0])
    return [route for routes in owners.values() for route in routes]


def cert_directory(slot):
    check(re.fullmatch("[0-9a-f]{64}", slot), "Invalid certificate slot")
    return CADDY/"certificates"/slot


def cert_version(folder, link):
    path = folder/link
    if not path.is_symlink():
        check(not path.exists(), "Unmanaged certificate path")
        return ""
    version = os.readlink(path)
    check(re.fullmatch("[0-9a-f]{64}", version), "Unsafe certificate link")
    trusted(folder/version, directory=True)
    return version


def cert_meta(folder, version):
    if not version:
        return {}
    meta = json.loads(read(folder/version/"meta.json"))
    check(meta["Sum"] == version, "Invalid certificate metadata")
    return {k: meta[k] for k in ("Sum", "Domain", "Expires")}


def cert_link(folder, link, version):
    if version:
        tmp = folder/("link-" + secrets.token_hex(12))
        tmp.symlink_to(version)
        os.replace(tmp, folder/link)
    else:
        (folder/link).unlink(missing_ok=True)


def reload_tls(cid):
    for verb in ("validate", "reload"):
        docker("exec", cid, "caddy", verb, "--config", "/etc/caddy/Caddyfile",
               "--adapter", "caddyfile", *(["--force"] if verb == "reload" else []))


def certificates(req):
    trusted(CADDY, directory=True)
    base = CADDY/"certificates"
    trusted(base, directory=True)
    check(base.is_dir(), "Run glx setup to mount certificates")
    with lock(CADDY, wait=True):
        if req["Action"] == "cert-status":
            info = {}
            for folder in base.iterdir():
                if re.fullmatch("[0-9a-f]{64}", folder.name):
                    trusted(folder, directory=True)
                    meta = cert_meta(folder, cert_version(folder, "live"))
                    if meta:
                        info[folder.name] = meta
            return dict(Certs=info, Clock=int(time.time()))
        spec = req["Cert"]
        folder = cert_directory(spec["Slot"])
        trusted(folder, directory=True)
        folder.mkdir(exist_ok=True, mode=0o700)
        old = cert_version(folder, "live")
        previous = cert_version(folder, "previous")
        check(old == spec["Expected"], "TLS certificate changed; review again")
        if req["Action"] == "cert-rollback":
            check(previous, "No previous TLS certificate")
            version = previous
        else:
            version = digest(spec["Chain"] + spec["CA"])
            check(version == spec["Sum"], "Certificate digest mismatch")
            dest = folder/version
            trusted(dest, directory=True)
            dest.mkdir(exist_ok=True, mode=0o700)
            for name, field in (("fullchain.pem", "Chain"), ("privkey.pem", "Key"), ("ca.pem", "CA")):
                write(dest/name, spec[field])
            write(dest/"meta.json", json.dumps({k: spec[k] for k in ("Domain", "Sum", "Expires")}))
        check(cert_meta(folder, version)["Expires"] > time.time(), "Certificate expired")
        ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        ctx.load_cert_chain(folder/version/"fullchain.pem", folder/version/"privkey.pem")
        routes = [r for r in managed_routes(read(SITE)) if r.get("Slot") == spec["Slot"]]
        cid = container()
        check(cid, "Caddy is not running")
        cert_link(folder, "live", version)
        try:
            docker("exec", cid, "test", "-r", "/certificates/" + spec["Slot"] + "/live/privkey.pem")
            if routes:
                reload_tls(cid)
                routed(routes)
            cert_link(folder, "previous", old)
        except Exception:
            cert_link(folder, "live", old)
            if routes and old:
                reload_tls(cid)
            raise
        return {}


def candidate(text, req):
    domain = req["Domain"]
    placeholder = f'{MARK}\n{domain} {{\n    respond "Service unavailable" 503\n}}\n'
    if text in (placeholder, MARK + '\n:80 {\n    respond "Service unavailable" 503\n}\n'):
        text = MARK + "\n"
    owners = {}
    if BEGIN in text:
        before, block = text.split(BEGIN, 1)
        block, sep, after = block.partition(END + "\n")
        check(sep and BEGIN not in after, "Invalid managed Caddy block")
        owners = json.loads(block.splitlines()[0])
        text = before + after
    owners.pop(req["Root"], None)
    if req["Routes"]:
        owners[req["Root"]] = req["Routes"]
    sites, policies = {}, {}
    for root, routes in owners.items():
        for r in routes:
            mode = (r.get("TLS") or "auto", r.get("Slot", ""))
            check(policies.setdefault(r["Domain"], mode) == mode, "Conflicting TLS policy for hostname")
            paths = sites.setdefault(r["Domain"], {})
            check(r["Path"] not in paths, "Caddy route already owned by another project")
            identity = root + ("/" + r["Preview"] if r.get("Preview") else "")
            alias = "glx-" + digest(identity + "/" + r["Service"])[:40]
            upstream = f'{alias}:{r["Port"]}'
            peers = r.get("Upstreams") or []
            if peers:
                policy = r.get("Balance") or "round_robin"
                health = r.get("HealthPath") or "/"
                check(policy in ("round_robin","first","least_conn") and
                      re.fullmatch(r"/[a-zA-Z0-9_./-]*",health) and
                      all(re.fullmatch(r"[a-zA-Z0-9.-]+:[0-9]{1,5}",p) for p in peers),
                      "Invalid upstream pool")
                upstream += " " + " ".join(peers) + " {\n"
                upstream += f"            lb_policy {policy}\n            health_uri {health}\n"
                upstream += "            health_interval 10s\n            health_timeout 3s\n"
                upstream += "            fail_duration 15s\n            lb_try_duration 3s\n        }"
            paths[r["Path"]] = upstream
    lines = [BEGIN + json.dumps(owners, sort_keys=True)]
    for site, paths in sorted(sites.items()):
        check(not re.search(r"(?im)^\s*(?:https?://)?" + re.escape(site) + r"(?=[,:\s{])", text),
              "Unmanaged Caddy site already exists for " + site)
        mode, slot = policies[site]
        lines.append(("http://" if mode == "off" else "") + site + " {")
        if mode == "manual":
            cert_directory(slot)
            path = "/certificates/" + slot + "/live/"
            lines.append("    tls " + path + "fullchain.pem " + path + "privkey.pem")
        elif mode == "internal":
            lines.append("    tls internal")
        for i, prefix in enumerate(sorted(paths, key=len, reverse=True)):
            matcher = ""
            if prefix != "/":
                matcher = f" @route{i}"
                lines.append(f"   {matcher} path {prefix} {prefix}/*")
            lines.extend(["    handle" + matcher + " {", "        reverse_proxy " + paths[prefix], "    }"])
        if "/" not in paths:
            lines.append('    respond "Service unavailable" 503')
        lines.append("}")
    return text.rstrip() + "\n" + "\n".join(lines + [END, ""])


def routed(routes):
    for r in routes or []:
        mode = r.get("TLS", "auto")
        scheme, port = ("http", "80") if mode == "off" else ("https", "443")
        url = scheme + "://" + r["Domain"] + r["Path"]
        options = []
        if mode == "internal":
            options = ["--cacert", str(CADDY/"data/certs/caddy/pki/authorities/local/root.crt")]
        if mode == "manual":
            folder = cert_directory(r["Slot"])/"live"
            ca = folder/"ca.pem"
            if ca.stat().st_size:
                options = ["--cacert", str(ca)]
            ctx = ssl.create_default_context(cafile=str(ca) if options else None)
            leaf = (folder/"fullchain.pem").read_text().split("-----END CERTIFICATE-----")[0]
            expected = ssl.PEM_cert_to_DER_cert(leaf+"-----END CERTIFICATE-----")
            with socket.create_connection(("127.0.0.1", 443), timeout=5) as conn:
                with ctx.wrap_socket(conn, server_hostname=r["Domain"]) as tls_conn:
                    check(tls_conn.getpeercert(binary_form=True) == expected, "Unexpected TLS certificate")
        for _ in range(10):
            p = subprocess.run(["curl", "--silent", "--noproxy", "*", "--max-time", "3", *options,
                                "--resolve", r["Domain"] + ":" + port + ":127.0.0.1",
                                "-o", "/dev/null", "-w", "%{http_code}", url], capture_output=True)
            if p.returncode == 0 and p.stdout[:1] in (b"2", b"3"):
                break
            time.sleep(1)
        else:
            raise Failure("Routed HTTPS check failed for " + r["Domain"])


def proxy_change(req):
    # Setup bind-mounts the single file. Preserve its inode on updates.
    with lock(CADDY, wait=True):
        old = read(SITE)
        new = candidate(old, req)
        cid = container()
        check(cid, "Caddy is not running")

        def install(text):
            SITE.write_text(text)
            for verb in ("validate", "reload"):
                docker("exec", cid, "caddy", verb, "--config", "/etc/caddy/Caddyfile",
                       "--adapter", "caddyfile")
        try:
            if new != old:
                install(new)
            routed(req["Routes"])
        except Exception:
            if new != old:
                install(old)
            raise


def inspect_project(root, req):
    arch = {"x86_64": "amd64", "aarch64": "arm64"}.get(platform.machine())
    check(arch and platform.system() == "Linux", "Unsupported target")
    docker("compose", "version")
    storage = Path(docker("info", "--format", "{{.DockerRootDir}}"))
    env, file = root/".env", root/"docker-compose.yaml"
    before = stamp(env)
    check(req.get("EnvStamp") in (None, before), "Remote environment changed; replan")
    environment(proposed_env(read(env), req), req)
    check(stamp(env) == before, "Remote environment changed; replan")
    raw = read(root/"images"/"active.json")
    active = json.loads(raw or "{}")
    check(not read(root/"images"/"pending.json"), "Pending release: review images/pending.json before retrying")
    check((not file.exists() and not active) or
          (active and digest(read(file)) == active["Compose"]), "Unmanaged or changed production Compose file")
    # Stopping the legacy stack changes bridge membership during adoption.
    # Pin bridge identities without replacing the active release revision.
    revision = raw + before
    for network in sorted(req.get("ExternalNetworks") or []):
        info = docker("network", "inspect", network, optional=True)
        bridge = json.loads(info)[0] if info else {}
        check(bridge.get("Name") == network and bridge.get("Driver") == "bridge" and bridge.get("Id"),
              "Expected an existing Docker bridge: " + network)
        revision += json.dumps([network, bridge["Id"]])
    if req.get("NetworkOwners"):
        for network, owner in req["NetworkOwners"].items():
            info = docker("network", "inspect", network, optional=True)
            if info:
                data = json.loads(info)[0]
                check(data["Internal"] and (data.get("Labels") or {}).get("com.docker.compose.project")
                      == "glx" + digest(owner)[:20], "Shared network ownership mismatch")
            elif owner != str(root) and (req["Action"] == "activate" or owner not in req["Roots"]):
                raise Failure("Deploy the shared service provider with --with-deps first")
    if not active and req.get("Roots"):
        name = "glx" + digest(str(root))[:20]
        check(not docker("ps", "-aq", "--filter", "label=com.docker.compose.project=" + name),
              "Unmanaged containers use the requested project identity")
        check(not docker("network", "ls", "--filter", "name=^" + name + "_default$", "-q"),
              "Unmanaged project network exists")
    healthy = bool(active) and stamp(env) == active["Env"]
    images = {}
    refs = req["Images"] if req["Action"] == "inventory" else active.get("Images", {})
    for name, image in refs.items():
        if docker("image", "inspect", "-f", "{{.Id}}", image, optional=True) == image:
            images[name] = image
    if req["Routes"] or active.get("Routes"):
        trusted(CADDY, directory=True)
        check(container() and shutil.which("curl"), "Need running Caddy and curl for route verification")
        docker("network", "inspect", NETWORK)
        site = read(SITE)
        proposed = candidate(site, req)
        healthy = healthy and proposed == site
        check(not req["Offline"] or req["Routes"] or
              all(r.get("TLS","auto") != "auto" for r in active.get("Routes") or []),
              "Offline mode cannot remove automatic TLS routes")
    if healthy and req["Action"] == "inspect":
        try:
            verify(root, file, active["Images"], active["Checks"])
            if not req["Offline"] or all(r.get("TLS","auto") != "auto" for r in active.get("Routes") or []):
                routed(active.get("Routes"))
        except Failure:
            healthy = False
    return dict(MigrationID=active.get("MigrationID",""), Compatibility=active.get("Compatibility",""), Memory=stats()[1], Platform="linux/" + arch, Revision=digest(revision),
                Active=active.get("Source",""), Healthy=healthy, Images=images,
                Bindings=active.get("Bindings", {}), Layout=active.get("Layout", ""),
                Free=min(shutil.disk_usage(root/"images").free, shutil.disk_usage(storage).free))


CHUNKS = Path("/var/cache/golivex/chunks-v1")


def chunk_path(part):
    check(re.fullmatch("[0-9a-f]{64}", part["Sum"]) and 0 < part["Bytes"] <= 5 << 20
          and 0 < part["Size"] <= 4 << 20, "Invalid chunk manifest")
    path = CHUNKS/part["Sum"]
    trusted(path)
    return path


def chunk_data(part):
    path = chunk_path(part)
    if path.exists() and path.stat().st_size == part["Bytes"]:
        data = path.read_bytes()
        if hashlib.sha256(data).hexdigest() == part["Sum"]:
            return data
    return None


RELEASE_FILES = {"release.json", "manifest.json", "compose.yaml", "previous.json",
                 "previous.yaml", "preview.yaml"}
IMAGE_ID = re.compile(r"sha256:[0-9a-f]{64}")
CHUNK_ID = re.compile(r"[0-9a-f]{64}")


def remember_transfer(root, art):
    # The missing request has the complete manifest, unlike individual batches.
    if not IMAGE_ID.fullmatch(art["ID"]):
        return
    refs = CHUNKS/".refs"
    sums = sorted({chunk_path(part).name for part in art["Chunks"]})
    with lock(CHUNKS, wait=True):
        trusted(refs, directory=True)
        refs.mkdir(mode=0o700, exist_ok=True)
        # Lease the image across SSH calls, including an upload by a second project.
        lease = refs/("lease-" + digest(str(root)) + "-" + art["ID"][7:])
        write(lease, "")
        write(refs/art["ID"][7:], json.dumps(sums))


def owned_release_files(folder):
    files = list(folder.iterdir())
    if all(f.name in RELEASE_FILES and not f.is_symlink() and f.is_file() for f in files):
        return files
    return []


def retained_images(root, active):
    # A runtime tag and its chunks may belong to multiple /opt projects.
    keep, obsolete = set(), {}
    protected = {active["Release"], active.get("Previous")}
    for project in root.parent.iterdir():
        if project.is_symlink() or not project.is_dir():
            continue
        images = project/"images"
        if images.is_symlink() or not images.is_dir():
            continue
        if project != root and not any((images/name).exists() for name in ("active.json", "pending.json")):
            continue
        trusted(project, directory=True)
        trusted(images, directory=True)
        for name in ("active.json", "pending.json"):
            record = json.loads(read(images/name) or "{}")
            keep.update(record.get("Images", {}).values())
        for folder in images.iterdir():
            if folder.is_symlink() or not folder.is_dir() or not re.fullmatch("[a-zA-Z0-9_-]{1,64}", folder.name):
                continue
            trusted(folder, directory=True)
            text = read(folder/"release.json")
            if not text:
                continue
            record = json.loads(text)
            check(record["Release"] == folder.name, "Release directory mismatch")
            ids = set(record["Images"].values())
            if project == root and folder.name not in protected and record.get("Status") != "pending":
                files = owned_release_files(folder)
                if files:
                    obsolete[folder] = (files, ids)
                    continue
            keep.update(ids)
    return keep, obsolete


def transfer_leases(root):
    refs = CHUNKS/".refs"
    trusted(refs, directory=True)
    if not refs.is_dir():
        return set()
    pinned = set()
    for lease in refs.glob("lease-*"):
        match = re.fullmatch(r"lease-([0-9a-f]{64})-([0-9a-f]{64})", lease.name)
        if not match:
            continue
        trusted(lease)
        if match[1] == digest(str(root)) or time.time() - lease.stat().st_mtime >= 86400:
            lease.unlink()
        else:
            pinned.add("sha256:" + match[2])
    return pinned


def collect_chunks(keep, retired):
    refs = CHUNKS/".refs"
    trusted(refs, directory=True)
    live, stale, expired = set(), set(), []
    now = time.time()
    if refs.is_dir():
        for file in refs.iterdir():
            if not CHUNK_ID.fullmatch(file.name):
                continue
            sums = json.loads(read(file))
            check(isinstance(sums, list) and all(CHUNK_ID.fullmatch(s) for s in sums), "Invalid cache index")
            image = "sha256:" + file.name
            # An interrupted or concurrent upload has no release journal yet.
            if image in keep or (image not in retired and now - file.stat().st_mtime < 86400):
                live.update(sums)
            else:
                stale.update(sums)
                expired.append(file)
    freed = 0
    for file in CHUNKS.iterdir():
        if not CHUNK_ID.fullmatch(file.name) or file.name in live:
            continue
        trusted(file)
        stat = file.stat()
        # Pre-index installations get a grace period for untracked chunks.
        if file.name in stale or now - stat.st_mtime >= 7 * 86400:
            file.unlink()
            freed += stat.st_size
    for file in expired:
        file.unlink()
    return freed


def cleanup_verified(root):
    # The caller owns the project lock. Never invalidate a successful activation
    # because housekeeping failed or another project is currently busy.
    try:
        images = root/"images"
        active = json.loads(read(images/"active.json"))
        if active.get("Health") != "passed" or (images/"pending.json").exists():
            return
        trusted(CHUNKS.parent, directory=True)
        trusted(CHUNKS, directory=True)
        CHUNKS.mkdir(mode=0o700, parents=True, exist_ok=True)
        with lock(CHUNKS):
            keep, obsolete = retained_images(root, active)
            leased = transfer_leases(root) - keep
            keep.update(leased)
            retired = {i for _, ids in obsolete.values() for i in ids if IMAGE_ID.fullmatch(i)} - keep
            freed = collect_chunks(keep, retired)
            removed = 0
            deferred = leased
            for image in sorted(retired):
                tag = runtime_tag(image)
                if docker("image", "inspect", "-f", "{{.Id}}", tag, optional=True) == image:
                    if docker("image", "rm", tag, optional=True):
                        removed += 1
                    else:
                        deferred.add(image)
            pruned = 0
            for folder, (files, ids) in obsolete.items():
                if ids & deferred:
                    continue
                for file in sorted(files, key=lambda f: f.name == "release.json"):
                    file.unlink()
                folder.rmdir()
                pruned += 1
            progress(f"Cleanup: {pruned} releases, {removed} runtime tags, {freed} cache bytes reclaimed")
    except Exception:
        progress("Cleanup incomplete; verified deployment preserved")


def transfer(root, req, stream):
    art = req["Upload"]
    parts = art["Chunks"]
    check(parts and len(parts) <= 100000, "Invalid archive size")
    trusted(CHUNKS.parent, directory=True)
    trusted(CHUNKS, directory=True)
    CHUNKS.mkdir(mode=0o700, parents=True, exist_ok=True)
    if req["Action"] == "missing":
        remember_transfer(root, art)
        if docker("image", "inspect", "-f", "{{.Id}}", art["ID"], optional=True) == art["ID"]:
            return dict(Loaded=True)
        missing = {p["Sum"]: p["Bytes"] for p in parts if chunk_data(p) is None}
        check(shutil.disk_usage(CHUNKS).free > sum(missing.values()), "Insufficient transfer cache space")
        return dict(Missing={k: True for k in missing})
    if req["Action"] == "chunks":
        for part in parts:
            path = chunk_path(part)
            data = stream.read(part["Bytes"])
            check(len(data) == part["Bytes"] and hashlib.sha256(data).hexdigest() == part["Sum"],
                  "Interrupted or corrupt chunk")
            with tempfile.NamedTemporaryFile(dir=CHUNKS, delete=False) as f:
                try:
                    f.write(data)
                    f.flush()
                    os.fsync(f.fileno())
                    os.replace(f.name, path)
                finally:
                    Path(f.name).unlink(missing_ok=True)
        return {}
    check(sum(p["Size"] for p in parts) == art["Size"] and
          shutil.disk_usage(root/"images").free > art["Size"] * 2, "Insufficient staging space or invalid archive")
    progress("Verify and assemble image")
    with tempfile.TemporaryFile(dir=root/"images") as archive:
        h = hashlib.sha256()
        for part in parts:
            data = chunk_data(part)
            check(data, "Chunk missing or corrupt. Resume transfer")
            with gzip.GzipFile(fileobj=io.BytesIO(data)) as z:
                block = z.read(part["Size"]+1)
            check(len(block) == part["Size"], "Chunk size mismatch")
            archive.write(block)
            h.update(block)
        check(h.hexdigest() == art["Sum"], "Image archive checksum mismatch")
        archive.seek(0)
        progress("Import verified image")
        docker("image", "load", stdin=archive, timeout=1200)
        check(docker("image", "inspect", "-f", "{{.Id}}", art["ID"]) == art["ID"], "Loaded image mismatch")
    return {}


def cache_operation(req):
    count = size = 0
    trusted(CHUNKS.parent, directory=True)
    trusted(CHUNKS, directory=True)
    if CHUNKS.is_dir():
        with lock(CHUNKS):
            for file in CHUNKS.iterdir():
                if not re.fullmatch("[0-9a-f]{64}", file.name):
                    continue
                trusted(file)
                st = file.stat()
                if time.time() - st.st_mtime >= req["Days"] * 86400:
                    count += 1
                    size += st.st_size
                    if req["Action"] == "cache-clean" and not req["Dry"]:
                        file.unlink()
    return dict(Cache=dict(Count=count, Bytes=size))


def receive(root, req, stream):
    art = req["Upload"]
    check(shutil.disk_usage(root/"images").free > art["Size"]*2 + art["Bytes"],
          "Insufficient disk space")
    with tempfile.TemporaryFile(dir=root/"images", prefix=req["Release"]) as f:
        h = hashlib.sha256()
        left = art["Bytes"]
        while left:
            chunk = stream.read(min(left, 1 << 20))
            check(chunk, "Interrupted image upload")
            left -= len(chunk)
            h.update(chunk)
            f.write(chunk)
        check(h.hexdigest() == art["Sum"], "Image checksum mismatch")
        f.seek(0)
        docker("image", "load", stdin=f, timeout=1200)
        check(docker("image", "inspect", "-f", "{{.Id}}", art["ID"]) == art["ID"],
              "Image identity mismatch after load")


def stage_path(root, release):
    check(re.fullmatch("[a-zA-Z0-9_-]{1,64}", release), "Invalid release")
    stage = root/"images"/release
    trusted(stage, directory=True)
    return stage


def journal(root, record, status):
    record["Status"] = status
    stage = stage_path(root, record["Release"])
    write(stage/"release.json", json.dumps(record))
    if status == "pending":
        write(root/"images"/"pending.json", json.dumps(record))


def record_view(record, active):
    item = {key: record[key] for key in ("Release", "Source", "Previous", "Status", "Commit", "Health",
            "Migration", "Created", "Transferred", "Duration", "Images", "Strategy") if key in record}
    if item["Release"] == active.get("Release"):
        item["Status"] = "active"
    return item


def stage_compose(root, record):
    path = stage_path(root, record["Release"])/"compose.yaml"
    check(digest(read(path)) == record["Compose"], "Release Compose file changed")
    for image in set(record["Images"].values()):
        check(docker("image", "inspect", "-f", "{{.Id}}", image) == image, "Release image unavailable")
    return path


def ready_for_restore(root, current, target):
    check(target and target.get("Health") == "passed", "No verified release available")
    check(stamp(root/".env") == target["Env"] == current["Env"], "Environment changed; manual review required")
    check(current.get("Compatibility") == target.get("Compatibility") and
          current.get("Bindings") == target.get("Bindings") and current.get("Routes") == target.get("Routes"),
          "Incompatible routes, ports, service topology or storage")
    return stage_compose(root, target)


UP = ("up", "-d", "--no-build", "--pull", "never", "--wait", "--wait-timeout", "90")


def restore(root, target, file, domain):
    for image in set(target["Images"].values()):
        docker("image", "tag", image, runtime_tag(image))
    compose(root, file, "config", "--quiet")
    compose(root, file, *UP)
    verify(root, file, target["Images"], target["Checks"])
    if target["Routes"]:
        proxy_change(dict(Root=str(root), Routes=target["Routes"], Domain=domain))
    write(root/"docker-compose.yaml", read(file))
    write(root/"images"/"active.json", json.dumps(target))


def migration_ledger(root):
    return json.loads(read(root/"images"/"migrations.json") or "{}")


def track_migration(root, record, remove=False):
    key = record.get("MigrationID")
    if not key:
        return
    ledger = migration_ledger(root)
    if remove:
        ledger.pop(key, None)
    else:
        ledger[key] = record["Release"]
    write(root/"images"/"migrations.json", json.dumps(ledger))


def migrate(root, file, m, command):
    compose(root, file, "run", "--rm", "--no-deps", "--pull", "never",
            "--entrypoint", "/bin/sh", "-ec", m["Service"], command, timeout=900)


def pending_status(root, pending):
    return "Pending " + pending["Release"] + " · migration " + pending["Migration"] + " · health " + pending.get("Health","unknown")


def release_action(root, req):
    action = req["Action"]
    images = root/"images"
    raw = read(images/"active.json")
    active = json.loads(raw or "{}")
    pending_file = images/"pending.json"
    pending_raw = read(pending_file)
    pending = json.loads(pending_raw or "{}")
    report = []
    if action == "diff":
        manifest = None
        if active:
            manifest = json.loads(read(stage_path(root, active["Release"])/"manifest.json") or "null")
        layers = set()
        for image in set(active.get("Images", {}).values()):
            data = docker("image", "inspect", "-f", "{{json .RootFS.Layers}}", image, optional=True)
            layers.update(json.loads(data or "[]") or [])
        arch = {"x86_64": "amd64", "aarch64": "arm64"}.get(platform.machine(), "unknown")
        return dict(Manifest=manifest, Layers=sorted(layers), Platform="linux/"+arch,
                    Images=active.get("Images", {}), Active=active.get("Source",""), MigrationID=active.get("MigrationID",""),
                    Compatibility=active.get("Compatibility",""))
    if action == "status":
        report.append(pending_status(root, pending) if pending else "No pending activation")
        if active:
            report.append("Active release " + active["Release"])
            if stamp(root/".env") != active["Env"]:
                report.append("Environment differs from the active release")
            try:
                verify(root, root/"docker-compose.yaml", active["Images"], active["Checks"])
                report.append("Active containers verified")
            except Exception:
                report.append("Active containers could not be verified")
        if pending:
            report.append("Candidate environment " + ("unchanged" if pending["Env"] == stamp(root/".env") else "changed"))
            if pending.get("PreviewActive"):
                report.append("Review temporary stack and Caddy ownership before proceeding")
        return dict(Report=report)
    records = {}
    for folder in images.iterdir():
        if not folder.is_dir() or folder.is_symlink() or not re.fullmatch("[a-zA-Z0-9_-]{1,64}", folder.name):
            continue
        trusted(folder, directory=True)
        text = read(folder/"release.json")
        if text:
            item = json.loads(text)
            check(item["Release"] == folder.name, "Release directory mismatch")
            records[folder.name] = item
    if active:
        records[active["Release"]] = active
    if pending:
        records[pending["Release"]] = pending
    ordered = sorted(records.values(), key=lambda r: (r.get("Created", 0), r["Release"]), reverse=True)
    if action in ("history", "info"):
        if action == "info":
            check(req["Target"] in records, "Release not found")
            ordered = [records[req["Target"]]]
        return dict(Records=[record_view(r, active) for r in ordered])
    dry = req["Dry"]
    revision = digest(raw + pending_raw + stamp(root/".env") + json.dumps(ordered, sort_keys=True))
    check(dry or req["Expected"] == revision, "Recovery state changed; preview again")
    if action == "prune":
        check(not pending, "Resolve pending activation first")
        keep = {active.get("Release"), active.get("Previous")}
        keep.update(r["Release"] for r in ordered[:req["Keep"]])
        for r in ordered:
            if r["Release"] in keep:
                continue
            folder = stage_path(root, r["Release"])
            files = owned_release_files(folder)
            if not files:
                continue
            report.append("Prune release " + r["Release"] + " · " + str(sum(f.stat().st_size for f in files)) + " bytes")
            if not dry:
                for f in files:
                    f.unlink()
                folder.rmdir()
        return dict(Report=report or ["No eligible releases"], Revision=revision)
    if action in ("resume", "abort"):
        check(pending, "No pending activation")
        check(pending["Migration"] in ("none", "passed", "unchanged"),
              "Migration uncertain. Inspect the database and protected journal before recovery")
        check(not pending.get("PreviewActive"), "Inspect temporary strategy stack and routes before recovery")
        current = pending
        target = pending if action == "resume" else active
    else:
        check(active and not pending, "Need an active release without pending changes")
        check(digest(read(root/"docker-compose.yaml")) == active["Compose"], "Active Compose drift")
        current = active
        target = records.get(req.get("Target") or active.get("Previous"))
        check(target and target != active, "No different previous release available")
    if action == "resume":
        check(stamp(root/".env") == target["Env"], "Environment changed")
        check(not active or active.get("Routes") == target.get("Routes") or target.get("Routes"),
              "Review removed proxy routes before resuming")
        file = stage_compose(root, target)
    else:
        file = ready_for_restore(root, current, target)
    undo = req.get("UndoMigration")
    if undo:
        m = req["Migration"]
        check(action == "rollback" and current.get("Migration") == "passed" and
              current.get("Previous") == target["Release"] and m.get("Rollback") and
              current.get("Undo") == digest(m["Service"] + "\n" + m["Rollback"]),
              "Rollback command mismatch or non-adjacent migration")
        report.append("Explicit database rollback requested. Verify backup before approval")
    elif action != "resume":
        check(current.get("Schema") == target.get("Schema"), "Database compatibility not established")
    report.append(action + " → " + target["Release"] + " · images present · preserve current data and environment")
    if dry:
        return dict(Report=report, Revision=revision)
    if undo:
        blocked = dict(current, Migration="rollback started")
        write(pending_file, json.dumps(blocked))
        migrate(root, stage_compose(root, current), m, m["Rollback"])
        track_migration(root, current, remove=True)
        write(pending_file, json.dumps(dict(blocked, Migration="rollback completed; verify database")))
    if action == "resume":
        target = dict(target, Status="healthy", Health="passed")
    if not pending and not undo:
        write(pending_file, json.dumps(dict(target, Status="pending", Health="restoring")))
    restore(root, target, file, req["Domain"])
    if action == "resume":
        journal(root, target, "healthy")
    if action == "abort" and pending.get("Health") != "restoring":
        journal(root, pending, "aborted")
    pending_file.unlink(missing_ok=True)
    if action == "resume":
        cleanup_verified(root)
    return dict(Report=report)


def staged_activation(root, req, record, next_file):
    stage = next_file.parent
    preview = stage/"preview.yaml"
    write(preview, req["Preview"])
    compose(root, preview, "config", "--quiet")
    check(not docker("ps", "-aq", "--filter", "label=com.docker.compose.project=" + compose_name(root, preview)),
          "Preview project already exists")
    record["PreviewActive"] = True
    journal(root, record, "pending")
    switched = False
    try:
        compose(root, preview, *UP)
        verify(root, preview, req["Images"], req["Checks"])
        services = sorted(req["Images"])
        batches = [[s] for s in services] if req["Strategy"] == "rolling" else [services]
        for batch in batches:
            shadow = [dict(r, Preview=req["Release"]) if r["Service"] in batch else r for r in req["Routes"]]
            proxy_change(dict(req, Routes=shadow))
            switched = True
            compose(root, next_file, *UP, *batch)
            verify(root, next_file, {s:req["Images"][s] for s in batch}, req["Checks"])
            proxy_change(req)
            switched = False
        verify(root, next_file, req["Images"], req["Checks"])
    except Exception:
        if switched:
            previous = json.loads(read(root/"images"/"active.json"))
            file = ready_for_restore(root, record, previous)
            restore(root, previous, file, req["Domain"])
            switched = False
        raise
    finally:
        if not switched:
            compose(root, preview, "down", "--timeout", "15")
            record["PreviewActive"] = False
            journal(root, record, "pending")


def account_needed(root):
    return not any((root/name).exists() for name in (
        "images/active.json", "images/uninstalled.json", ".glx-account.json"))


def initial_account(root, req):
    marker = json.loads(read(root/".glx-hub.json") or "{}")
    account = req.get("Account")
    if not marker or not account_needed(root):
        check(not account, "Account already initialized or unmanaged project")
        return None
    check(account and account["App"] == marker["App"] and account["Instance"] == marker["Name"],
          "Use glx app install for the first activation")
    check(re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_-]{0,31}", account["Username"]),
          "Invalid account name")
    return account


def account_input(args, data, timeout=60):
    # Keep secrets out of command lines, Compose files and the deployment journal.
    result = subprocess.run(["docker", *args], input=data.encode(), capture_output=True, timeout=timeout)
    check(result.returncode == 0, "Account setup failed. Check the app requirements and retry privately")
    return result.stdout.decode()


def bootstrap_web(root, file, account):
    app, user = account["App"], account["Username"]
    if app == "filebrowser":
        env = dict(FB_USERNAME=user, FB_PASSWORD=account["Hash"])
    elif app == "rocketchat":
        env = dict(ADMIN_USERNAME=user, ADMIN_NAME=account["DisplayName"],
                   ADMIN_EMAIL=account["Email"], ADMIN_PASS=account["Password"])
    else:
        return
    # Compose interpolates override values. Escape each literal dollar.
    override = {"services": {"web": {"environment": {k: v.replace("$", "$$") for k, v in env.items()}}}}
    account_input(["compose", "-p", compose_name(root, file), "--project-directory", str(root),
                   "--env-file", str(root/".env"), "-f", str(file), "-f", "-", *UP[:-1], "300"],
                  json.dumps(override), timeout=330)
    # File Browser has no Compose healthcheck. Wait for quick setup to
    # create its database before restarting without the bootstrap hash.
    if app == "filebrowser":
        cid = compose(root, file, "ps", "-q", "web")
        docker("exec", cid, "sh", "-ec",
               "for i in 1 2 3 4 5 6 7 8 9 10; do wget -qO /dev/null http://127.0.0.1/ && exit 0; sleep 1; done; exit 1")
    # The normal up immediately afterwards recreates web without bootstrap credentials.


def account_api(cid, port, path, method, data=None, auth=None, headers=None):
    info = json.loads(docker("inspect", cid))[0]
    ip = next(n["IPAddress"] for n in info["NetworkSettings"]["Networks"].values() if n.get("IPAddress"))
    headers = {"Content-Type": "application/json", **(headers or {})}
    if auth:
        headers["Authorization"] = "Basic " + base64.b64encode(auth.encode()).decode()
    conn = http.client.HTTPConnection(ip, port, timeout=15)
    try:
        conn.request(method, path, None if data is None else json.dumps(data), headers)
        res = conn.getresponse()
        check(200 <= res.status < 300, "Account verification failed (HTTP %d)" % res.status)
        return json.loads(res.read() or "{}")
    finally:
        conn.close()


def setup_runner(root, file):
    directory = root/".glx-runner"
    trusted(directory, True)
    config = directory/"config.json"
    if not read(config):
        # Reuse the same registration identity after interrupted provisioning.
        key = directory/"secret"
        token = read(key) or secrets.token_hex(20)
        write(key, token)
        web = compose(root, file, "ps", "-q", "web")
        uuid = account_input(["exec", "-i", "--user", "git", web, "forgejo", "forgejo-cli",
                              "actions", "register", "--name", "glx-"+root.name.removeprefix("glx-"),
                              "--secret-file", "/dev/stdin"], token).strip()
        check(re.fullmatch(r"[a-f0-9-]{36}", uuid), "Forgejo runner registration failed")
        conn = dict(url="http://web:3000/", uuid=uuid, token=token)
        labels = [label+":docker://node:22-bookworm" for label in ("ubuntu-latest", "docker", "self-hosted", "linux")]
        settings = dict(server=dict(connections=dict(forgejo=conn)), runner=dict(capacity=1, labels=labels),
                        container=dict(network=compose_name(root, file)+"_default", docker_host="-",
                                       privileged=False, valid_volumes=[]))
        write(config, json.dumps(settings))
        key.unlink(missing_ok=True)
    cid = compose(root, file, "ps", "-q", "runner")
    started = docker("inspect", "-f", "{{.State.StartedAt}}", cid)
    if read(directory/"connected") == started:
        return
    for _ in range(30):
        result = subprocess.run(["docker", "logs", "--since", started, "--tail", "60", cid], capture_output=True, timeout=10)
        if b"declared successfully" in (result.stdout+result.stderr).lower():
            write(directory/"connected", started)
            return
        time.sleep(1)
    raise Failure("Forgejo runner did not connect. Inspect the runner logs privately")


def provision_account(root, file, account):
    app, user = account["App"], account["Username"]
    if app == "jitsi":
        cid = compose(root, file, "ps", "-q", "prosody")
        account_input(["exec", "-i", cid, "prosodyctl", "--config", "/config/prosody.cfg.lua",
                       "register", user, "meet.jitsi"], (account["Password"]+"\n")*2)
    elif app == "forgejo":
        cid = compose(root, file, "ps", "-q", "web")
        result = docker("exec", "--user", "git", cid, "forgejo", "admin", "user", "create",
                        "--username", user, "--email", account["Email"], "--admin",
                        "--random-password", "--random-password-length", "32", "--must-change-password=false")
        # Forgejo's CLI accepts a password only via argv. Use a one-time generated
        # credential and the local admin API to set the user's chosen password.
        match = re.search(r"random password is '([^']+)'", result)
        check(match, "Could not read the temporary Forgejo credential")
        account_api(cid, 3000, "/api/v1/admin/users/"+user, "PATCH",
                    dict(login_name=user, source_id=0, password=account["Password"], must_change_password=False),
                    user+":"+match[1])
        profile = account_api(cid, 3000, "/api/v1/user", "GET", auth=user+":"+account["Password"])
        check(profile.get("is_admin"), "Forgejo administrator verification failed")
    elif app == "rocketchat":
        cid = compose(root, file, "ps", "-q", "web")
        result = account_api(cid, 3000, "/api/v1/login", "POST", dict(user=user, password=account["Password"]))
        check("admin" in result["data"]["me"]["roles"], "Rocket.Chat administrator verification failed")
        account_api(cid, 3000, "/api/v1/logout", "POST", {},
                    headers={"X-User-Id": result["data"]["userId"],
                             "X-Auth-Token": result["data"]["authToken"]})
    else:
        check(app == "filebrowser", "Unknown Hub account type")


def activate(root, req):
    account = initial_account(root, req)
    started = time.monotonic()
    images, env, file = root/"images", root/".env", root/"docker-compose.yaml"
    active, pending = images/"active.json", images/"pending.json"
    old = read(active)
    previous = json.loads(old or "{}")
    for image in set(req["Images"].values()):
        check(docker("image", "inspect", "-f", "{{.Id}}", image) == image, "Missing release image")
        docker("image", "tag", image, runtime_tag(image))
    stage = stage_path(root, req["Release"])
    stage.mkdir(mode=0o700)
    next_file = stage/"compose.yaml"
    write(next_file, req["Compose"])
    write(stage/"manifest.json", json.dumps(req.get("Manifest")))
    original = read(env)
    check(req.get("EnvStamp") in (None, stamp(env)), "Remote environment changed; replan")
    updated = environment(proposed_env(original, req, True), req, True)
    existed = env.exists()
    native_backup = req.get("Databases") and deployment_backups(root, req, previous)
    if updated != original or not existed:
        write(env, updated)
    if env.stat().st_mode & 0o777 != 0o600:
        os.chmod(env, 0o600)
    def restore_env():
        if not existed:
            env.unlink()
        elif updated != original:
            write(env, original)

    try:
        compose(root, next_file, "config", "--quiet")
    except Exception:
        restore_env()
        raise
    record = dict(Layout=req.get("Layout", ""), Bindings=req.get("Bindings") or {}, Release=req["Release"],
                  Source=req["Source"], Env=stamp(env), Compose=digest(req["Compose"]), Images=req["Images"],
                  Checks=req["Checks"], Routes=req["Routes"], Migration="none", Health="pending",
                  Strategy=req.get("Strategy") or "recreate", Previous=previous.get("Release",""),
                  Created=int(time.time()), Transferred=req.get("Transferred",0), Commit=req.get("Commit",""),
                  Compatibility=req.get("Compatibility",""), Schema=previous.get("Schema",""),
                  MigrationID=req.get("MigrationID",""))
    if old:
        write(stage/"previous.yaml", read(file))
        write(stage/"previous.json", old)
    m = req["Migration"]
    if m and record["MigrationID"] and (record["MigrationID"] == previous.get("MigrationID") or
                                        record["MigrationID"] in migration_ledger(root)):
        record["Migration"] = "unchanged"
    elif m:
        try:
            check(m.get("Backup") != "required" or m.get("BackupCommand") or native_backup, "Backup required")
            if m.get("BackupCommand"):
                progress("Running configured backup")
                migrate(root, next_file, m, m["BackupCommand"])
        except Exception:
            restore_env()
            record["Migration"] = "backup failed"
            journal(root, record, "failed")
            raise
        record["Migration"] = "started"
        journal(root, record, "pending")
        try:
            progress("Running migration")
            migrate(root, next_file, m, m["Command"])
        except Exception:
            record["Migration"] = "failed or interrupted"
            journal(root, record, "pending")
            raise
        record["Migration"] = "passed"
        track_migration(root, record)
        if not m.get("Compatible"):
            record["Schema"] = record["Release"]
        if m.get("Rollback"):
            record["Undo"] = digest(m["Service"] + "\n" + m["Rollback"])
    journal(root, record, "pending")
    try:
        if req.get("Preview"):
            progress("Checking candidate stack")
            staged_activation(root, req, record, next_file)
        else:
            if account:
                progress("Preparing first account")
                bootstrap_web(root, next_file, account)
            progress("Starting services")
            compose(root, next_file, *UP[:-1], "300", *(["--force-recreate"] if req["Force"] else []), timeout=330)
            progress("Checking service health")
            verify(root, next_file, req["Images"], req["Checks"])
            if account:
                progress("Setting up "+account["App"]+" account")
                provision_account(root, next_file, account)
                write(root/".glx-account.json", json.dumps({"Username": account["Username"]}))
            if "runner" in req["Images"] and json.loads(read(root/".glx-hub.json") or "{}").get("Runner"):
                progress("Registering Forgejo Actions runner")
                setup_runner(root, next_file)
            if req["Routes"] or previous.get("Routes"):
                proxy_change(req)
    except Exception:
        record["Health"] = "failed"
        record["Duration"] = int(1000*(time.monotonic()-started))
        journal(root, record, "pending")
        if not previous and not m and read(root/".glx-hub.json") and not record.get("PreviewActive"):
            # First activation has an exclusive, previously unused Compose identity.
            # Remove only its containers and network. Keep the environment and data.
            compose(root, next_file, "down")
            journal(root, record, "failed")
            pending.unlink()
        if req.get("AutoRollback") and previous and record["Schema"] == previous.get("Schema") and not record.get("PreviewActive"):
            path = ready_for_restore(root, record, previous)
            restore(root, previous, path, req["Domain"])
            journal(root, record, "rolled back")
            pending.unlink()
            raise Failure("New release failed. Previous release restored and verified")
        raise
    record.update(Health="passed", Duration=int(1000*(time.monotonic()-started)), Status="healthy")
    write(file, req["Compose"])
    journal(root, record, "healthy")
    write(active, json.dumps(record))
    pending.unlink()


def listeners():
    ports = set()
    for proto in ("tcp", "udp"):
        for suffix in ("", "6"):
            file = Path("/proc/net/" + proto + suffix)
            if suffix and not file.exists():
                continue
            for line in file.read_text().splitlines()[1:]:
                fields = line.split()
                if proto == "udp" or fields[3] == "0A":
                    ports.add(str(int(fields[1].split(":")[1], 16)) + "/" + proto)
    return ports


def inventory(roots, full=False, retries=2):
    ports = {key: "host" for key in listeners()}
    projects = {}
    reserved = {}
    for folder in roots:
        root = Path(folder)
        trusted(root, directory=True)
        trusted(root/"images", directory=True)
        active = read(root/"images"/"active.json")
        if active:
            projects["glx" + digest(folder)[:20]] = folder
            reserved.update(json.loads(active).get("Bindings") or {})
    containers = []
    ids = docker("ps", "-aq").split()
    for start in range(0, len(ids), 64):
        try:
            batch = json.loads(docker("inspect", *ids[start:start+64]))
        except Failure:
            # Containers can disappear between Docker's list and inspect calls.
            if retries and set(docker("ps", "-aq").split()) != set(ids):
                return inventory(roots, full, retries-1)
            raise
        for item in batch:
            labels = item["Config"].get("Labels") or {}
            project = labels.get("com.docker.compose.project", "")
            service = labels.get("com.docker.compose.service", "")
            owner = projects.get(project, "")
            if owner and labels.get("com.docker.compose.project.working_dir") != owner:
                owner = ""
            name = item["Name"].lstrip("/")
            containers.append(dict(Name=name, Project=project, Service=service,
                                   Owner=owner, Status=item["State"]["Status"]))
            bindings = item["NetworkSettings"].get("Ports") or item["HostConfig"].get("PortBindings") or {}
            for target, mappings in bindings.items():
                for mapping in mappings or []:
                    if not mapping.get("HostPort"):
                        continue
                    key = mapping["HostPort"] + "/" + target.split("/")[-1]
                    identity = owner + ":" + service + ":" + target if owner else "external/" + name
                    # A media bridge may require identical external and internal UDP ports.
                    if owner and key == target and target.endswith("/udp"):
                        prior = owner + ":" + service + ":10000/udp"
                        if reserved.get(prior) == key:
                            identity = prior
                    if ports.get(key) not in (None, "host", identity):
                        identity = "multiple owners"
                    ports[key] = identity
    for identity, port in reserved.items():
        ports.setdefault(port, identity)
    result = dict(Ports=ports, Containers=containers, Bindings=reserved)
    if full:
        patterns = ("nginx", "apache2", "haproxy", "caddy", "traefik")
        result["Proxies"] = sorted({name for name in patterns if any(
            name in c["Name"].lower() for c in containers) or
            subprocess.run(["systemctl", "is-active", "--quiet", name], capture_output=True,
                           timeout=10).returncode == 0})
        ram, available, swap, unused, disk, free = stats()
        first, idle = cpu()
        time.sleep(.3)
        last, now = cpu()
        storage = docker("info", "--format", "{{.DockerRootDir}}")
        result.update(CPUs=os.cpu_count(), Busy=round(100*(1-(now-idle)/max(1,last-first)),1),
                      RAM=ram, Memory=available, Swap=swap, SwapFree=unused, Disk=disk,
                      Free=free, DockerFree=shutil.disk_usage(storage).free,
                      Networks=docker("network", "ls", "--format", "{{.Name}}").splitlines(),
                      Volumes=docker("volume", "ls", "--format", "{{.Name}}").splitlines(),
                      Usage=docker("stats", "--no-stream", "--format", "{{.Name}} {{.CPUPerc}} {{.MemUsage}}").splitlines(),
                      DockerUsage=docker("system", "df", "--format", "{{.Type}} {{.Size}}").splitlines())
    return result


def profile_state(root, req):
    active = json.loads(read(root/"images"/"active.json") or "{}")
    if req["Action"] == "profile-info":
        keys = sorted(key for key, sep, _ in (line.partition("=") for line in read(root/".env").splitlines())
                      if sep and re.fullmatch("[a-zA-Z_][a-zA-Z_0-9]*", key))
        return dict(Keys=keys, ActiveRelease=active.get("Release",""),
                    Active=active.get("Source",""), Images=active.get("Images",{}))
    check(active.get("Health") == "passed", "Promotion requires a verified active release")
    dependency(root)
    routed(active.get("Routes"))
    if req["Action"] == "promotion-export":
        image = req["Target"]
        check(req["Expected"] == active["Release"] and image in active["Images"].values()
              and re.fullmatch("sha256:[0-9a-f]{64}", image), "Source release or image changed")
        with subprocess.Popen(["docker","image","save",image],stdin=subprocess.DEVNULL,
                              stdout=subprocess.PIPE, stderr=subprocess.DEVNULL) as proc:
            try:
                backup_stream(proc.stdout,None)
                check(proc.wait()==0,"Image export failed")
            finally:
                if proc.poll() is None:
                    proc.kill()
        return {}
    arch = {"x86_64":"amd64", "aarch64":"arm64"}.get(platform.machine())
    check(arch, "Unsupported promotion platform")
    return dict(Platform="linux/"+arch, ActiveRelease=active["Release"], Active=active["Source"],
                Images=active["Images"], Commit=active.get("Commit",""))


def dependency(root):
    active = json.loads(read(root/"images"/"active.json") or "{}")
    file = root/"docker-compose.yaml"
    check(active and not read(root/"images"/"pending.json") and
          digest(read(file)) == active["Compose"] and stamp(root/".env") == active["Env"],
          "Dependency missing or changed; deploy with --with-deps")
    verify(root, file, active["Images"], active["Checks"])
    return {}


def access(root, action, spec):
    client = Path(spec["Consumer"])
    trusted(client, directory=True)
    check(root != client and client.is_dir(), "Prepare a separate consumer directory first")
    with lock(root), lock(client):
        dependency(root)
        active = json.loads(read(root/"images"/"active.json"))
        check(spec["Service"] in active["Images"], "Provider service is not deployed")
        cid = compose(root, root/"docker-compose.yaml", "ps", "-q", spec["Service"])
        check(cid and "\n" not in cid, "Expected one running provider")
        password = b""
        if action == "grant":
            trusted(client/"images", directory=True)
            check(not read(client/"images"/"pending.json"), "Review pending consumer release")
            file = client/".env"
            key = spec["Credential"]
            old = read(file)
            text = environment(old, dict(Required=[] if spec["Generate"] else [key],
                                         Generate=[key] if spec["Generate"] else []), True)
            if text != old:
                write(file, text)
            value = next(line.partition("=")[2] for line in text.splitlines() if line.startswith(key + "="))
            check(re.fullmatch(r"[a-zA-Z0-9_./+@%=-]{1,4096}", value), "Expected a plain single-line credential")
            password = (value + "\n").encode()
        proc = subprocess.run(["docker", "exec", "-i", cid, spec["Hook"], spec["Account"], spec["Database"]],
                              input=password, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=120)
        check(proc.returncode == 0, "Access hook failed; inspect provider permissions and account state privately")
    return {}


def offline_install(req, stream):
    files = req["Bundle"] or []
    info = platform.freedesktop_os_release()
    check(info["ID"] == "ubuntu" and info["VERSION_ID"] in ("22.04", "24.04"), "Unsupported Ubuntu target")
    check(shutil.disk_usage("/var/tmp").free > sum(f["Size"] for f in files), "Insufficient staging space")
    if req["Dry"]:
        arch = {"x86_64":"amd64", "aarch64":"arm64"}.get(platform.machine(), "unknown")
        return dict(Ubuntu=info["VERSION_ID"], Platform="linux/"+arch, Report=[info["PRETTY_NAME"], platform.machine()])
    with tempfile.TemporaryDirectory(dir="/var/tmp") as tmp:
        packages = []
        archive = None
        for item in files:
            name = item["Name"]
            check(name == "images.tar" or re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9._+%:~-]*\.deb", name), "Invalid bundle file")
            path = Path(tmp)/name
            left = item["Size"]
            h = hashlib.sha256()
            with path.open("xb") as f:
                while left > 0:
                    b = stream.read(min(left, 1 << 20))
                    check(b, "Interrupted bundle")
                    left -= len(b)
                    f.write(b)
                    h.update(b)
            check(h.hexdigest() == item["Sum"], "Bundle verification failed")
            if name == "images.tar":
                archive = path
            else:
                packages.append(str(path))
        if packages:
            progress("Verifying local Ubuntu package set")
            # --no-download also prevents APT from staging local .deb files
            # on Noble. An empty sources file AND private lists disable all
            # remote candidates, including cached indexes on reused hosts.
            sources = Path(tmp)/"empty.list"
            sources.touch()
            lists = Path(tmp)/"lists"
            (lists/"partial").mkdir(parents=True)
            args = ["apt-get", "-o", "Dir::Etc::sourcelist="+str(sources),
                    "-o", "Dir::Etc::sourceparts=-", "-o", "Dir::State::lists="+str(lists),
                    "--no-remove", "--no-install-recommends", "-y", "install", *packages]
            for flags in (["--simulate"], []):
                progress("APT simulation" if flags else "Installing approved packages without downloads")
                proc = subprocess.run([args[0], *flags, *args[1:]], env=dict(os.environ, DEBIAN_FRONTEND="noninteractive"),
                                      stdin=subprocess.DEVNULL, capture_output=True, timeout=900)
                check(proc.returncode == 0, "Offline APT failed. Check dependencies, architecture and package state")
        if req.get("Target") == "server-recovery":
            proc = subprocess.run(["systemctl", "enable", "--now", "docker"], capture_output=True, timeout=160)
            check(proc.returncode == 0, "Could not start Docker after offline installation")
            docker("info", "-f", "{{.ServerVersion}}")
            docker("compose", "version")
        if archive:
            with archive.open("rb") as f:
                docker("image", "load", stdin=f, timeout=1200)
    return {}


def rank_sources(sources):
    import concurrent.futures
    def probe(ref):
        host = ref.split("/")[0]
        if "." not in host and ":" not in host:
            host = "registry-1.docker.io"
        conn = http.client.HTTPSConnection(host, timeout=4)
        start = time.monotonic()
        try:
            conn.request("GET", "/v2/")
            live = conn.getresponse().status in (200, 401)
            return (not live, ref != sources[0], time.monotonic()-start)
        except (OSError, http.client.HTTPException):
            return (True, True, 5)
        finally:
            conn.close()
    with concurrent.futures.ThreadPoolExecutor(12) as pool:
        return [ref for _, ref in sorted(zip(pool.map(probe, sources), sources))]


def pull_hub_image(ref, arch, timeout):
    # Docker suppresses layer byte counters on a pipe. Forward only counters.
    import errno
    import select
    args = ["pull", "--platform", "linux/"+arch, ref]
    try:
        master, slave = os.openpty()
    except OSError:
        return docker(*args, timeout=timeout)
    progress("Downloading image")
    deadline = time.monotonic()+timeout
    with os.fdopen(master, "rb", buffering=0) as stream, os.fdopen(slave, "wb") as tty:
        with subprocess.Popen(["docker", *args], stdout=tty, stdin=subprocess.DEVNULL,
                              stderr=subprocess.DEVNULL) as proc:
            tty.close()
            pending = b""
            try:
                while True:
                    if not select.select([stream], [], [], max(0, deadline-time.monotonic()))[0]:
                        raise Failure("Image download timed out")
                    try:
                        chunk = stream.read(8192)
                    except OSError as err:
                        if err.errno != errno.EIO:
                            raise
                        break
                    if not chunk:
                        break
                    *frames, pending = re.split(rb"[\r\n]", pending+chunk)
                    pending = pending[-512:]
                    for frame in frames:
                        if re.fullmatch(rb"[0-9a-f]{12,64}: (Downloading [ 0-9.=<>/\[\]kKMGTB]+|Download complete *|Pull complete *)", frame):
                            progress(frame.decode("ascii"))
                check(proc.wait(timeout=max(1, deadline-time.monotonic())) == 0, "Image download failed")
            finally:
                if proc.poll() is None:
                    proc.kill()


def hub_image(req):
    arch = {"x86_64": "amd64", "aarch64": "arm64"}.get(platform.machine())
    sources = req["Hub"]["Sources"]
    check(arch and sources and len(sources) <= 32, "Invalid image request")
    for ref in sources:
        if req["Offline"] and re.fullmatch("sha256:[0-9a-f]{64}", ref):
            continue
        check(re.fullmatch(r"[a-z0-9][a-z0-9.:_/-]*@sha256:[0-9a-f]{64}", ref)
              and (ref.partition("@")[2] == sources[0].partition("@")[2] or
                   (ref.startswith("docker-mirror.liara.ir/") and
                    ref.partition("@")[2] == req["Hub"].get("Child"))), "Invalid digest")
    for pull in ([False] if req["Offline"] else [False, True]):
        if pull and len(sources) > 1:
            sources = rank_sources(sources)
        deadline = time.monotonic() + 720
        for ref in sources:
            if time.monotonic() >= deadline:
                break
            try:
                if pull:
                    pull_hub_image(ref, arch, min(300, max(1, deadline-time.monotonic())))
                row = docker("image", "inspect", "-f", "{{.Os}}/{{.Architecture}} {{.Id}}", ref, optional=True)
                if row.startswith("linux/" + arch + " "):
                    return dict(Images={"image": row.split()[1]})
            except (Failure, subprocess.TimeoutExpired):
                continue
    return dict(Images={})


def hub_inventory(base):
    rows = []
    for root in sorted(base.iterdir()):
        if root.is_symlink() or not root.is_dir() or not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_.-]*", root.name):
            continue
        try:
            trusted(root, True)
            trusted(root/"images", True)
            metadata = read(root/".glx-hub.json")
            active = read(root/"images"/"active.json")
            if not active and not metadata:
                continue
            row = json.loads(metadata) if metadata else dict(Name=root.name)
            record = json.loads(active or "{}")
            state = "reserved"
            if active:
                file = root/"docker-compose.yaml"
                state = "drift"
                if digest(read(file)) == record["Compose"] and stamp(root/".env") == record["Env"]:
                    state = "stopped or changed"
                    try:
                        verify(root, file, record["Images"], [])
                        state = "running"
                    except Failure:
                        pass
            if read(root/"images"/"pending.json"):
                state = "pending"
            if metadata and not active and (root/"images"/"uninstalled.json").is_file():
                state = "uninstalled"
            rows.append(dict(row, Root=str(root), Status=state, Revision=record.get("Release", ""), Bindings=record.get("Bindings", {})))
        except (OSError, ValueError, KeyError, Failure, RuntimeError):
            rows.append(dict(Name=root.name, Root=str(root), Status="unverified"))
    return dict(Instances=rows)


def hub_capacity(base, app):
    arch = platform.machine()
    check(arch in ("x86_64", "aarch64"), "Unsupported Hub architecture")
    if app == "rocketchat" and arch == "x86_64":
        flags = [line.split() for line in Path("/proc/cpuinfo").read_text().splitlines()
                 if line.startswith("flags")]
        check(flags and all("avx" in row for row in flags), "Rocket.Chat requires AVX for MongoDB on x86_64")
    return dict(CPUs=os.cpu_count() or 0, Memory=stats()[1], Free=shutil.disk_usage(base).free)


def hub_manage(req, base=Path("/opt")):
    action = req["Action"]
    trusted(base, True)
    if action == "hub-list":
        return hub_inventory(base)
    if action == "hub-runtime":
        name = req["Hub"]["Name"]
        check(re.fullmatch("[a-z][a-z0-9-]{0,47}", name), "Invalid instance")
        root = base/("glx-"+name)
        trusted(root, True)
        marker = json.loads(read(root/".glx-hub.json") or "{}")
        return dict(**hub_capacity(base, req["Hub"].get("App")), Runner=marker.get("Runner", False), HubReserved=bool(marker), NeedsAccount=account_needed(root), Healthy=bool(shutil.which("docker") and docker("compose", "version", optional=True)
                                 and docker("info", "-f", "{{.ServerVersion}}", optional=True)
                                 and (not req["Domain"] or container())))
    h = req["Hub"]
    check(re.fullmatch("[a-z][a-z0-9-]{0,47}", h["Name"]) and
          re.fullmatch("[a-z][a-z0-9-]{0,47}", h["App"]), "Invalid Hub identity")
    root = base/("glx-" + h["Name"])
    marker = root/".glx-hub.json"
    identity = {k: h[k] for k in ("App", "Name", "Domain", "IP")}
    if h.get("Runner"):
        check(h["App"] == "forgejo", "Only Forgejo supports runners")
        identity["Runner"] = True
    with lock(base, wait=True):
        trusted(root, True)
        if not root.exists():
            check(action == "hub-init", "Unknown Hub instance")
            capacity = hub_capacity(base, h["App"])
            check(capacity["Free"] >= h["Disk"] << 20, "Insufficient disk space for " + h["Name"])
            if capacity["Memory"] < h["Memory"] << 20 or capacity["CPUs"] < h["CPU"]:
                check(h.get("AllowLowResources") is True,
                      "Insufficient CPU or RAM for " + h["Name"] + ". Retry to review available resources.")
            with tempfile.TemporaryDirectory(dir=base) as tmp:
                stage = Path(tmp)/"project"
                stage.mkdir(mode=0o750)
                write(stage/".glx-hub.json", json.dumps(identity))
                for sub in ("images", "data"):
                    (stage/sub).mkdir(mode=0o750)
                write(stage/".env", "")
                for folder, uid in (h.get("Owners") or {}).items():
                    check(re.fullmatch("[a-z0-9_-]+", folder) and 0 < uid < 65536, "Unsafe data directory")
                    dest = stage/"data"/folder
                    dest.mkdir(mode=0o700)
                    os.chown(dest, uid, uid)
                if identity.get("Runner"):
                    (stage/".glx-runner").mkdir(mode=0o700)
                stage.rename(root)
        check(json.loads(read(marker) or "{}") == identity, "Directory or instance already belongs to another deployment")
        with lock(root):
            trusted(root/"images", True)
            if action == "hub-init":
                return {}
            check(action in ("hub-remove", "hub-admin"), "Invalid Hub action")
            check(not read(root/"images"/"pending.json"), "Resolve pending release first")
            active = root/"images"/"active.json"
            record = json.loads(read(active) or "{}")
            check(record.get("Release", "") == h.get("Revision", ""), "Release changed during approval")
            if action == "hub-admin":
                check(record and h["App"] == "forgejo" and
                      re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}", h["Username"]) and
                      re.fullmatch(r"[^\s@-][^\s@]*@[^\s@]+", h["Email"]), "Invalid Git administrator")
                file = root/"docker-compose.yaml"
                check(digest(read(file)) == record["Compose"] and stamp(root/".env") == record["Env"],
                      "Deployment drift. Review before creating an administrator")
                verify(root, file, record["Images"], [])
                result = compose(root, file, "exec", "-T", "--user", "git", "web", h["App"],
                                 "admin", "user", "create", "--username", h["Username"],
                                 "--email", h["Email"], "--admin", "--random-password",
                                 "--must-change-password=true")
                return dict(Report=result.splitlines())
            if record:
                uninstall_release(root, record, req["Domain"])
            return {}


def uninstall_release(root, record, domain):
    file = root/"docker-compose.yaml"
    check(digest(read(file)) == record["Compose"] and stamp(root/".env") == record["Env"],
          "Deployment drift. Review before uninstall")
    if record.get("Routes"):
        proxy_change(dict(Root=str(root), Routes=[], Domain=domain))
    try:
        compose(root, file, "down")
    except Exception:
        if record.get("Routes"):
            proxy_change(dict(Root=str(root), Routes=record["Routes"], Domain=domain))
        raise
    active = root/"images"/"active.json"
    active.replace(root/"images"/"uninstalled.json")
    file.replace(root/"images"/"uninstalled.yaml")


def uninstall_projects(req):
    records = {}
    with contextlib.ExitStack() as locks:
        for folder in req["Roots"]:
            check(re.fullmatch(r"/opt/[a-zA-Z0-9][a-zA-Z0-9_.-]*",folder) and folder != "/opt/caddy", "Invalid project root")
            root = Path(folder)
            trusted(root, True)
            if not root.exists() and req["Force"]:
                continue
            check(root.is_dir(), "Project not deployed: "+folder)
            locks.enter_context(lock(root))
            trusted(root/"images", True)
            check(not read(root/"images"/"pending.json") and not read(root/".glx-restore.json"), "Resolve pending operations first")
            record = json.loads(read(root/"images"/"active.json") or "{}")
            if not record and req["Force"]:
                continue
            check(record and digest(read(root/"docker-compose.yaml")) == record["Compose"] and
                  stamp(root/".env") == record["Env"], "No matching active deployment in "+folder)
            records[folder] = record
        revision = digest(json.dumps(records))
        if req["Dry"]:
            return dict(Revision=revision, Report=[key+" · "+v["Release"] for key,v in records.items()])
        check(req["Expected"] == revision, "Project changed during approval")
        for folder, record in records.items():
            progress("Removing "+folder)
            uninstall_release(Path(folder), record, req["Domain"])
    return {}


def dispatch(req, stream):
    if req["Action"] in ("server-backup","server-restore"):
        return server_recovery(req, stream)
    if req["Action"] == "project-uninstall":
        return uninstall_projects(req)
    if req["Action"] == "hub-image":
        return hub_image(req)
    if req["Action"].startswith("hub-"):
        return hub_manage(req)
    if req["Action"] == "adopt":
        return adopt_action(req["Adopt"])
    if req["Action"] == "security":
        return security_action(req)
    if req["Action"] == "observe":
        return observe(req)
    if req["Action"] == "snapshot":
        return project_snapshot(req, stream)
    if req.get("Root"):
        check(not (Path(req["Root"])/".glx-restore.json").exists(), "Interrupted restore. Run glx restore PROJECT --abort")
    if req["Action"] == "operations":
        return operations(req, stream)
    if req["Action"] == "estimate":
        art = req["Upload"]
        trusted(CHUNKS.parent, directory=True)
        trusted(CHUNKS, directory=True)
        if docker("image", "inspect", "-f", "{{.Id}}", art["ID"], optional=True) == art["ID"]:
            return dict(ArchiveBytes=0)
        missing = {p["Sum"]: p["Bytes"] for p in art["Chunks"] if chunk_data(p) is None}
        return dict(ArchiveBytes=sum(missing.values()))
    if req["Action"] == "bundle":
        return offline_install(req, stream)
    if req["Action"].startswith("cache-"):
        return cache_operation(req)
    if req["Action"].startswith("cert-"):
        return certificates(req)
    if req["Action"] == "dashboard":
        ram, available, _, _, disk, free = stats()
        first, idle = cpu()
        time.sleep(.3)
        last, now = cpu()
        report = []
        for folder in req["Roots"]:
            root = Path(folder)
            trusted(root, directory=True)
            trusted(root/"images", directory=True)
            active = json.loads(read(root/"images"/"active.json") or "{}")
            state = "pending" if read(root/"images"/"pending.json") else active.get("Status", "undeployed")
            report.append(f'{folder}  ·  {state}  ·  {active.get("Release", "—")}')
        return dict(CPUs=os.cpu_count(), Busy=round(100*(1-(now-idle)/max(1,last-first)),1),
                    RAM=ram, Memory=available, Disk=disk, Free=free, Report=report)
    if req["Action"] in ("scan", "ports"):
        if not shutil.which("docker"):
            if req["Action"] == "ports":
                raise Failure("Docker unavailable; run glx setup")
            ram, available, swap, unused, disk, free = stats()
            first, idle = cpu()
            time.sleep(.3)
            last, now = cpu()
            return dict(NoDocker=True, CPUs=os.cpu_count(), Busy=round(100*(1-(now-idle)/max(1,last-first)),1),
                        RAM=ram, Memory=available,
                        Swap=swap, SwapFree=unused, Disk=disk, Free=free,
                        Ports={key: "host" for key in listeners()})
        return inventory(req["Roots"], req["Action"] == "scan")
    root = Path(req["Root"])
    trusted(root.parent, directory=True)
    for folder in (root, root/"images", root/"data"):
        trusted(folder, directory=True)
        check(folder.is_dir(), "Run glx setup first")
    action = req["Action"]
    if action in ("history", "info", "prune", "rollback", "status", "resume", "abort", "diff"):
        with lock(root):
            return release_action(root, req)
    if action in ("grant", "revoke"):
        return access(root, action, req["Access"])
    if action in ("profile-info", "promotion", "promotion-export"):
        with lock(root):
            return profile_state(root, req)
    if action == "dependency":
        return dependency(root)
    if action == "readiness":
        state = inspect_project(root, req)
        file = root/".env"
        present = [k for k, sep, v in (line.partition("=") for line in read(file).splitlines())
                   if sep and re.fullmatch("[A-Za-z_][A-Za-z_0-9]*", k) and v.strip() not in ("", "''", '""')]
        return dict(Free=state["Free"], CPUs=os.cpu_count(), Memory=stats()[1], Present=present,
                    Private=not file.exists() or file.stat().st_mode & 0o777 == 0o600)
    if action in ("inspect", "inventory"):
        state = inspect_project(root, req)
        if action == "inspect":
            marker = json.loads(read(root/".glx-hub.json") or "{}")
            state["Runner"] = marker.get("App") == "forgejo" and marker.get("Runner") is True
        return state
    with lock(root):
        if action in ("push", "pull"):
            file = root/".env"
            before = stamp(file)
            old = read(file)
            if action == "pull":
                check(stamp(file) == before, "Remote environment changed; replan")
                return dict(Env=old, EnvStamp=before)
            check(not read(root/"images"/"pending.json"), "Review pending release first")
            check(req["Force"] or not old or old == req["Env"], "Remote .env exists; use --force")
            environment(req["Env"], req)
            write(file, req["Env"])
            return {}
        state = inspect_project(root, req)
        check(state["Revision"] == req["Expected"], "Remote release or environment changed; replan")
        if action == "adopt-validate":
            # Use server-only interpolation before stopping any legacy service.
            env = environment(proposed_env(read(root/".env"), req, True), req, True)
            with tempfile.TemporaryDirectory(dir=root/"images") as tmp:
                candidate = Path(tmp)/"candidate.env"
                write(candidate, env)
                result = subprocess.run(["docker", "compose", "-p", compose_name(root, root/"docker-compose.yaml"),
                         "--project-directory", str(root), "--env-file", str(candidate), "-f", "-", "config", "--quiet"],
                         input=req["Compose"].encode(), capture_output=True, timeout=60)
                check(result.returncode == 0, "Server Compose validation failed. Check private environment and service settings")
            return {}
        if action in ("chunks", "missing", "assemble"):
            return transfer(root, req, stream)
        if action == "upload":
            check(state["Free"] > req["Upload"]["Size"]*2 + req["Upload"]["Bytes"], "Insufficient Docker space")
            receive(root, req, stream)
        elif action == "activate":
            marker = read(root/"images"/"adoption.json")
            check(marker or not req.get("Adoption"), "Missing adoption journal")
            if marker:
                state = json.loads(marker)
                check(state["phase"] == "complete" or
                      (state["phase"] == "copied" and state["id"] == req.get("Adoption")),
                      "Adoption in progress. Run glx adopt status")
            guard = lock(root.parent, wait=True) if req.get("Bindings") else contextlib.nullcontext()
            with guard:
                if req.get("Bindings"):
                    taken = inventory(req.get("Workspace") or [str(root)])["Ports"]
                    for identity, port in req["Bindings"].items():
                        check(taken.get(port) in (None, identity), "Port changed; replan " + port)
                activate(root, req)
            cleanup_verified(root)
        else:
            raise Failure("Unknown operation")
        return {}


def serve():
    os.umask(0o077)
    if not globals().get("local_mode"):
        os.environ.clear()
        os.environ.update(PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
                      HOME="/root", DOCKER_HOST="unix:///var/run/docker.sock")
    try:
        stream = sys.stdin.buffer
        print(json.dumps(dict(State=dispatch(json.loads(stream.readline()), stream))))
    except Failure as err:
        print(json.dumps(dict(Error=str(err))))
    except Exception:
        print(json.dumps(dict(Error="Deployment failed; review protected host files, permissions and Docker state")))
