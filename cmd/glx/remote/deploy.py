"""Deployment operations appended to host.py in the ephemeral SSH process."""
import contextlib
import hashlib
import http.client
import re
import secrets

if __name__ != "__main__":
    from host import (CADDY, SITE, MARK, NETWORK, Path, container, fcntl, json,
                      os, platform, require, shutil, subprocess, sys, tempfile,
                      time, trusted, write, stats, cpu)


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


def compose(root, file, *args, timeout=120):
    return docker("compose", "-p", "glx" + digest(str(root))[:20],
                  "--project-directory", str(root), "--env-file", str(root/".env"),
                  "-f", str(file), *args, timeout=timeout)


def runtime_tag(image):
    return "glx-runtime:" + image.split(":")[1]


def verify(root, file, images, checks):
    for service, image in images.items():
        cid = compose(root, file, "ps", "-q", service)
        check(cid and "\n" not in cid, "Expected one running container for " + service)
        data = json.loads(docker("inspect", cid))[0]
        state = data["State"]
        check(data["Image"] == image and state["Running"] and
              state.get("Health", {}).get("Status", "healthy") == "healthy",
              "Service not healthy: " + service)
        for endpoint in checks or []:
            if endpoint["Service"] != service:
                continue
            network = "glx" + digest(str(root))[:20] + "_default"
            ip = data["NetworkSettings"]["Networks"][network]["IPAddress"]
            deadline = time.monotonic() + 30
            while True:
                conn = http.client.HTTPConnection(ip, endpoint["Port"], timeout=3)
                try:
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


def candidate(text, req):
    domain = req["Domain"]
    placeholder = f'{MARK}\n{domain} {{\n    respond "Service unavailable" 503\n}}\n'
    if text == placeholder:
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
    sites = {}
    for root, routes in owners.items():
        for r in routes:
            paths = sites.setdefault(r["Domain"], {})
            check(r["Path"] not in paths, "Caddy route already owned by another project")
            alias = "glx-" + digest(root + "/" + r["Service"])[:20]
            paths[r["Path"]] = f'{alias}:{r["Port"]}'
    lines = [BEGIN + json.dumps(owners, sort_keys=True)]
    for site, paths in sorted(sites.items()):
        check(not re.search(r"(?im)^\s*(?:https?://)?" + re.escape(site) + r"(?=[,:\s{])", text),
              "Unmanaged Caddy site already exists for " + site)
        lines.append(site + " {")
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
        url = "https://" + r["Domain"] + r["Path"]
        for _ in range(10):
            p = subprocess.run(["curl", "--silent", "--noproxy", "*", "--max-time", "3",
                                "--resolve", r["Domain"] + ":443:127.0.0.1",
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
        check(not req["Offline"] or not active.get("Routes") or req["Routes"],
              "Offline mode cannot remove TLS routes")
    if healthy and req["Action"] == "inspect":
        try:
            verify(root, file, active["Images"], active["Checks"])
            if not req["Offline"]:
                routed(active.get("Routes"))
        except Failure:
            healthy = False
    return dict(Memory=stats()[1], Platform="linux/" + arch, Revision=digest(raw + before),
                Active=active.get("Source",""), Healthy=healthy, Images=images,
                Bindings=active.get("Bindings", {}), Layout=active.get("Layout", ""),
                Free=min(shutil.disk_usage(root/"images").free, shutil.disk_usage(storage).free))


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


def activate(root, req):
    images, env, file = root/"images", root/".env", root/"docker-compose.yaml"
    active, pending = images/"active.json", images/"pending.json"
    old = read(active)
    for image in set(req["Images"].values()):
        check(docker("image", "inspect", "-f", "{{.Id}}", image) == image, "Missing release image")
        docker("image", "tag", image, runtime_tag(image))
    stage = images/req["Release"]
    stage.mkdir(mode=0o700)
    next_file = stage/"compose.yaml"
    write(next_file, req["Compose"])
    original = read(env)
    check(req.get("EnvStamp") in (None, stamp(env)), "Remote environment changed; replan")
    updated = environment(proposed_env(original, req, True), req, True)
    existed = env.exists()
    if updated != original or not env.exists():
        write(env, updated)
    if env.stat().st_mode & 0o777 != 0o600:
        os.chmod(env, 0o600)
    try:
        compose(root, next_file, "config", "--quiet")
    except Exception:
        if not existed:
            env.unlink()
        elif updated != original:
            write(env, original)
        raise
    record = dict(Layout=req.get("Layout", ""), Bindings=req.get("Bindings") or {}, Release=req["Release"], Source=req["Source"], Env=stamp(env),
                  Compose=digest(req["Compose"]), Images=req["Images"],
                  Checks=req["Checks"], Routes=req["Routes"], Migration="none")
    if old:
        write(stage/"previous.yaml", read(file))
        write(stage/"previous.json", old)
    m = req["Migration"]
    if m:
        record["Migration"] = "started"
        write(pending, json.dumps(record))
        try:
            compose(root, next_file, "run", "--rm", "--no-deps", "--pull", "never",
                    "--entrypoint", "/bin/sh", m["Service"], "-ec", m["Command"], timeout=900)
        except Exception:
            record["Migration"] = "failed or interrupted"
            write(pending, json.dumps(record))
            raise
        record["Migration"] = "passed"
    write(pending, json.dumps(record))
    args = ["up", "-d", "--no-build", "--pull", "never", "--wait", "--wait-timeout", "90"]
    if req["Force"]:
        args.append("--force-recreate")
    compose(root, next_file, *args)
    verify(root, next_file, req["Images"], req["Checks"])
    if req["Routes"] or json.loads(old or "{}").get("Routes"):
        proxy_change(req)
    write(file, req["Compose"])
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


def inventory(roots, full=False):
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
        for item in json.loads(docker("inspect", *ids[start:start+64])):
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


def dispatch(req, stream):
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
    if action in ("grant", "revoke"):
        return access(root, action, req["Access"])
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
        return inspect_project(root, req)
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
        if action == "upload":
            check(state["Free"] > req["Upload"]["Size"]*2 + req["Upload"]["Bytes"], "Insufficient Docker space")
            receive(root, req, stream)
        elif action == "activate":
            guard = lock(root.parent, wait=True) if req.get("Bindings") else contextlib.nullcontext()
            with guard:
                if req.get("Bindings"):
                    taken = inventory(req.get("Workspace") or [str(root)])["Ports"]
                    for identity, port in req["Bindings"].items():
                        check(taken.get(port) in (None, identity), "Port changed; replan " + port)
                activate(root, req)
        else:
            raise Failure("Unknown operation")
        return {}


def serve():
    os.umask(0o077)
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
