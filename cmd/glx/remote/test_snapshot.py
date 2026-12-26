import operations
import sqlite3
import json
import os
import shutil
import tarfile
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import host
import deploy
import snapshot as snap


class SnapshotTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name) / "fixture"
        self.root.mkdir()
        (self.root / "data").mkdir()
        (self.root / "images").mkdir()
        self.opts = dict(
            Action="create",
            Password="not-a-production-password",
            Incremental=False,
            Replace=False,
            ID="",
            Only="full",
        )
        self.req = dict(Snapshot=self.opts, Dry=True, ProjectName="fixture", Root=str(self.root), Domain="")
        for mod in (host, deploy, snap, operations):
            trust = patch.object(mod, "trusted")
            trust.start()
            self.addCleanup(trust.stop)

    def test_refuse_archive_paths(self):
        for i, name in enumerate(["../outside", "/tmp/bad", "keys/../file", "config", "data/ab/deadbeef"]):
            file = self.root / "file"
            with tarfile.open(file, "w") as archive:
                item = tarfile.TarInfo(name)
                if name == "config":
                    item.type = tarfile.SYMTYPE
                    item.linkname = "/etc/passwd"
                archive.addfile(item)
            with self.assertRaises(deploy.Failure):
                snap.unpack_snapshot(file, self.root / str(i))

    def test_unmanaged_destination(self):
        (self.root / ".env").write_text("EXISTING=v")
        self.opts["Action"] = "destination"
        with (
            patch.object(snap.shutil, "which", return_value="/bin/restic"),
            patch.object(
                snap.subprocess, "run", return_value=type("result", (), {"stdout": "restic 0.18.1"})()
            ),
        ):
            with self.assertRaisesRegex(deploy.Failure, "unmanaged files"):
                snap.project_snapshot(self.req, None)
            (self.root / ".env").write_text("")
            self.assertIn("new project", snap.project_snapshot(self.req, None)["Report"][0])

    def test_private_timer(self):
        self.opts.update(Action="enable", Schedule="03:10", Timezone="Asia/Tehran", Keep=7)
        units = {}

        def store(path, text, mode=0o600):
            if path.parent == self.root:
                host.write(path, text, mode)
            else:
                units[path.suffix] = text

        with (
            patch.object(snap, "helper", b"pass\nserve()\n", create=True),
            patch.object(snap, "write", side_effect=store),
            patch.object(snap, "run_db") as run,
        ):
            snap.snapshot_timer(self.root, self.req, "rev")
            self.assertFalse(units)
            run.assert_not_called()
            snap.snapshot_timer(self.root, dict(self.req, Dry=False), "rev")
            script = next(self.root.glob("glx-project-*.py"))
            protected = script.with_suffix(".json")
            self.assertEqual(protected.stat().st_mode & 0o777, 0o600)
            self.assertEqual(json.loads(protected.read_text())["Snapshot"]["Action"], "scheduled")
            self.assertNotIn(self.opts["Password"], script.read_text() + str(units))
            compile(script.read_text(), "timer", "exec")
            self.assertIn("03:10:00 Asia/Tehran", units[".timer"])

    def test_exclusive_volume_recovery(self):
        old = self.root / "_data"
        old.mkdir()
        (old / "stale").write_text("stale")
        folder = self.root / "archived"
        (folder / "key").mkdir(parents=True)
        (folder / "key" / "new").write_text("payload")
        rows = dict(app=dict(State=dict(Running=True)))
        with (
            patch.object(snap, "inventory_services", return_value=rows),
            patch.object(snap, "compose_args"),
            patch.object(snap, "volume_paths", return_value=dict(key=old)),
        ):
            with self.assertRaisesRegex(deploy.Failure, "in use"):
                snap.snapshot_switch_volumes(self.root, folder)
            self.assertTrue((old / "stale").exists())
            rows["app"]["State"]["Running"] = False
            snap.snapshot_switch_volumes(self.root, folder)
            self.assertFalse((old / "stale").exists())
            self.assertEqual((old / "new").read_text(), "payload")

    def test_bad_checkpoint(self):
        (self.root / ".glx-restore.json").write_text('{"Folder":".."}')
        with self.assertRaisesRegex(deploy.Failure, "Invalid recovery"):
            snap.snapshot_rollback(self.root, "")
        with self.assertRaisesRegex(deploy.Failure, "Interrupted"):
            snap.project_snapshot(self.req, None)

    def test_volume_isolation(self):
        rows = dict(db=dict(Mounts=[dict(Type="bind", Source="/etc")]))
        with self.assertRaisesRegex(deploy.Failure, "outside"):
            snap.volume_paths(self.root, rows)
        with (
            patch.object(snap, "docker", side_effect=['[{"Options":{}}]', "one two"]),
            self.assertRaisesRegex(deploy.Failure, "shared"),
        ):
            snap.volume_paths(
                self.root, dict(app=dict(Id="one", Mounts=[dict(Type="volume", Driver="local", Name="v")]))
            )

    @unittest.skipUnless(
        os.getenv("GLX_TEST_DOCKER") == "1" and shutil.which("restic"), "needs Docker and Restic"
    )
    def test_full_recovery(self):
        root = self.root
        image = "python:3.12-slim-bookworm"
        identity = deploy.docker("image", "inspect", "--format", "{{.Id}}", image)
        compose = json.dumps(
            dict(
                services=dict(
                    app=dict(
                        image=image,
                        command=[
                            "python",
                            "-c",
                            "import signal,time; signal.signal(signal.SIGTERM,lambda *_:exit()); time.sleep(600)",
                        ],
                        volumes=["./data:/data"],
                        env_file=[".env"],
                    )
                )
            )
        )
        file = root / "docker-compose.yaml"
        file.write_text(compose)
        (root / ".env").write_text("API_TOKEN=private-canary")
        (root / "data" / "keep").write_text("before")
        with sqlite3.connect(root / "data" / "store.db") as db:
            db.execute("CREATE TABLE sample AS SELECT 42 AS n")
        db.close()
        self.req["Databases"] = {
            "main": dict(Service="app", Engine="sqlite", Backup={}, Path="/data/store.db")
        }
        release = root / "images" / "one"
        release.mkdir()
        (release / "compose.yaml").write_text(compose)
        record = dict(
            Release="one",
            Health="passed",
            Compose=deploy.digest(compose),
            Images={"app": identity},
            Routes=[],
            Checks=[],
            Env=deploy.stamp(root / ".env"),
        )
        (root / "images" / "active.json").write_text(json.dumps(record))

        def execute(action, stream=None, **args):
            self.opts.update(Action=action, **args)
            preview = snap.project_snapshot(self.req, None)
            return snap.project_snapshot(dict(self.req, Dry=False, Expected=preview["Revision"]), stream)

        original = deploy.docker

        def docker(*args, **kwargs):
            if args[:2] == ("image", "tag"):
                return ""
            return original(*args, **kwargs)

        with (
            patch.object(snap, "docker", side_effect=docker),
            patch.object(deploy, "docker", side_effect=docker),
        ):
            try:
                deploy.compose(root, file, *deploy.UP)
                preview = snap.project_snapshot(self.req, None)
                self.assertIn("downtime", preview["Report"][0])
                self.assertFalse((root / ".glx-snapshots").exists())
                key = execute("create")["BackupID"]
                (root / "data" / "keep").write_text("after")
                with sqlite3.connect(root / "data" / "store.db") as db:
                    db.execute("DELETE FROM sample")
                db.close()
                key2 = execute("create", Incremental=True)["BackupID"]
                self.assertNotEqual(key, key2)
                execute("verify", ID=key)
                repo = root / ".glx-snapshots" / "repo"
                encrypted = snap.snapshot_export(root, self.opts, repo, "fixture", key)
                self.assertNotIn(b"private-canary", encrypted.read_bytes())
                with encrypted.open("rb") as stream:
                    execute(
                        "restore",
                        stream,
                        ID="",
                        Size=encrypted.stat().st_size,
                        Sum=snap.checksum(encrypted),
                        Replace=True,
                    )
                self.assertEqual((root / "data" / "keep").read_text(), "before")
                with sqlite3.connect(root / "data" / "store.db") as db:
                    self.assertEqual(db.execute("SELECT n FROM sample").fetchone(), (42,))
                db.close()
                self.assertFalse((root / ".glx-restore.json").exists())
                execute("restore", ID=key, Only="databases")
                self.assertEqual(len(list((root / "backups" / "main").glob("*/database.dump"))), 1)
                (root / "data" / "keep").write_text("persistent")
                with (
                    patch.object(snap, "restore", side_effect=[deploy.Failure("health failed"), None]),
                    self.assertRaisesRegex(deploy.Failure, "recovered"),
                ):
                    execute("restore", ID=key2, Only="data")
                self.assertEqual((root / "data" / "keep").read_text(), "persistent")
                # Simulate the layout left by setup on a new host.
                deploy.compose(root, file, "down", "-t", "1", "-v")
                previous = root.parent / "previous"
                root.rename(previous)
                root.mkdir()
                (root / "images").mkdir()
                (root / "data").mkdir()
                (root / ".env").touch(mode=0o600)
                encrypted = previous / ".glx-snapshots" / encrypted.name
                with encrypted.open("rb") as stream:
                    execute(
                        "restore",
                        stream,
                        ID="",
                        Only="full",
                        Replace=False,
                        Size=encrypted.stat().st_size,
                        Sum=snap.checksum(encrypted),
                    )
                self.assertEqual((root / ".env").read_text(), "API_TOKEN=private-canary")
                self.assertEqual((root / "data" / "keep").read_text(), "before")
            finally:
                deploy.compose(root, file, "down", "-t", "1", "-v")
