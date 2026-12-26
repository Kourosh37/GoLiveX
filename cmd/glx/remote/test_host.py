import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import host


class HostTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.base = Path(tmp.name)
        self.project = self.base / "project"
        self.req = dict(Timezone="UTC", Swap="off", Dirs=[str(self.project)],
                        Domain="app.example.com", Rotation=False, Docker=True)
        self.running = False
        for key, value in dict(
            CADDY=self.base / "caddy",
            COMPOSE=self.base / "caddy/docker-compose.yaml",
            SITE=self.base / "caddy/Caddyfile",
            ENGINE=self.base / "daemon.json",
            run=self.command,
        ).items():
            self.enter(patch.object(host, key, value))
        self.enter(patch.object(host.shutil, "which", return_value="/usr/bin/docker"))
        self.enter(patch.object(host.platform, "freedesktop_os_release",
                                return_value={"ID": "ubuntu", "VERSION_ID": "24.04"}))
        self.enter(patch.object(host.platform, "machine", return_value="aarch64"))
        self.enter(patch.object(host, "trusted", side_effect=self.check_path))

    def enter(self, mock):
        mock.start()
        self.addCleanup(mock.stop)

    def check_path(self, path, directory=False):
        if path != Path("/opt") and not path.is_relative_to(self.base):
            raise AssertionError(path)

    def command(self, *args, **kwargs):
        if args[0] == "timedatectl":
            return "UTC" if "Timezone" in args else "yes"
        if args[:2] == ("docker", "ps"):
            return "abc" if self.running else ""
        if args[:2] == ("systemctl", "is-enabled"):
            return "enabled"
        if args[0] == "ss":
            return ""
        if args[:3] == ("docker", "network", "ls"):
            return host.NETWORK
        if args[:3] == ("docker", "network", "inspect"):
            return "bridge"
        if args[:2] == ("docker", "compose") and "up" in args:
            self.running = True
        return "active"

    def test_plan_and_repeat(self):
        steps = host.inspect(self.req)
        self.assertFalse(self.project.exists())
        self.assertFalse(host.CADDY.exists())
        for apply in steps.values():
            apply()
        env = self.project / ".env"
        self.assertEqual(env.stat().st_mode & 0o777, 0o600)
        env.write_text("KEEP=1")
        self.assertEqual(host.inspect(self.req), {})
        self.assertEqual(env.read_text(), "KEEP=1")
        self.assertIn(self.req["Domain"], host.SITE.read_text())
        host.COMPOSE.write_text("custom")
        self.assertEqual(host.inspect(self.req), {})
        self.assertEqual(host.COMPOSE.read_text(), "custom")

    def test_no_acme_placeholder(self):
        plan = host.inspect(dict(self.req, HTTPS="manual", Offline=True))
        for apply in plan.values():
            apply()
        self.assertIn(":80 {", host.SITE.read_text())
        self.assertNotIn(self.req["Domain"], host.SITE.read_text())
        self.assertIn("/certificates:ro", host.COMPOSE.read_text())
        self.assertEqual(host.inspect(dict(self.req, HTTPS="manual", Offline=True)), {})
        with self.assertRaisesRegex(ValueError, "Offline setup"):
            host.inspect(dict(self.req, HTTPS="auto", Offline=True))

    def test_refuse_conflict(self):
        with patch.object(host, "run", side_effect=lambda *a, **k:
                          "busy" if a[0] == "ss" else self.command(*a, **k)):
            with self.assertRaisesRegex(ValueError, "ports"):
                host.inspect(self.req)

    def test_rotation_and_recovery(self):
        old = '{"debug":true,"log-opts":{"max-size":"20m"}}'
        host.ENGINE.write_text(old)
        new = json.loads(host.rotation())
        self.assertTrue(new["debug"])
        self.assertEqual(new["log-opts"], {"max-size": "20m", "max-file": "3"})
        with patch.object(host, "run", side_effect=["", ValueError("restart failed"), ""]):
            with self.assertRaisesRegex(ValueError, "restart"):
                host.configure_logs()
        self.assertEqual(host.ENGINE.read_text(), old)

    def test_reload_requires_validation(self):
        with patch.object(host, "run", side_effect=["abc", ValueError("invalid")]) as run:
            with self.assertRaisesRegex(ValueError, "invalid"):
                host.proxy("proxy reload")
            self.assertEqual(run.call_count, 2)

    def test_drift(self):
        with patch.object(host, "open", return_value=tempfile.TemporaryFile()):
            with self.assertRaisesRegex(ValueError, "Plan changed"):
                host.setup(dict(self.req, Action="apply", Approved=[]))
        self.assertFalse(self.project.exists())


if __name__ == "__main__":
    unittest.main()
