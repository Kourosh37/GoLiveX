"""Database adapters and service operations embedded after deploy.py."""

import datetime
import base64
import urllib.parse
from zoneinfo import ZoneInfo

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
        contextlib,
        hashlib,
        gzip,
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
        compose_name,
        migration_ledger,
    )


def emit(**event):
    print(json.dumps(event), flush=True)


def safe(text):
    return "".join(ch for ch in text if ch.isprintable() or ch in "\n\t")


def checksum(file):
    h = hashlib.sha256()
    with file.open("rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def backup_stream(src, dest, size=None):
    total = 0
    start = last = time.monotonic()
    while size is None or total < size:
        buf = src.read(192 * 1024 if size is None else min(192 * 1024, size - total))
        if not buf:
            break
        if dest is None:
            emit(Data=base64.b64encode(buf).decode(), TransferTotal=size or 0)
        else:
            dest.write(buf)
        total += len(buf)
        now = time.monotonic()
        if dest is not None and now - last >= 1:
            rate = total / (now - start)
            eta = f" / {size} bytes · ETA {(size - total) / rate:.0f}s" if size else " bytes"
            progress(f"{total}{eta} · {rate / 1048576:.2f} MiB/s")
            last = now
    check(total and (size is None or total == size), "Incomplete or empty backup")
    return total


def run_db(args, data=None, source=None, dest=None):
    try:
        p = subprocess.run(
            args,
            input=data,
            stdin=(source or subprocess.DEVNULL) if data is None else None,
            stdout=dest or subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            timeout=1500,
        )
    except (OSError, subprocess.TimeoutExpired):
        raise Failure("Database tool unavailable or timed out. Check installed tools and database state")
    check(
        not p.returncode,
        "Database operation failed. Check native tools, credentials and database logs privately",
    )
    return (p.stdout or b"").decode(errors="replace").strip()


def db_env(root):
    path = root / ".env"
    if not path.exists():
        return {}
    values = {}
    for line in path.read_text().splitlines():
        key, sep, val = line.partition("=")
        if sep:
            values[key.strip()] = val.strip().strip("'\"")
    return values


def compose_args(root, op):
    if op.get("Local"):
        return ["compose", "-f", op["LocalCompose"]]
    file = root / "docker-compose.yaml"
    trusted(file)
    check(file.is_file(), "No managed Compose release")
    return [
        "compose",
        "-p",
        compose_name(root, file),
        "--project-directory",
        str(root),
        "--env-file",
        str(root / ".env"),
        "-f",
        str(file),
    ]


def inventory_services(args):
    ids = docker(*args, "ps", "-aq").split()
    if not ids:
        return {}
    result = {}
    for row in json.loads(docker("inspect", *ids)):
        labels = row["Config"]["Labels"]
        if labels.get("com.docker.compose.oneoff", "").lower() == "true":
            continue
        name = labels["com.docker.compose.service"]
        check(name not in result, "Select a single-instance Compose stack")
        result[name] = row
    return result


def service_operation(root, op, args, services, revision, req):
    action = op["Action"]
    names = [op["Service"]] if op["Service"] else sorted(services)
    check(names and all(n in services for n in names), "No matching managed containers")
    if action in ("start", "restart"):
        names = [n for n in names if (services[n].get("Config", {}).get("Labels") or {}).get("io.golivex.job") != "completion"]
        check(names, "Completion jobs run during deployment only")
    ids = [services[n]["Id"] for n in names]
    if action == "status":
        report = []
        for n in names:
            state = services[n]["State"]
            item = dict(
                service=n,
                status=state["Status"],
                health=state.get("Health", {}).get("Status", "-"),
                restarts=services[n]["RestartCount"],
                started=state["StartedAt"],
            )
            report.append(json.dumps(item) if op["AsJSON"] else " · ".join(map(str, item.values())))
        return dict(Report=report)
    if req["Dry"]:
        return dict(Revision=revision, Report=[action + " · " + ", ".join(names)])
    if action == "logs":
        command = ["docker", *args, "logs", "--no-color", "--timestamps", "--tail", str(op["Tail"])]
        with subprocess.Popen(
            command + (["--follow"] if op["Follow"] else []) + names,
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
        ) as p:
            try:
                values = [value for line in read(root/".env").splitlines()
                          for key, sep, value in [line.partition("=")] if sep and len(value) >= 8]
                for line in p.stdout:
                    text = safe(line.decode(errors="replace"))
                    for value in values:
                        text = text.replace(value, "[redacted]")
                    if re.search(r"(?i)(password|access.token|secret)\s*[:=]", text):
                        text = "[sensitive log entry redacted]\n"
                    emit(Line=text)
                check(not p.wait(), "Log stream ended unexpectedly")
            finally:
                if p.poll() is None:
                    p.terminate()
    elif action == "monitor":
        while True:
            fmt = (
                "{{json .}}"
                if op["AsJSON"]
                else "{{.Name}} · CPU {{.CPUPerc}} · RAM {{.MemUsage}} · NET {{.NetIO}} · DISK {{.BlockIO}}"
            )
            emit(Line=safe(docker("stats", "--no-stream", "--format", fmt, *ids)) + "\n")
            if not op["Follow"]:
                break
            time.sleep(2)
    else:
        check(action in ("start", "stop", "restart"), "Unsupported service action")
        docker(*args, action, *names, timeout=180)
        return service_operation(
            root, dict(op, Action="status"), args, inventory_services(args), revision, req
        )
    return {}


SQLITE = """
import sqlite3,sys,os,tempfile
path,action=sys.argv[1:]
db=sqlite3.connect('file:'+path+'?mode=rw',uri=True)
if action=='version':
 print(sqlite3.sqlite_version)
elif action=='sql':
 text=sys.stdin.read()
 if text.strip().lower().startswith('select'):
  for row in db.execute(text):print(row)
 else:db.executescript(text)
else:
 with tempfile.TemporaryDirectory() as d:
  name=d+'/tmp.sqlite'
  if action=='restore':
   import shutil
   with open(name,'wb') as f:shutil.copyfileobj(sys.stdin.buffer,f)
  tmp=sqlite3.connect(name)
  if action=='backup':db.backup(tmp)
  if tmp.execute('pragma integrity_check').fetchone()!=('ok',):raise RuntimeError()
  if action=='restore':tmp.backup(db)
  tmp.close()
  if action=='backup':
   import shutil
   with open(name,'rb') as f:shutil.copyfileobj(f,sys.stdout.buffer)
db.close()
"""

# Only fixed shell fragments are executed. Database names and paths are positional.
PG = 'export PGPASSWORD="${POSTGRES_PASSWORD:-}"; exec "$@"'
MYSQL = 'export MYSQL_PWD="${MYSQL_ROOT_PASSWORD:-${MARIADB_ROOT_PASSWORD:-}}"; exec "$@"'
REDIS = 'if [ -n "${REDIS_PASSWORD:-}" ]; then export REDISCLI_AUTH="$REDIS_PASSWORD"; fi; exec redis-cli --no-auth-warning --raw "$@"'
MSSQL = '''export SQLCMDPASSWORD="$MSSQL_SA_PASSWORD"
bin=/opt/mssql-tools18/bin/sqlcmd
[ -x "$bin" ] || bin=/opt/mssql-tools/bin/sqlcmd
exec "$bin" -C -b -S localhost -U sa -h -1 -W "$@"'''


class Database:
    def __init__(self, root, op, row):
        self.op, self.root, self.spec = op, root, op["DB"]
        self.engine = self.spec["Engine"]
        self.service = self.spec["Service"]
        self.settings = self.spec["Backup"]
        self.parent = root / ".golivex" / "backups" if op.get("Local") else root / "backups"
        self.store = self.parent / op["Alias"]
        if not op.get("Local"):
            trusted(self.parent, True)
            trusted(self.store, True)
        check(
            not self.store.is_symlink() and not self.parent.is_symlink(),
            "Refusing symlinked backup storage",
        )
        if row is None:
            self.name = op["Alias"]
            self.version = "archive"
            return
        self.cid = row["Id"]
        self.env = db_env(root)
        values = dict(x.split("=", 1) for x in row["Config"]["Env"] if "=" in x)
        self.user = values.get("POSTGRES_USER", "postgres")
        name = self.spec.get("Name")
        if not name and not self.spec.get("URL") and self.engine not in ("sqlite", "redis"):
            names = set()
            for key, value in self.env.items():
                if key.endswith(("_URL", "_URI", "_DSN")) and "://" in value:
                    url = urllib.parse.urlsplit(value)
                    if url.hostname == self.service and url.path.strip("/"):
                        names.add(url.path.strip("/"))
            check(len(names) < 2, "Ambiguous database URLs. Configure url_env explicitly")
            name = next(iter(names), None)
        if self.spec.get("URL"):
            url = urllib.parse.urlsplit(self.env.get(self.spec["URL"], ""))
            check(
                url.hostname in (self.service, "localhost", "127.0.0.1") and url.path.strip("/"),
                "url_env must identify the configured database service and database",
            )
            check(not name or name == url.path.strip("/"), "Configured name differs from url_env")
            name = name or url.path.strip("/")
        defaults = dict(
            postgres=values.get("POSTGRES_DB", self.user),
            mysql=values.get("MYSQL_DATABASE"),
            mariadb=values.get("MARIADB_DATABASE") or values.get("MYSQL_DATABASE"),
            mongodb=values.get("MONGO_INITDB_DATABASE"),
            sqlite="sqlite",
            redis="redis",
        )
        self.name = name or defaults.get(self.engine)
        check(
            self.name and re.fullmatch("[a-zA-Z_][a-zA-Z_0-9]{0,62}", self.name),
            "Set database.name to a simple database identifier",
        )
        self.version = self.probe()

    def cmd(self, *args):
        return ["docker", "exec", "-i", self.cid, *args]

    def shell(self, script, *args):
        return self.cmd("sh", "-ec", script, "glx", *args)

    def mysql(self, dump=False):
        name = "mariadb" if self.engine == "mariadb" else "mysql"
        if dump:
            name += "-dump" if name == "mariadb" else "dump"
        return self.shell(MYSQL, name, "-uroot")

    def pg(self, tool, *args):
        return self.shell(PG, tool, "-U", self.user, *args)

    def sql_cmd(self, name):
        if self.engine == "postgres":
            return self.pg("psql", "-X", "-At", "-v", "ON_ERROR_STOP=1", "-d", name)
        if self.engine in ("mysql", "mariadb"):
            return (
                self.mysql()
                + ["--batch", "--skip-column-names", "--binary-mode"]
                + ([name] if name else [])
            )
        if self.engine == "sqlite":
            return self.cmd("python3", "-c", SQLITE, self.spec["Path"], "sql")
        if self.engine == "sqlserver":
            return self.shell(MSSQL, "-x", "-d", name)
        raise Failure("SQL requires a relational database")

    def sql(self, text, name=None):
        return run_db(self.sql_cmd(self.name if name is None else name), data=text.encode() + b"\n")

    def mongo(self, tool, *args):
        # MongoDB tools accept a password in a private configuration file.
        return self.shell(
            """
            if [ -z "${MONGO_INITDB_ROOT_USERNAME:-}" ]; then exec "$@"; fi
            tmp=$(mktemp)
            trap 'rm -f "$tmp"' EXIT
            mongosh --nodb --quiet --eval 'print("password: "+JSON.stringify(process.env.MONGO_INITDB_ROOT_PASSWORD))' > "$tmp"
            "$@" --config="$tmp" --authenticationDatabase=admin --username="$MONGO_INITDB_ROOT_USERNAME"
        """,
            tool,
            *args,
        )

    def mongo_query(self, expression):
        auth = 'if(process.env.MONGO_INITDB_ROOT_USERNAME){db.getSiblingDB("admin").auth(process.env.MONGO_INITDB_ROOT_USERNAME,process.env.MONGO_INITDB_ROOT_PASSWORD)};'
        return run_db(self.cmd("mongosh", self.name, "--quiet", "--eval", auth + expression))

    def probe(self):
        if self.engine == "sqlite":
            result = run_db(self.cmd("python3", "-c", SQLITE, self.spec["Path"], "version"))
        elif self.engine == "redis":
            result = (
                run_db(self.shell(REDIS, "INFO", "server")).partition("redis_version:")[2].splitlines()[0]
            )
        elif self.engine == "mongodb":
            result = self.mongo_query("db.version()")
        elif self.engine == "sqlserver":
            result = self.sql("SELECT CONVERT(varchar,SERVERPROPERTY('ProductVersion'))")
        elif self.engine == "postgres":
            result = self.sql("SHOW server_version")
        else:
            result = self.sql("SELECT VERSION()")
        match = re.search(r"\d+(?:\.\d+)+", result)
        check(match, "Could not determine database version")
        return match.group()

    def size(self):
        if self.engine == "postgres":
            return int(self.sql("SELECT pg_database_size(current_database())"))
        if self.engine in ("mysql", "mariadb"):
            return int(
                self.sql(
                    "SELECT COALESCE(SUM(data_length+index_length),0) FROM information_schema.tables WHERE table_schema=DATABASE()"
                )
            )
        if self.engine == "sqlite":
            return int(run_db(self.cmd("stat", "-c", "%s", self.spec["Path"])))
        if self.engine == "redis":
            return int(
                re.search(r"used_memory:(\d+)", run_db(self.shell(REDIS, "INFO", "memory"))).group(1)
            )
        if self.engine == "sqlserver":
            return int(
                self.sql("SET NOCOUNT ON; SELECT SUM(CAST(size AS bigint))*8192 FROM sys.database_files")
            )
        return int(self.mongo_query("db.stats().dataSize"))

    def dump(self, path, schema=False, name=None):
        name = name or self.name
        check(
            not schema or self.engine in ("postgres", "mysql", "mariadb"),
            "Schema-only unsupported on this engine",
        )
        if self.engine == "postgres":
            command = self.pg("pg_dump", "-Fc", "-Z0", "-d", name) + (["--schema-only"] if schema else [])
        elif self.engine in ("mysql", "mariadb"):
            command = (
                self.mysql(True)
                + ["--single-transaction", "--quick", "--routines", "--events"]
                + (["--no-data"] if schema else [])
                + [name]
            )
        elif self.engine == "mongodb":
            command = self.mongo("mongodump", "--archive", "--db", name)
        elif self.engine == "sqlite":
            command = self.cmd("python3", "-c", SQLITE, self.spec["Path"], "backup")
        elif self.engine == "redis":
            command = self.shell("""
                if [ -n "${REDIS_PASSWORD:-}" ]; then export REDISCLI_AUTH="$REDIS_PASSWORD"; fi
                tmp=$(mktemp)
                trap 'rm -f "$tmp"' EXIT
                redis-cli --no-auth-warning --rdb "$tmp" >/dev/null
                redis-check-rdb "$tmp" >/dev/null
                cat "$tmp"
            """)
        else:
            remote = "/var/opt/mssql/data/glx-" + secrets.token_hex(10) + ".bak"
            try:
                self.sql(f"BACKUP DATABASE [{name}] TO DISK=N'{remote}' WITH COPY_ONLY,CHECKSUM")
                self.sql(f"RESTORE VERIFYONLY FROM DISK=N'{remote}' WITH CHECKSUM", "master")
                with path.open("wb") as target:
                    run_db(self.cmd("cat", remote), dest=target)
            finally:
                run_db(self.cmd("rm", "-f", remote))
            return
        with (
            path.open("wb") as target,
            subprocess.Popen(
                command, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL
            ) as process,
        ):
            try:
                backup_stream(process.stdout, target)
                check(process.wait() == 0, "Database export failed. Check dump tools and credentials")
            finally:
                if process.poll() is None:
                    process.kill()

    def validate(self, path):
        with path.open("rb", buffering=0) as f:
            start = f.read(128)
            check(start, "Empty database file")
            if self.engine == "postgres":
                check(start.startswith(b"PGDMP"), "Expected pg_dump custom format")
                f.seek(0)
                run_db(self.cmd("pg_restore", "--file=-"), source=f, dest=subprocess.DEVNULL)
            elif self.engine == "sqlite":
                check(start.startswith(b"SQLite format 3\0"), "Invalid SQLite backup")
                import sqlite3

                with contextlib.closing(
                    sqlite3.connect(path.as_uri() + "?mode=ro&immutable=1", uri=True)
                ) as conn:
                    check(
                        conn.execute("PRAGMA integrity_check").fetchone() == ("ok",),
                        "SQLite integrity check failed",
                    )
            elif self.engine == "redis":
                check(start.startswith(b"REDIS"), "Invalid RDB backup")
            elif self.engine in ("mysql", "mariadb"):
                check(
                    b"\0" not in start and re.search(rb"(?i)(--|/\*|CREATE|SET|INSERT)", start),
                    "Expected a SQL dump",
                )
            elif self.engine == "mongodb":
                check(start.startswith(bytes.fromhex("6de29981")), "Expected mongodump archive")

    def crypt(self, src, dest, decrypt=False):
        secret = self.env.get(self.settings.get("Password") or "GLX_BACKUP_PASSWORD")
        check(
            secret and len(secret) >= 16 and shutil.which("gpg"),
            "Need GnuPG and a backup passphrase of at least 16 characters in .env",
        )
        with tempfile.TemporaryDirectory() as home:
            run_db(
                [
                    "gpg",
                    "--homedir",
                    home,
                    "--batch",
                    "--quiet",
                    "--pinentry-mode",
                    "loopback",
                    "--passphrase-fd",
                    "0",
                    "--output",
                    str(dest),
                    *(
                        ["--decrypt"]
                        if decrypt
                        else ["--symmetric", "--cipher-algo", "AES256", "--compress-algo", "none"]
                    ),
                    str(src),
                ],
                data=secret.encode() + b"\n",
            )

    def unpack(self, src, directory, filename):
        if filename.endswith(".gpg"):
            out = directory / "decrypted"
            self.crypt(src, out, True)
            src, filename = out, filename[:-4]
        if filename.endswith(".gz"):
            out = directory / "expanded"
            with gzip.open(src, "rb") as source, out.open("wb") as target:
                while buf := source.read(1 << 20):
                    check(
                        shutil.disk_usage(directory).free > len(buf) + (32 << 20),
                        "Insufficient space for decompression",
                    )
                    target.write(buf)
            src = out
        self.validate(src)
        return src

    def pg_import(self, path, target):
        self.sql(f'CREATE DATABASE "{target}" TEMPLATE template0', "postgres")
        try:
            with path.open("rb") as src:
                run_db(
                    self.pg("pg_restore", "--single-transaction", "--no-owner", "--no-acl", "-d", target),
                    source=src,
                    dest=subprocess.DEVNULL,
                )
            self.sql("SELECT 1", target)
        except Exception:
            self.sql(f'DROP DATABASE "{target}"', "postgres")
            raise

    def masked_dump(self, raw):
        rules = self.spec.get("Anonymize")
        check(self.engine == "postgres" and rules, "Configure PostgreSQL anonymize rules first")
        temp = "glx_mask_" + secrets.token_hex(8)
        self.pg_import(raw, temp)
        try:
            for field, mode in rules.items():
                table, col = field.split(".")
                check(
                    all(re.fullmatch("[a-zA-Z_][a-zA-Z_0-9]*", v) for v in (table, col)),
                    "Invalid masking rule",
                )
                replacement = {
                    "null": "NULL",
                    "redact": "'REDACTED'",
                    "hash": "gen_random_uuid()::text",
                    "email": "gen_random_uuid()::text || '@example.invalid'",
                }[mode]
                self.sql(f'UPDATE public."{table}" SET "{col}"={replacement}', temp)
            self.dump(raw, name=temp)
        finally:
            self.sql(f'DROP DATABASE "{temp}"', "postgres")

    def backup(self, reason, active):
        started = time.monotonic()
        now = datetime.datetime.now(ZoneInfo(self.settings.get("Timezone") or "UTC"))
        key = now.strftime("%Y-%m-%d_%H-%M-%S_%f%z") + "-" + secrets.token_hex(4)
        self.store.mkdir(mode=0o700, parents=True, exist_ok=True)
        size = self.size()
        check(shutil.disk_usage(self.store).free > size * 2 + (32 << 20), "Insufficient space for backup")
        progress("Creating " + reason + " backup · " + self.engine + " · " + str(size) + " database bytes")
        with tempfile.TemporaryDirectory(dir=self.store) as work:
            folder = Path(work)
            raw = folder / "database.dump"
            self.dump(raw, self.op.get("Schema", False))
            self.validate(raw)
            if self.op.get("Mask"):
                self.masked_dump(raw)
                self.validate(raw)
            original = raw.stat().st_size
            raw_checksum = checksum(raw)
            file = raw
            if self.op.get("Compress") or self.settings["Compression"] == "gzip":
                progress("Compressing backup")
                file = folder / "database.dump.gz"
                with raw.open("rb") as source, gzip.open(file, "wb") as target:
                    backup_stream(source, target, original)
                raw.unlink()
            if self.op.get("Encrypt") or self.settings["Encryption"]:
                progress("Encrypting backup")
                encrypted = folder / (file.name + ".gpg")
                self.crypt(file, encrypted)
                file.unlink()
                file = encrypted
            progress("Verifying backup")
            with tempfile.TemporaryDirectory(dir=folder) as temp:
                decoded = self.unpack(file, Path(temp), file.name)
                check(
                    decoded.stat().st_size == original and checksum(decoded) == raw_checksum,
                    "Encoded backup mismatch",
                )
            meta = dict(
                ID=key,
                Created=now.isoformat(),
                Timezone=str(now.tzinfo),
                Database=self.name,
                Project=self.op["Project"],
                Engine=self.engine,
                Version=self.version,
                Reason=reason,
                Release=active.get("Release", ""),
                Commit=active.get("Commit", ""),
                Migration=active.get("Migration", ""),
                DatabaseBytes=size,
                DumpBytes=original,
                Bytes=file.stat().st_size,
                Filename=file.name,
                Checksum=checksum(file),
                SchemaOnly=bool(self.op.get("Schema")),
                Masked=bool(self.op.get("Mask")),
                DurationMS=round((time.monotonic() - started) * 1000),
            )
            (folder / "metadata.json").write_text(json.dumps(meta))
            (folder / "SHA256SUMS").write_text(meta["Checksum"] + "  " + file.name + "\n")
            for item in folder.iterdir():
                with item.open("rb") as f:
                    os.fsync(f.fileno())
            folder.rename(self.store / key)
        progress("Verified backup " + key + " · " + str(meta["Bytes"]) + " bytes")
        return meta

    def stored(self, key, verify_sum=True):
        check(re.fullmatch(r"[0-9_-]+[+-]\d{4}-[a-f0-9]{8}", key), "Invalid backup ID")
        directory = self.store / key
        check(directory.is_dir() and not directory.is_symlink(), "Backup not found")
        metadata = directory / "metadata.json"
        check(metadata.is_file() and not metadata.is_symlink(), "Missing metadata")
        meta = json.loads(metadata.read_text())
        check(
            meta["ID"] == key and re.fullmatch(r"database\.dump(\.gz)?(\.gpg)?", meta["Filename"]),
            "Invalid backup manifest",
        )
        file = directory / meta["Filename"]
        check(file.is_file() and not file.is_symlink(), "Missing backup")
        if verify_sum:
            check(checksum(file) == meta["Checksum"], "Backup checksum mismatch")
        return file, meta

    def history(self):
        if not self.store.exists():
            return []
        return [
            self.stored(p.name, False)[1]
            for p in sorted(self.store.iterdir(), reverse=True)
            if re.fullmatch(r"[0-9_-]+[+-]\d{4}-[a-f0-9]{8}", p.name)
        ]

    def prune(self):
        policy = self.settings["Retention"]
        if not any(policy.values()):
            return
        buckets = {k: set() for k in policy}
        scheduled = sorted(
            (m for m in self.history() if m["Reason"] == "scheduled"),
            key=lambda m: datetime.datetime.fromisoformat(m["Created"]),
            reverse=True,
        )
        if scheduled:
            self.stored(scheduled[0]["ID"])
        for index, meta in enumerate(scheduled):
            date = datetime.datetime.fromisoformat(meta["Created"])
            keep = index == 0
            for key, fmt in (("Daily", "%Y-%m-%d"), ("Weekly", "%G-%V"), ("Monthly", "%Y-%m")):
                token = date.strftime(fmt)
                if len(buckets[key]) < policy[key] and token not in buckets[key]:
                    buckets[key].add(token)
                    keep = True
            if not keep:
                shutil.rmtree(self.store / meta["ID"])

    def redis_import(self, path):
        def config(key):
            return run_db(self.shell(REDIS, "CONFIG", "GET", key)).splitlines()[-1]

        check(
            config("appendonly") == "no"
            and config("dir") == "/data"
            and config("dbfilename") == "dump.rdb",
            "Redis replacement requires snapshot-only /data/dump.rdb",
        )
        temp = "/tmp/glx-" + secrets.token_hex(8) + ".rdb"
        try:
            run_db(["docker", "cp", str(path), self.cid + ":" + temp])
            run_db(self.cmd("redis-check-rdb", temp))
        finally:
            run_db(self.cmd("rm", "-f", temp))
        docker("stop", self.cid)
        try:
            run_db(["docker", "cp", str(path), self.cid + ":/data/dump.rdb"])
        finally:
            docker("start", self.cid)
        for _ in range(30):
            if run_db(self.shell(REDIS, "PING")) == "PONG":
                return
            time.sleep(1)
        raise Failure("Redis did not become ready")

    def restore(self, path, target, replace):
        check(
            not replace
            or self.name.lower()
            not in (
                "master",
                "msdb",
                "model",
                "tempdb",
                "mysql",
                "admin",
                "config",
                "local",
                "template0",
                "template1",
                "postgres",
            ),
            "Refusing system database replacement",
        )
        if self.engine == "postgres":
            candidate = "glx_stage_" + secrets.token_hex(8) if replace else target
            self.pg_import(path, candidate)
            if replace:
                old = "glx_previous_" + secrets.token_hex(8)
                try:
                    self.sql(f'ALTER DATABASE "{target}" RENAME TO "{old}"', "postgres")
                except Exception:
                    self.sql(f'DROP DATABASE "{candidate}"', "postgres")
                    raise
                try:
                    self.sql(f'ALTER DATABASE "{candidate}" RENAME TO "{target}"', "postgres")
                except Exception:
                    self.sql(f'ALTER DATABASE "{old}" RENAME TO "{target}"', "postgres")
                    raise
                return old
        elif self.engine in ("mysql", "mariadb"):
            if replace:
                self.sql(f"DROP DATABASE `{target}`", "")
            self.sql(f"CREATE DATABASE `{target}`", "")
            with path.open("rb") as src:
                run_db(self.sql_cmd(target), source=src, dest=subprocess.DEVNULL)
            self.sql("SELECT 1", target)
        elif self.engine == "sqlite":
            with path.open("rb") as src:
                run_db(self.cmd("python3", "-c", SQLITE, self.spec["Path"], "restore"), source=src)
        elif self.engine == "redis":
            self.redis_import(path)
        elif self.engine == "mongodb":
            check(replace, "MongoDB replacement only")
            with path.open("rb") as probe:
                run_db(
                    self.mongo("mongorestore", "--archive", "--dryRun", "--nsInclude", target + ".*"),
                    source=probe,
                )
            self.mongo_query("db.dropDatabase()")
            with path.open("rb") as src:
                run_db(
                    self.mongo(
                        "mongorestore", "--archive", "--stopOnError", "--drop", "--nsInclude", target + ".*"
                    ),
                    source=src,
                )
            check(self.mongo_query("db.getCollectionNames().length") != "0", "Empty MongoDB restore")
        else:
            remote = "/var/opt/mssql/data/glx-" + secrets.token_hex(8) + ".bak"
            try:
                with path.open("rb") as src:
                    run_db(self.shell('cat > "$1"', remote), source=src)
                self.sql(f"RESTORE VERIFYONLY FROM DISK=N'{remote}'", "master")
                self.sql(
                    f"RESTORE DATABASE [{target}] FROM DISK=N'{remote}' WITH REPLACE,RECOVERY", "master"
                )
            finally:
                run_db(self.cmd("rm", "-f", remote))
        return None


def deployment_backups(root, req, previous):
    completed = False
    pending = req.get("MigrationID")
    changed = pending and pending != previous.get("MigrationID") and pending not in migration_ledger(root)
    for alias, spec in req["Databases"].items():
        settings = spec["Backup"]
        before = settings["Before"]
        migration = changed and before["Migration"]
        if not settings["Enabled"] or not (before["Deploy"] or migration):
            continue
        if not previous:
            check(not migration, "No running database for mandatory pre-migration backup")
            continue
        op = dict(DB=spec, Alias=alias, Project=req.get("ProjectName", root.name))
        rows = inventory_services(compose_args(root, op))
        check(spec["Service"] in rows, "Missing database for mandatory backup")
        db = Database(root, op, rows[spec["Service"]])
        db.backup("pre-migration" if migration else "pre-deploy", previous)
        completed = completed or migration
    return completed


def schedule(root, op, req, revision):
    spec = op["DB"]["Backup"]
    name = "glx-db-" + digest(str(root) + "/" + op["Alias"])[:20]
    folder = Path("/etc/systemd/system")
    script = root / (name + ".py")
    timer = folder / (name + ".timer")
    service = folder / (name + ".service")
    action = op["Action"]
    if action == "schedule-status":
        result = subprocess.run(
            [
                "systemctl",
                "show",
                timer.name,
                "-p",
                "ActiveState",
                "-p",
                "UnitFileState",
                "-p",
                "NextElapseUSecRealtime",
            ],
            capture_output=True,
            text=True,
        )
        return dict(Report=[timer.name, safe(result.stdout) or "Not installed"])
    check(action in ("schedule-enable", "schedule-disable"), "Unknown schedule action")
    if action == "schedule-enable":
        check(spec["Enabled"] and spec["Schedule"], "Enable backup and set a daily schedule first")
        minute, hour, _, _, _ = spec["Schedule"].split()
        ZoneInfo(spec["Timezone"])
        check(re.fullmatch("[a-zA-Z0-9_+/-]+", spec["Timezone"]), "Invalid timezone")
    if req["Dry"]:
        return dict(
            Revision=revision,
            Report=[
                action
                + " · "
                + timer.name
                + " · "
                + spec["Schedule"]
                + " "
                + spec["Timezone"]
                + " · retention "
                + json.dumps(spec["Retention"])
            ],
        )
    if action == "schedule-disable":
        run_db(["systemctl", "disable", "--now", timer.name])
        for file in (script, timer, service):
            file.unlink(missing_ok=True)
    else:
        task = dict(Action="operations", Root=str(root), Dry=False, Ops=dict(op, Action="scheduled"))
        source = globals()["helper"].decode().rsplit("\nserve()", 1)[0]
        write(script, source + "\nos.umask(0o077)\noperations(" + repr(task) + ",None)\n")
        write(
            service,
            f"""[Unit]
Description=GoLiveX database backup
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
Description=GoLiveX daily backup
[Timer]
OnCalendar=*-*-* {int(hour):02}:{int(minute):02}:00 {spec["Timezone"]}
Persistent=true
[Install]
WantedBy=timers.target
""",
            0o644,
        )
    run_db(["systemctl", "daemon-reload"])
    if action == "schedule-enable":
        run_db(["systemctl", "enable", timer.name])
        run_db(["systemctl", "restart", timer.name])
    return dict(Report=[action + " completed"])


def sql_plan(op):
    text = op["SQL"].strip()
    check(
        text and not re.search(r"(?im)^\s*(?:source\b|system\b|!|:|go\s*$)|\\", text),
        "Client commands and backslash escapes are not supported",
    )
    engine = op["DB"]["Engine"]
    check(engine not in ("redis", "mongodb"), "SQL requires a relational database")
    check(not op["Transaction"] or engine == "postgres", "Transaction mode requires PostgreSQL")
    if op["Transaction"]:
        check(
            not re.search(r"(?i)\b(begin|commit|rollback|end|abort|prepare|start)\b", text),
            "Remove transaction control from script",
        )
    keywords = re.findall(
        r"(?i)\b(SELECT|UPDATE|INSERT|DELETE|TRUNCATE|DROP|ALTER|CREATE|GRANT|REVOKE|COPY)\b", text
    )
    readonly = (
        engine == "postgres"
        and op["Action"] == "sql"
        and re.match("(?i)^select\\s", text)
        and ";" not in text.rstrip(";")
        and not re.search(r"(?i)\b(into|for update|set_config)\b", text)
    )
    summary = ", ".join(sorted(set(x.upper() for x in keywords))) or "unclassified"
    if re.search(r"(?i)\b(update|delete)\b", text) and not re.search(r"(?i)\bwhere\b", text):
        summary += " · WARNING no WHERE detected"
    return bool(readonly), summary


def write_ledger(path, data, local):
    if not local:
        write(path, json.dumps(data))
    else:
        with tempfile.NamedTemporaryFile(dir=path.parent, delete=False, mode="w") as f:
            json.dump(data, f)
        os.replace(f.name, path)


def apply_restore(db, root, active, op, services, args, source):
    replace = not op["New"]
    target = op["New"] or db.name
    if not replace:
        db.restore(source, target, False)
        return dict(Report=["Created " + target])
    writers = [n for n, row in services.items() if row["State"]["Running"] and n != db.service]
    check(
        not (
            db.engine == "sqlite"
            and db.service in services
            and not op.get("Local")
            and any(item["Service"] == db.service for item in active.get("Routes") or [])
        ),
        "Use a dedicated SQLite maintenance service to quiesce application writes",
    )
    emergency = None
    previous = None

    def resume():
        if writers:
            docker(*args, "start", *writers, timeout=180)
        if active and not op.get("Local"):
            expected = {k: v for k, v in active["Images"].items() if k in writers or k == db.service}
            deadline = time.monotonic() + 60
            while True:
                try:
                    verify(root, root / "docker-compose.yaml", expected, active.get("Checks"))
                    break
                except Failure:
                    if time.monotonic() >= deadline:
                        raise
                    time.sleep(2)

    try:
        if writers:
            progress("Stopping project writers · " + ", ".join(writers))
            docker(*args, "stop", *writers, timeout=180)
        emergency = db.backup("pre-restore", active)
        progress("Restoring database")
        previous = db.restore(source, target, True)
        db.probe()
        resume()
    except Exception as cause:
        if emergency and (previous or db.engine != "postgres"):
            try:
                if writers:
                    docker(*args, "stop", *writers, timeout=180)
                if previous:
                    failed = "glx_failed_" + secrets.token_hex(8)
                    db.sql(f'ALTER DATABASE "{target}" RENAME TO "{failed}"', "postgres")
                    db.sql(f'ALTER DATABASE "{previous}" RENAME TO "{target}"', "postgres")
                else:
                    file, meta = db.stored(emergency["ID"])
                    with tempfile.TemporaryDirectory(dir=root) as work:
                        db.restore(db.unpack(file, Path(work), meta["Filename"]), target, True)
                db.probe()
            except Exception:
                raise Failure(
                    "Recovery incomplete. Inspect database before restarting writers. Backup "
                    + emergency["ID"]
                )
        resume()
        raise Failure("Restore failed. Check original database and services before retrying") from cause
    return dict(
        Report=["Restored " + target + " · emergency backup " + emergency["ID"]]
        + (["Retained previous database " + previous] if previous else [])
    )


def maintenance_history(db):
    if db.engine != "postgres" or not db.sql("SELECT to_regclass('glx_maintenance.events')"):
        return []
    return json.loads(
        db.sql("""
        SELECT coalesce(json_agg(e ORDER BY id), '[]') FROM
        (SELECT id, action, dataset, fingerprint, backup, created
         FROM glx_maintenance.events) e
    """)
    )


def maintenance_block(text):
    # Execute through SPI inside an explicit transaction. Even nested procedures
    # cannot commit part of a refresh. Accept a single conventional wrapper.
    wrapped = re.fullmatch(r"(?is)(?:\s*--[^\n]*\n)*\s*BEGIN\s*;(.*)\bCOMMIT\s*;\s*", text)
    if wrapped:
        text = wrapped.group(1)
    check(text.strip(), "Empty maintenance SQL")
    token = secrets.token_hex(16)
    return f"DO $block{token}$ BEGIN EXECUTE $sql{token}${text}$sql{token}$; END $block{token}$;"


def maintenance_parameters(db, params):
    lines = []
    for key, name in (params or {}).items():
        value = db.env.get(name, "")
        check(
            re.fullmatch(r"[a-z][a-z0-9_]*\.[a-z][a-z0-9_]*", key)
            and re.fullmatch(r"[A-Za-z0-9_.@-]{1,128}", value),
            "Missing or invalid maintenance setting from " + name,
        )
        lines.append(f"SET LOCAL {key} = '{value}';")
    return lines


def maintenance_redis(row, flush, password_file):
    command = """file=$1
    shift
    if [ -n "$file" ]; then
        REDISCLI_AUTH=$(cat "$file")
        export REDISCLI_AUTH
    elif [ -n "${REDIS_PASSWORD_FILE:-}" ]; then
        REDISCLI_AUTH=$(cat "$REDIS_PASSWORD_FILE")
        export REDISCLI_AUTH
    elif [ -n "${REDIS_PASSWORD:-}" ]; then
        export REDISCLI_AUTH="$REDIS_PASSWORD"
    fi
    exec redis-cli -e -n 0 "$@"
    """
    args = ["FLUSHDB", "SYNC"] if flush else ["PING"]
    result = run_db(["docker", "exec", row["Id"], "sh", "-ec", command, "glx", password_file, *args])
    check(result == ("OK" if flush else "PONG"), "Redis maintenance failed")


def maintenance(db, op, services, args, active, dry, plan, label, events):
    action = op["Action"]
    name = op.get("Seed", "")
    spec = op["DB"]
    config = spec.get("Seeds") or {}
    datasets = config.get("Datasets") or {}
    current = {}
    for event in events:
        if event["action"] in ("reset", "factory"):
            current.clear()
        if event["action"] == "seed-clear":
            current.pop(event["dataset"], None)
        elif event["dataset"]:
            current[event["dataset"]] = event["fingerprint"]
    ledger = db.store / "seeds.json"
    legacy = json.loads(ledger.read_text()) if ledger.exists() else {}
    if action == "seed-status":
        report = [label + " · " + spec["Environment"]]
        for key in sorted(set(datasets) | set(current)):
            report.append(key + (" · applied · " + current[key] if key in current else " · inactive"))
        for e in events[-20:]:
            report.append(f"{e['created']} · {e['action']} {e['dataset']} · backup {e['backup']}")
        for key, entry in legacy.items():
            report.append(f"Legacy file record · {entry['Name']} · {key}")
        return dict(Report=report if len(report) > 1 else report + ["No recorded seeds"])
    check(db.engine == "postgres", "Managed SQL requires PostgreSQL")
    reset = action == "reset"
    factory = op.get("Factory", False)
    settings = (spec.get("Reset") or {}) if reset else {}
    check(not factory or (reset and not name and settings.get("Factory")), "Invalid factory reset")
    check(reset or name, "Missing dataset")
    check(
        not name or spec["Environment"] != "production" or config["Allow"], "Production seeds disabled"
    )
    statements = []
    details = []
    fingerprint = ""

    def script(title, path, sql):
        _, summary = sql_plan(dict(op, SQL=sql))
        details.append(f"{title} {path} · {summary} · SHA256 {digest(sql)}")
        statements.append(maintenance_block(sql))

    if reset:
        check(settings.get("Script"), "Missing reset script")
        if not factory:
            statements.extend(maintenance_parameters(db, settings.get("Parameters")))
        script(
            "FACTORY" if factory else "RESET",
            settings["Factory" if factory else "Script"],
            op["ResetSQL"],
        )
    if name:
        check(
            name in datasets and re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,99}", name),
            "Invalid dataset",
        )
        dataset = datasets[name]
        statements.extend(maintenance_parameters(db, dataset.get("Parameters")))
        fingerprint = digest(op["SQL"] + "\0" + op["ClearSQL"])
        if action == "seed":
            check(name not in current, "Seed already applied")
            check(
                any(e["action"] in ("reset", "factory") or e["dataset"] == name for e in events)
                or digest(db.name + "\0" + op["SQL"]) not in legacy,
                "Legacy seed already applied. Review existing data",
            )
        if action in ("seed-clear", "seed-refresh"):
            check(name in current, "No managed application recorded for this dataset")
            check(
                current[name] == fingerprint,
                "Dataset SQL changed. Restore the recorded scripts before cleanup",
            )
            script("CLEAR", dataset["Clear"], op["ClearSQL"])
        if action != "seed-clear":
            script("APPLY", dataset["Apply"], op["SQL"])
    writers = []
    redis = settings.get("Redis") or []
    password_file = settings.get("RedisPasswordFile", "")
    for service in settings.get("Stop") or []:
        check(service in services and service != db.service, "Missing or invalid writer " + service)
        if services[service]["State"]["Running"]:
            writers.append(service)
    for service in redis:
        check(
            service in services and services[service]["State"]["Running"] and service != db.service,
            "Missing or stopped Redis service " + service,
        )
        maintenance_redis(services[service], False, password_file)
    verb = "factory" if factory else action
    if dry:
        if reset:
            details.append("DATA LOSS · review project reset SQL and retained accounts")
        details.append("Verified PostgreSQL backup required · stop external writers separately")
        if writers:
            details.append("Stop and resume: " + ", ".join(writers))
        if redis:
            details.append(
                "Irreversible FLUSHDB 0 after commit (excluded from backup): " + ", ".join(redis)
            )
        return plan("\n".join(details), (verb.upper() + " " + label + " " + name).strip())

    backup = None
    resume = True
    try:
        if writers:
            progress("Stopping writers · " + ", ".join(writers))
            docker(*args, "stop", *writers, timeout=180)
        backup = db.backup("pre-" + verb, active)["ID"]
        sql = [
            "BEGIN;",
            "SELECT pg_advisory_xact_lock(1876338081);",
            "CREATE SCHEMA IF NOT EXISTS glx_maintenance;",
            """CREATE TABLE IF NOT EXISTS glx_maintenance.events (
               id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
               action text NOT NULL, dataset text NOT NULL, fingerprint text NOT NULL,
               backup text NOT NULL, created timestamptz NOT NULL DEFAULT now());""",
            f"""DO $$ BEGIN IF (SELECT count(*) FROM glx_maintenance.events) <> {len(events)}
               THEN RAISE EXCEPTION 'Maintenance state changed'; END IF; END $$;""",
            *statements,
            f"""INSERT INTO glx_maintenance.events(action,dataset,fingerprint,backup)
               VALUES ('{verb}','{name}','{fingerprint}','{backup}');""",
            "COMMIT;",
        ]
        progress("Applying trusted maintenance SQL")
        resume = not redis
        db.sql("\n".join(sql))
        for service in redis:
            progress("Clearing Redis database 0 · " + service)
            maintenance_redis(services[service], True, password_file)
        resume = True
        db.probe()
    except Exception as exc:
        if backup:
            hint = (
                " Check transaction and Redis before manually resuming writers."
                if not resume
                else " Inspect database state."
            )
            raise Failure("Maintenance failed. Verified backup " + backup + "." + hint) from exc
        raise
    finally:
        if resume and writers:
            try:
                docker(*args, "start", *writers, timeout=180)
                deadline = time.monotonic() + 90
                while True:
                    try:
                        expected = {k: v for k, v in active.get("Images", {}).items() if k in writers}
                        verify(db.root, db.root / "docker-compose.yaml", expected, active.get("Checks"))
                        rows = inventory_services(args)
                        check(
                            all(
                                rows[n]["State"]["Running"]
                                and rows[n]["State"].get("Health", {}).get("Status", "healthy")
                                == "healthy"
                                for n in writers
                            ),
                            "Writers unhealthy",
                        )
                        break
                    except Failure:
                        if time.monotonic() >= deadline:
                            raise
                        time.sleep(2)
            except Exception as exc:
                raise Failure(
                    "Check writer recovery manually. Backup " + (backup or "unavailable")
                ) from exc
    return dict(Report=[verb + " completed · emergency backup " + backup], BackupID=backup)


def operations(req, stream):
    op = req["Ops"]
    action = op["Action"]
    local = op.get("Local", False)
    check(local == bool(globals().get("local_mode")), "Invalid target")
    root = Path(op["LocalCompose"]).parent if local else Path(req["Root"])
    if not local:
        trusted(root.parent, True)
        trusted(root, True)
        trusted(root / "images", True)
        trusted(root / ".env")
    check(root.is_dir(), "Missing project directory")
    # Long-lived read streams must not block deploy or recovery.
    with contextlib.nullcontext() if action in ("logs", "monitor") else lock(root):
        active = {} if local else json.loads(read(root / "images" / "active.json") or "{}")
        pending = not local and bool(read(root / "images" / "pending.json"))
        archive = action in ("backups", "info", "delete", "download") or action.startswith("schedule-")
        args = [] if archive else compose_args(root, op)
        services = {} if archive else inventory_services(args)
        version = {
            name: [row["Id"], row["State"]["Status"], row["State"]["StartedAt"]]
            for name, row in services.items()
        }
        env = root / ".env"
        revision = digest(
            json.dumps([active, version, env.stat().st_ctime_ns if env.exists() else 0], sort_keys=True)
        )
        managed = action in ("seed-status", "seed-clear", "seed-refresh", "reset") or (
            action == "seed" and op["DB"]["Seeds"].get("Datasets")
        )
        if not managed and not req["Dry"] and action not in ("scheduled", "download"):
            check(req.get("Expected") == revision, "Deployment or container changed. Review again")
        if action in ("start", "stop", "restart", "status", "logs", "monitor"):
            check(
                not pending or action in ("status", "logs", "monitor"), "Resolve pending release first"
            )
            return service_operation(root, op, args, services, revision, req)
        check(re.fullmatch("[a-zA-Z0-9][a-zA-Z0-9-]*", op["Alias"]), "Invalid database alias")
        if action.startswith("schedule-"):
            return schedule(root, op, req, revision)
        spec = op["DB"]
        row = services.get(spec["Service"])
        try:
            check(archive or row and row["State"]["Running"], "Database service is not running")
            db = Database(root, op, row)
            if action == "list":
                return db_list(op, db, db.size())
        except Exception:
            if action == "list":
                return db_list(op, None, None)
            raise

        def plan(text, confirm=""):
            return dict(
                Revision=revision,
                Active=confirm,
                Report=[
                    f"{op['Project']}/{op['Alias']} · {db.engine} {db.version} · {db.name} · {spec['Environment']}",
                    text,
                ],
            )

        label = op["Project"] + "/" + db.name
        if action == "backups":
            return dict(
                Report=[
                    json.dumps(m)
                    if op["AsJSON"]
                    else f"{m['ID']} · {m['Created']} · {m['Bytes']} bytes · {m['Reason']}"
                    for m in db.history()
                ]
            )
        if action in ("info", "verify", "delete", "download"):
            file, meta = db.stored(op["ID"], action != "info")
            if action == "info":
                return dict(Report=[json.dumps(meta, indent=2)])
            if action == "verify":
                with tempfile.TemporaryDirectory(dir=root) as tmp:
                    db.unpack(file, Path(tmp), file.name)
                return dict(Report=["Verified checksum and format · " + op["ID"]])
            if action == "delete":
                if req["Dry"]:
                    return plan("Permanently remove " + op["ID"], "DELETE " + op["ID"])
                shutil.rmtree(file.parent)
                return dict(Report=["Deleted " + op["ID"]])
            if req["Dry"]:
                return plan("Download " + op["ID"])
            with file.open("rb") as f:
                backup_stream(f, None, meta["Bytes"])
            return dict(Checksum=meta["Checksum"], Metadata=meta, Filename=file.name)
        if action in ("backup", "scheduled"):
            if req["Dry"]:
                return plan(
                    f"Create backup · database size {db.size()} bytes · free {shutil.disk_usage(root).free} bytes"
                )
            meta = db.backup("scheduled" if action == "scheduled" else "manual", active)
            if action == "scheduled":
                db.prune()
            return dict(Report=[meta["ID"] + " · " + meta["Checksum"]], BackupID=meta["ID"])
        check(not pending, "Resolve pending release before database changes")
        if managed:
            events = maintenance_history(db)
            revision = digest(revision + json.dumps(events, sort_keys=True))
            if not req["Dry"]:
                check(
                    req.get("Expected") == revision, "Deployment or seed history changed. Review again"
                )
            return maintenance(db, op, services, args, active, req["Dry"], plan, label, events)
        if action in ("sql", "seed"):
            readonly, summary = sql_plan(op)
            ledger = db.store / "seeds.json"
            seeds = json.loads(ledger.read_text()) if ledger.exists() else {}
            key = digest(db.name + "\0" + op["SQL"])
            if action == "seed":
                check(
                    spec["Environment"] != "production" or spec["Seeds"]["Allow"],
                    "Production seeds disabled",
                )
                check(key not in seeds, "Seed already applied")
            if req["Dry"]:
                return plan(
                    summary
                    + " · "
                    + (
                        "read-only transaction"
                        if readonly
                        else "trusted SQL · emergency backup before writes"
                    )
                    + " · SHA256 "
                    + digest(op["SQL"]),
                    "" if readonly else action.upper() + " " + label,
                )
            sql = op["SQL"]
            if readonly:
                sql = "BEGIN READ ONLY; SET LOCAL statement_timeout='30s';\n" + sql + "\n;ROLLBACK;"
            else:
                db.backup("pre-" + action, active)
                if op["Transaction"]:
                    sql = "BEGIN;\n" + sql + "\n;COMMIT;"
            with tempfile.TemporaryFile() as output:
                run_db(db.sql_cmd(db.name), data=sql.encode() + b"\n", dest=output)
                output.seek(0)
                result = output.read(65537).decode(errors="replace")
            if action == "seed":
                seeds[key] = dict(Name=op["Seed"], Timestamp=int(time.time()))
                write_ledger(ledger, seeds, local)
            return dict(
                Report=[safe(result)[:65536] or "Completed"]
                + (["Output truncated at 64 KiB"] if len(result) > 65536 else [])
            )
        check(action == "restore", "Unknown database operation")
        if op["New"]:
            check(
                db.engine in ("postgres", "mysql", "mariadb")
                and op["New"] != db.name
                and re.fullmatch(r"[A-Za-z_][A-Za-z_0-9]{0,62}", op["New"]),
                "New database unsupported or invalid",
            )
        check(op["New"] or op["Replace"], "Select --new-db or --replace")
        check(not op["Schema"] or op["New"], "Schema-only transfer requires a new database")
        if op["ID"]:
            file, meta = db.stored(op["ID"])
            check(
                meta["Engine"] == db.engine and (op["New"] or not meta.get("SchemaOnly")),
                "Incompatible backup",
            )
            version = meta["Version"]
            filename = file.name
            detail = meta["Created"] + " · " + meta["Checksum"]
        else:
            version = op["Version"]
            filename = op["Format"]
            detail = filename + " · " + op["SHA"]
        check(
            db.engine not in ("mongodb", "redis", "sqlite", "sqlserver") or not op["New"],
            "Engine requires replacement",
        )
        if op["Replace"]:
            check(
                db.name.lower()
                not in (
                    "master",
                    "msdb",
                    "model",
                    "tempdb",
                    "mysql",
                    "admin",
                    "config",
                    "local",
                    "template0",
                    "template1",
                    "postgres",
                ),
                "Refusing system database replacement",
            )
        if not version:
            detail += " · external file, version unknown"
        check(
            not version or version.split(".")[0] == db.version.split(".")[0],
            "Database major versions differ",
        )
        check(
            shutil.disk_usage(root).free > db.size() * 3 + op["Size"] + (32 << 20),
            "Insufficient restore space",
        )
        if req["Dry"]:
            if op["New"]:
                return plan(
                    "Restore trusted backup into new database " + op["New"] + " · " + detail,
                    "CREATE " + op["Project"] + "/" + op["New"],
                )
            writers = ", ".join(n for n, v in services.items() if n != db.service and v["State"]["Running"])
            return plan(
                "DATA LOSS · replace existing database · "
                + detail
                + " · emergency backup first · stop project services: "
                + (writers or "none")
                + " · stop external writers separately",
                "RESTORE " + label,
            )
        with tempfile.TemporaryDirectory(dir=root) as tmp:
            directory = Path(tmp)
            if not op["ID"]:
                file = directory / "upload"
                with file.open("wb") as target:
                    backup_stream(stream, target, op["Size"])
                check(checksum(file) == op["SHA"], "Uploaded backup checksum mismatch")
            source = db.unpack(file, directory, filename)
            return apply_restore(db, root, active, op, services, args, source)


def db_list(op, db, size):
    data = dict(
        project=op["Project"],
        alias=op["Alias"],
        engine=op["DB"]["Engine"],
        service=op["DB"]["Service"],
        version=db.version if db else "-",
        bytes=size,
        status="connected" if db else "unavailable",
    )
    return dict(Report=[json.dumps(data) if op["AsJSON"] else " · ".join(map(str, data.values()))])
