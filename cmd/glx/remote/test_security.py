import json
import os
import tempfile
import subprocess
import unittest
from pathlib import Path
from unittest.mock import patch

import security as sec


class SecurityTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.rules = self.root / "user.rules"
        self.rules.write_text("existing rules\n")
        self.default = self.root / "defaults"
        self.default.write_text('DEFAULT_INPUT_POLICY="DROP"\n')
        self.active = False
        self.calls = []
        self.ssh = self.root / "policy.conf"
        self.store = self.root / "private"
        self.op = dict(
            Action="ssh",
            Scope="ssh",
            User="deploy",
            Port=2222,
            TCP=[80, 443, 2222],
            Projects={"api": str(self.root)},
            SSHFrom="192.0.2.0/24",
        )
        for p in (
            patch.multiple(
                sec,
                SEC_DIR=self.store,
                SEC_SSH=self.ssh,
                SEC_DEFAULT=self.default,
                SEC_UFW=self.root,
            ),
            patch.object(sec, "trusted"),
            patch("host.trusted"),
            patch("deploy.trusted"),
            patch.object(sec, "sec_run", side_effect=self.run_cmd),
            patch.object(sec.shutil, "which", return_value="/fake"),
            patch.object(sec, "helper", b"import os\nserve()", create=True),
        ):
            p.start()
            self.addCleanup(p.stop)

    def run_cmd(self, *args, **kwargs):
        self.calls.append(args)
        if args[:2] == ("sshd", "-T"):
            return "port 2222\n" + (
                sec.SEC_CONTENT.lower()
                if self.ssh.exists()
                else "passwordauthentication yes"
            )
        if args[:2] == ("ufw", "status"):
            return "Status: " + ("active" if self.active else "inactive")
        if args[:2] == ("ufw", "allow"):
            self.rules.write_text(self.rules.read_text() + " ".join(args) + "\n")
        if args[:2] == ("ufw", "--force"):
            self.active = args[-1] == "enable"
        return ""

    def change(self, action=None, revision=None):
        op = dict(self.op, Action=action or self.op["Action"])
        if revision is None:
            revision = sec.security_action(dict(Security=op, Dry=True))["Revision"]
        return sec.security_action(dict(Security=op, Dry=False, Expected=revision))

    def test_watchdog_and_verify(self):
        plan = sec.security_action(dict(Security=self.op, Dry=True))
        self.assertFalse(self.store.exists() or self.ssh.exists())
        with self.assertRaises(sec.Failure):
            self.change(revision="wrong")
        self.assertFalse(self.ssh.exists())
        token = self.change(revision=plan["Revision"])["Revision"]
        self.assertTrue(self.ssh.exists())
        self.assertTrue(any(c[0] == "systemd-run" for c in self.calls))
        with self.assertRaises(sec.Failure):
            self.change("confirm", "stale")
        with self.assertRaises(sec.Failure):
            self.change()
        sec.sec_watchdog(token)
        self.assertFalse(self.ssh.exists())
        token = self.change()["Revision"]
        self.change("confirm", token)
        sec.sec_watchdog(token)
        self.assertTrue(self.ssh.exists())
        undo = self.change("rollback")["Revision"]
        self.change("confirm", undo)
        self.assertFalse(self.ssh.exists() or (self.store / "ssh.json").exists())

    def test_apply_failure_and_preconditions(self):
        with patch.object(sec, "sec_arm", side_effect=sec.Failure("timer")):
            with self.assertRaises(sec.Failure):
                self.change()
        self.assertFalse(self.ssh.exists())
        with patch.object(sec, "hardened_ssh", return_value=False):
            with self.assertRaisesRegex(sec.Failure, "restored"):
                self.change()
        self.assertFalse(self.ssh.exists())
        self.op["User"] = "root"
        with self.assertRaises(sec.Failure):
            self.change()
        self.op["User"] = "deploy"
        self.ssh.write_text("# existing policy")
        with self.assertRaises(sec.Failure):
            self.change()
        self.assertEqual(self.ssh.read_text(), "# existing policy")

    def test_firewall_scoped_and_rollback(self):
        self.op.update(Action="firewall", Scope="firewall", SSHFrom="")
        with self.assertRaisesRegex(sec.Failure, "ssh-from"):
            self.change()
        self.op["SSHFrom"] = "192.0.2.0/24"
        token = self.change()["Revision"]
        self.assertTrue(self.active)
        self.assertIn(
            "from 192.0.2.0/24 to any port 2222 proto tcp", self.rules.read_text()
        )
        self.assertNotIn("allow 2222/tcp", self.rules.read_text())
        self.assertIn("allow 443/tcp", self.rules.read_text())
        self.change("confirm", token)
        before = self.rules.read_text()
        self.rules.write_text("external changes")
        with self.assertRaisesRegex(sec.Failure, "matching"):
            self.change("rollback")
        self.rules.write_text(before)
        undo = self.change("rollback")["Revision"]
        self.change("confirm", undo)
        self.assertFalse(self.active)
        self.assertEqual(self.rules.read_text(), "existing rules\n")

    def test_active_firewall_keeps_current_ssh(self):
        self.active = True
        self.op.update(Action="firewall", Scope="firewall", SSHFrom="")
        token = self.change()["Revision"]
        self.assertNotIn("2222", self.rules.read_text())
        sec.sec_watchdog(token)
        self.assertTrue(self.active)
        self.assertEqual(self.rules.read_text(), "existing rules\n")

    def test_permission_and_link_protection(self):
        path = self.root / ".env"
        path.write_text("PASSWORD=secret-canary")
        path.chmod(0o644)
        self.op.update(Action="permissions", Scope="permissions")
        with patch.object(sec, "sec_env", return_value=[*self.identity(path), 0o644]):
            result = self.change()
        self.assertNotIn("secret-canary", str(result))
        self.assertEqual(path.stat().st_mode & 0o777, 0o600)
        os.link(path, self.root / "hardlink")
        with self.assertRaises(sec.Failure):
            self.change()
        path.unlink()
        path.symlink_to(self.root / "hardlink")
        with self.assertRaises(sec.Failure):
            self.change()

    def identity(self, path):
        st = path.stat()
        return [st.st_dev, st.st_ino, st.st_ctime_ns]

    def test_redacted_container_report(self):
        labels = {
            "com.docker.compose.project": "glx" + sec.digest(str(self.root))[:20],
            "com.docker.compose.project.working_dir": str(self.root),
            "com.docker.compose.service": "app",
        }
        item = dict(
            Config=dict(Env=["API_TOKEN=secret-canary"], Labels=labels),
            HostConfig=dict(Privileged=True),
            Mounts=[dict(Source="/var/run/docker.sock")],
            NetworkSettings=dict(Ports={"80/tcp": [dict(HostIp="0.0.0.0")]}),
        )
        with patch.object(sec, "docker", side_effect=["abc", json.dumps([item])]):
            found = sec.sec_audit(self.op)["Findings"]
        self.assertNotIn("secret-canary", str(found))
        self.assertTrue(
            {"mount", "host-access", "docker-port", "container-user"}
            <= {r["Check"] for r in found}
        )

    @unittest.skipUnless(
        os.getenv("GLX_TEST_DOCKER") == "1", "requires cached Python image"
    )
    def test_isolated_service(self):
        path = self.root / "compose.yaml"
        service = dict(
            image="python:3.12-slim-bookworm",
            user="10001:10001",
            read_only=True,
            cap_drop=["ALL"],
            security_opt=["no-new-privileges:true"],
            pids_limit=64,
            command=["python", "-c", "import time; time.sleep(60)"],
        )
        path.write_text(json.dumps(dict(services=dict(app=service))))
        name = "glx" + sec.digest(str(self.root))[:20]
        args = ["docker", "compose", "-p", name, "-f", str(path)]
        try:
            subprocess.run(
                args + ["up", "--pull", "never", "-d"], check=True, capture_output=True
            )
            result = sec.sec_audit(self.op)
            errors = [
                item
                for item in result["Findings"]
                if item["Target"] in ("api/app", "api")
                and item["Check"] != "environment"
                or item["Check"] == "docker"
            ]
            self.assertEqual(errors, [])
        finally:
            subprocess.run(args + ["down", "-t", "1"], capture_output=True, check=True)
