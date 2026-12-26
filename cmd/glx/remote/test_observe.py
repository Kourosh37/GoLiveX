import json
import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import observe as obs


class ObservationTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        for key in (
            "observe.trusted",
            "deploy.trusted",
            "host.trusted",
            "observe.observe_system",
        ):
            obj = patch(key)
            obj.start()
            self.addCleanup(obj.stop)
        self.policy = dict(
            CPU=90,
            RAM=90,
            Disk=85,
            Failures=2,
            Retain=1,
            Certificate=14,
            Interval=60,
            Backups={"api/db": 30},
        )
        self.opts = dict(
            Policy=self.policy,
            Projects={"api": "/opt/api"},
            Name="shop",
            ID="a" * 20,
            Notify=False,
            Action="collect",
            Since=86400,
            Limit=10,
        )
        self.db = obs.observe_db(self.root / "sample.db")
        self.addCleanup(self.db.close)
        self.row = dict(
            at=100,
            cpu=12,
            ram=20,
            disk=56,
            rx_bytes=1,
            tx_bytes=2,
            checks={"api/service/app": True},
            cert_days={},
            backup_seconds={},
        )

    def test_incidents_and_retention(self):
        def record(at, healthy):
            obs.observe_record(
                self.db,
                dict(self.row, at=at, checks={"api/service/app": healthy}),
                self.policy,
                True,
            )

        record(1, False)
        record(2, True)
        record(3, False)
        record(4, False)
        record(5, False)
        record(6, True)

        def query(action, now=6):
            return obs.observe_query(self.db, dict(self.opts, Action=action), now)[
                "Observations"
            ]

        self.assertEqual([x["state"] for x in query("alerts")], ["resolved", "firing"])
        self.assertEqual(query("uptime")[0]["percent"], 33.333)
        self.assertEqual(len(query("history")), 6)
        hook = dict(self.opts, Webhook="https://example.org/private")
        with patch.object(obs, "observe_send", side_effect=OSError):
            with self.assertRaises(OSError):
                obs.observe_deliver(self.db, hook)
        self.assertTrue(all(x["queued"] for x in query("alerts")))
        with patch.object(obs, "observe_send") as send:
            obs.observe_deliver(self.db, hook)
            obs.observe_deliver(self.db, hook)
            send.assert_called_once()
            self.assertNotIn("private", str(send.call_args.args[1]))
        record(90000, True)
        self.assertEqual(
            self.db.execute("SELECT COUNT(*) FROM samples").fetchone()[0], 1
        )
        self.assertEqual(
            self.db.execute("SELECT COUNT(*) FROM events").fetchone()[0], 0
        )

    def test_alert_rules_and_backup_evidence(self):
        row = dict(
            self.row,
            ram=91,
            disk=85,
            cert_days={"api/app.example.org": 10},
            backup_seconds={"api/db": None},
        )
        self.assertEqual(
            set(obs.observed_issues(row, self.policy)),
            {"ram", "disk", "tls/api/app.example.org", "backup/api/db"},
        )
        folder = self.root / "backups/db/2026-01-01_00-00-00_000000+0000-12345678"
        folder.mkdir(parents=True)
        meta = folder / "metadata.json"
        data = dict(Bytes=4, Filename="test.dump", Created="2026-01-01T00:00:00+00:00")
        meta.write_text(json.dumps(data))
        now = 1767225610
        self.assertIsNone(obs.observed_backup(self.root, "db", now))
        (folder / "test.dump").write_bytes(b"test")
        self.assertEqual(obs.observed_backup(self.root, "db", now), 10)
        meta.write_text(json.dumps(dict(data, Masked=True)))
        self.assertIsNone(obs.observed_backup(self.root, "db", now))
        store = self.root / ".glx-snapshots/repo/snapshots"
        store.mkdir(parents=True)
        file = store / ("b" * 64)
        file.write_bytes(b"test")
        os.utime(file, (now - 120, now - 120))
        self.assertEqual(obs.observed_backup(self.root, "", now), 120)

    def test_timer_and_preview(self):
        folder = self.root / "observe"
        req = dict(Observation=dict(self.opts, Action="enable", Notify=True), Dry=True)
        with (
            patch.object(obs, "OBS_ROOT", folder),
            patch.object(obs, "OBS_UNITS", self.root),
            patch.object(obs, "helper", b"import os\nserve()", create=True),
        ):
            plan = obs.observe(req)
            self.assertFalse(folder.exists())
            req.update(Dry=False, Expected="bad")
            with self.assertRaises(obs.Failure):
                obs.observe(req)
            req["Expected"] = plan["Revision"]
            req["Observation"]["Webhook"] = "https://example.org/private"
            result = obs.observe(req)
            self.assertNotIn("private", str(result))
            settings = folder / self.opts["ID"] / "settings.json"
            self.assertEqual(settings.stat().st_mode & 0o777, 0o600)
            service = next(self.root.glob("*.service"))
            timer = next(self.root.glob("*.timer"))
            self.assertNotIn("private", service.read_text())
            self.assertIn("OnUnitInactiveSec=60s", timer.read_text())
            if shutil.which("systemd-analyze"):
                subprocess.run(
                    ["systemd-analyze", "verify", str(service), str(timer)],
                    check=True,
                    capture_output=True,
                )
            req["Observation"]["Action"] = "disable"
            req["Expected"] = obs.observe(dict(req, Dry=True))["Revision"]
            obs.observe(req)
            self.assertFalse(settings.exists() or service.exists() or timer.exists())

    def test_backup_timer_failure(self):
        unit = "glx-db-" + "a" * 20
        (self.root / (unit + ".py")).touch()
        (self.root / (unit + ".timer")).touch()
        probes = {}
        with (
            patch.object(obs, "OBS_UNITS", self.root),
            patch.object(obs.subprocess, "run") as run,
        ):
            run.return_value.returncode = 0
            run.return_value.stdout = b"exit-code"
            obs.observed_timers(self.root, "api", probes)
            self.assertFalse(probes["api/backup-timer/" + unit])
            run.return_value.stdout = b"success"
            obs.observed_timers(self.root, "api", probes)
            self.assertTrue(probes["api/backup-timer/" + unit])

    def test_unknown_does_not_resolve(self):
        policy = dict(self.policy, Failures=1)
        obs.observe_record(
            self.db, dict(self.row, checks={"api/service/app": False}), policy, False
        )
        obs.observe_record(
            self.db, dict(self.row, checks={"api/deployment": False}), policy, False
        )
        self.assertEqual(
            self.db.execute("SELECT count(*) FROM incidents").fetchone()[0], 2
        )

    def test_tls_and_webhook(self):
        route = dict(Domain="api.example.org", Path="/", TLS="auto")
        with (
            patch.object(obs.socket, "create_connection"),
            patch.object(obs.ssl, "create_default_context") as tls,
            patch.object(obs.http.client, "HTTPConnection") as conn,
        ):
            tls.return_value.wrap_socket.return_value.getpeercert.return_value = {
                "notAfter": "Jan 11 00:00:00 2026 GMT"
            }
            conn.return_value.getresponse.return_value.status = 200
            self.assertEqual(obs.observed_route(route, 1767225600), (True, 10))
        with patch.object(obs.http.client, "HTTPSConnection") as client:
            client.return_value.getresponse.return_value.status = 302
            with self.assertRaises(obs.Failure):
                obs.observe_send("https://example.org/path", {})
            client.return_value.request.assert_called_once()
