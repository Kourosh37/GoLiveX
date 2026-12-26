import os
import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import adopt
import deploy
import host


class AdoptionTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        base = Path(tmp.name)
        self.old = base / "old"
        self.src = self.old / "data" / "files"
        self.src.mkdir(parents=True)
        (self.src / "file").write_text("bytes")
        (self.old / ".env").write_text("KEY=sentinel-adoption-secret\n")
        self.roots = [base / "api", base / "web"]
        self.targets = []
        for i, root in enumerate(self.roots):
            (root / "images").mkdir(parents=True)
            (root / "data").mkdir()
            (root / ".env").touch(mode=0o600)
            legacy = dict(
                Root=str(self.old),
                Manual=True,
                Containers=[],
                Env=True,
                Data={} if i else {"uploads": "files"},
                Exclude=["files"] if i else [],
            )
            self.targets.append(
                dict(
                    Name=root.name,
                    Root=str(root),
                    Legacy=legacy,
                    Required=["KEY"],
                    Generate=[],
                )
            )
        for module in (adopt, deploy, host):
            p = patch.object(module, "trusted")
            p.start()
            self.addCleanup(p.stop)
        self.expected = ""
        self.inv = patch.object(adopt, "legacy_inventory", return_value={})
        self.inventory = self.inv.start()
        self.addCleanup(self.inv.stop)

    def call(self, mode):
        result = adopt.adoption_locked(
            dict(Mode=mode, Targets=self.targets, Expected=self.expected), self.roots
        )
        self.assertNotIn("sentinel-adoption-secret", json.dumps(result))
        if mode == "plan":
            self.expected = result["Revision"]
        return result

    def test_group(self):
        self.call("plan")
        self.assertFalse((self.roots[0] / ".env").read_text())
        self.call("stage")
        self.call("copy")
        self.call("retry")
        self.assertEqual((self.roots[0] / "data/uploads/file").read_text(), "bytes")
        self.assertEqual(
            (self.roots[1] / ".env").read_text(), "KEY=sentinel-adoption-secret\n"
        )
        self.assertEqual((self.roots[1] / ".env").stat().st_mode & 0o777, 0o600)
        with patch.object(adopt, "dependency") as health:
            self.call("finish")
            self.assertEqual(health.call_count, 2)
        self.assertIn("complete", str(self.call("status")))
        with self.assertRaises(adopt.Failure):
            self.call("abort")

    def test_rollback_after_partial_activation(self):
        self.call("plan")
        self.call("stage")
        self.call("copy")
        root = self.roots[0]
        (root / "images/active.json").write_text(
            json.dumps({"Images": {"api": "sha256:1"}})
        )
        row = dict(
            project=deploy.compose_name(root, root / "docker-compose.yaml"),
            directory=str(root),
            service="api",
            id="sha256:2",
            status="running",
            cid="new",
        )
        self.inventory.return_value = {"new": row}
        with self.assertRaisesRegex(adopt.Failure, "Unexpected GLX"):
            self.call("rollback")
        row["id"] = "sha256:1"

        def stop(*args, **kwargs):
            if args[0] == "stop":
                row["status"] = "exited"

        with patch.object(adopt, "docker", side_effect=stop):
            self.call("rollback")
        self.assertIn("restored", str(self.call("status")))
        self.assertEqual(row["status"], "exited")
        vault = root / ".glx-adoption-backup"
        self.assertTrue((vault / "active.json").exists())
        self.assertEqual((vault / "data/uploads/file").read_text(), "bytes")
        self.assertEqual((vault / ".env").read_text(), (self.old / ".env").read_text())
        self.assertEqual(vault.stat().st_mode & 0o777, 0o700)

    def test_network_and_pin_drift(self):
        self.targets[0]["External"] = ["missing"]
        with self.assertRaisesRegex(adopt.Failure, "Missing legacy network"):
            self.call("plan")
        self.targets[0]["External"] = []
        self.targets[0]["Pinned"] = {"database": "sha256:abc"}
        with self.assertRaisesRegex(adopt.Failure, "Pinned legacy"):
            self.call("plan")

    def test_mount_order_is_stable_but_changed_bindings_block_staging(self):
        self.inv.stop()
        mounts = [
            dict(
                Type="volume",
                Name="db",
                Source=str(self.src),
                Destination="/db",
                RW=True,
            ),
            dict(
                Type="volume",
                Name="state",
                Source="/srv/state",
                Destination="/state",
                RW=False,
            ),
        ]
        row = dict(
            Id="cid",
            Name="/legacy",
            Image="image",
            Mounts=mounts,
            Config=dict(Labels={}, Image="example"),
            HostConfig=dict(RestartPolicy=dict(Name="no")),
            NetworkSettings={},
            State=dict(Status="running", ExitCode=0),
        )
        self.targets[0]["Legacy"].update(
            Manual=False, Containers=["legacy"], Exclude=["volume:db", "volume:state"]
        )

        def inspect(*args):
            return "cid" if args[0] == "ps" else json.dumps([row])

        with (
            patch.object(adopt.shutil, "which", return_value="docker"),
            patch.object(adopt, "docker", side_effect=inspect),
        ):
            self.call("plan")
            mounts.reverse()
            self.call("stage")
            mounts[0]["Destination"], mounts[1]["Destination"] = (
                mounts[1]["Destination"],
                mounts[0]["Destination"],
            )
            with self.assertRaisesRegex(adopt.Failure, "Legacy state changed"):
                self.call("copy")
            self.assertIn("no journal", str(self.call("status")))

    def test_changed_env(self):
        self.call("plan")
        (self.old / ".env").write_text("KEY=changed\n")
        with self.assertRaises(adopt.Failure):
            self.call("stage")

    def test_shared_or_unmapped(self):
        self.inventory.return_value = {
            "other": dict(project="", mounts=[str(self.src)])
        }
        with self.assertRaisesRegex(adopt.Failure, "Shared source"):
            self.call("plan")
        self.inventory.return_value = {}
        (self.old / "data/db").mkdir()
        with self.assertRaisesRegex(adopt.Failure, "explicitly exclude"):
            self.call("plan")

    def test_link_fails_closed(self):
        (self.src / "link").symlink_to(self.old / ".env")
        self.call("plan")
        self.call("stage")
        with self.assertRaisesRegex(adopt.Failure, "restored"):
            self.call("copy")
        self.assertIn("restored", str(self.call("status")))

    def test_pending_blocks_abort(self):
        self.call("plan")
        self.call("stage")
        self.call("copy")
        (self.roots[1] / "images/pending.json").write_text("{}")
        with (
            patch.object(adopt, "docker", return_value=""),
            self.assertRaisesRegex(adopt.Failure, "activation"),
        ):
            self.call("abort")

    @unittest.skipUnless(os.getenv("GLX_TEST_DOCKER") == "1", "needs Docker")
    def test_live_container(self):
        self.inv.stop()
        cid = deploy.docker(
            "run",
            "-d",
            "--pull=never",
            "--init",
            "--network=none",
            "--restart=unless-stopped",
            "-v",
            str(self.src) + ":/files",
            "debian:bookworm-slim",
            "sleep",
            "300",
        )
        self.addCleanup(deploy.docker, "rm", "-f", cid)
        name = deploy.docker("inspect", "-f", "{{.Name}}", cid).lstrip("/")
        self.targets[0]["Legacy"].update(Containers=[name], Manual=False)
        self.call("plan")
        self.call("stage")
        self.call("copy")
        self.assertEqual(adopt.legacy_inventory()[name]["status"], "exited")
        self.call("abort")
        row = adopt.legacy_inventory()[name]
        self.assertEqual(row["status"], "running")
        self.assertEqual(row["restart"], "unless-stopped")
