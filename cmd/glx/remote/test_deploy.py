import hashlib
import io
import os
import subprocess
import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import deploy


class DeploymentTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        cache = patch.object(deploy, "CHUNKS", self.root/"test-cache")
        cache.start()
        self.addCleanup(cache.stop)
        self.images = self.root/"images"
        self.images.mkdir()
        (self.root/"data").mkdir()
        self.env = self.root/".env"
        self.env.write_text("KEEP=private-value\n")
        self.req = dict(Root=str(self.root), Domain="example.org", Required=["KEEP"],
                        Generate=["TOKEN"], Routes=[], Checks=[], Images={"app":"sha256:abc"},
                        Release="next", Migration=None, Compose="services: {}", Source="hash",
                        Force=False, Offline=False, Action="inspect")
        self.mock("trusted")
        self.mock("write", side_effect=lambda path, text: path.write_text(text))
        self.docker = self.mock("docker", return_value=str(self.root))
        self.compose = self.mock("compose")
        self.verify = self.mock("verify")

    def mock(self, name, **kwargs):
        p = patch.object(deploy, name, **kwargs)
        self.addCleanup(p.stop)
        return p.start()

    def test_adoption_revision_ignores_only_bridge_membership_changes(self):
        bridges = {n: dict(Name=n, Driver="bridge", Id=n+"-id", Containers={"old": {}})
                   for n in ("api", "files")}
        self.req["ExternalNetworks"] = list(bridges)

        def inspect(*args, **kwargs):
            if args[:2] == ("network", "inspect"):
                return json.dumps([bridges[args[2]]])
            return str(self.root)

        self.docker.side_effect = inspect
        def revision():
            return deploy.inspect_project(self.root, self.req)["Revision"]

        initial = revision()
        for bridge in bridges.values():
            bridge["Containers"].clear()
        self.assertEqual(initial, revision())
        bridges["api"]["Id"] = "replacement"
        self.assertNotEqual(initial, revision())
        bridges["api"]["Id"] = "api-id"
        (self.root/"docker-compose.yaml").write_text("services: {}")
        (self.images/"active.json").write_text(json.dumps(dict(
            Compose=deploy.digest("services: {}"), Env="changed", Release="another")))
        self.assertNotEqual(initial, revision())
        bridges["files"]["Driver"] = "host"
        with self.assertRaisesRegex(deploy.Failure, "Docker bridge"):
            revision()

    def test_profile_state(self):
        state = deploy.profile_state(self.root, dict(Action="profile-info"))
        self.assertEqual(state["Keys"], ["KEEP"])
        self.assertNotIn("private-value", str(state))
        with self.assertRaisesRegex(deploy.Failure, "verified"):
            deploy.profile_state(self.root, dict(Action="promotion"))
        image = "sha256:" + "a"*64
        record = dict(Release="stable", Health="passed", Source="hash", Commit="tested",
                      Images={"app": image}, Checks=[], Env=deploy.stamp(self.env),
                      Compose=deploy.digest("services: {}"))
        (self.root/"docker-compose.yaml").write_text("services: {}")
        (self.images/"active.json").write_text(json.dumps(record))
        state = deploy.profile_state(self.root, dict(Action="promotion"))
        self.verify.assert_called_once()
        self.assertEqual(state["Images"], record["Images"])
        self.assertEqual(state["Commit"], "tested")
        for release, target in [("older", image), ("stable", "sha256:" + "b"*64)]:
            with self.assertRaisesRegex(deploy.Failure, "changed"):
                deploy.profile_state(self.root, dict(Action="promotion-export",
                                                     Expected=release, Target=target))
        self.env.write_text("KEEP=other")
        with self.assertRaisesRegex(deploy.Failure, "changed"):
            deploy.profile_state(self.root, dict(Action="promotion"))

    def test_proxy_pool(self):
        route = dict(Domain="api.example.org", Path="/", Service="app", Port=8080,
                     Upstreams=["10.1.1.2:8080"], HealthPath="/ready", Balance="first")
        self.req["Routes"] = [route]
        text = deploy.candidate("", self.req)
        self.assertIn("lb_policy first", text)
        self.assertIn("health_uri /ready", text)
        self.assertIn(":8080 10.1.1.2:8080", text)
        if os.getenv("GLX_TEST_DOCKER") == "1":
            subprocess.run(["docker", "run", "--rm", "-i", "--network", "none", "--pull", "never",
                            "caddy:2-alpine", "caddy", "validate", "--config", "-", "--adapter", "caddyfile"],
                           input=text, text=True, check=True, stdout=subprocess.PIPE)
        route["Upstreams"] = ["host:80\n}"]
        with self.assertRaisesRegex(deploy.Failure, "pool"):
            deploy.candidate("", self.req)

    def test_plan_and_race(self):
        before = list(self.root.rglob("*"))
        state = deploy.dispatch(self.req, None)
        self.assertEqual(list(self.root.rglob("*")), before)
        self.assertNotIn("private-value", str(state))
        self.assertFalse(state["Active"])
        self.req.update(Action="activate", Expected="stale")
        with self.assertRaisesRegex(deploy.Failure, "changed"):
            deploy.dispatch(self.req, None)
        with deploy.lock(self.root), self.assertRaisesRegex(deploy.Failure, "Concurrent"):
            deploy.dispatch(self.req, None)
        self.compose.assert_not_called()

    def test_protected_env(self):
        self.req.update(Action="push", Env="KEEP=replacement")
        with self.assertRaisesRegex(deploy.Failure, "force"):
            deploy.dispatch(self.req, None)
        self.req.update(Force=True, Env="TOKEN=secret")
        with self.assertRaisesRegex(deploy.Failure, "KEEP"):
            deploy.dispatch(self.req, None)
        self.assertEqual(self.env.read_text(), "KEEP=private-value\n")

    def test_environment_plan(self):
        before = self.env.read_text()
        self.req.update(EnvKeys=["NEW"], EnvStamp=deploy.stamp(self.env), Required=["NEW"])
        state = deploy.dispatch(self.req, None)
        self.assertNotIn("private-value", str(state))
        self.assertEqual(self.env.read_text(), before)
        self.req.update(Action="activate", Expected=state["Revision"], EnvPatch={"NEW": "new-secret"})
        self.docker.side_effect = lambda *a, **kw: str(self.root) if a[0] == "info" else "sha256:abc"
        deploy.dispatch(self.req, None)
        self.assertTrue(self.env.read_text().startswith(before + "NEW=new-secret\n"))
        self.assertNotIn("new-secret", (self.images/"active.json").read_text())
        self.req.update(Action="inspect", EnvStamp="stale")
        with self.assertRaisesRegex(deploy.Failure, "environment changed"):
            deploy.dispatch(self.req, None)

    def test_server_conflict_and_compose_rejection(self):
        self.req.update(EnvKeys=["KEEP"], Force=True, EnvPatch={"KEEP": "new-secret"})
        with self.assertRaisesRegex(deploy.Failure, "Conflicting"):
            deploy.dispatch(self.req, None)
        self.req.update(ReplaceEnv=True)
        self.docker.return_value = "sha256:abc"
        self.compose.side_effect = deploy.Failure("config failed")
        with self.assertRaisesRegex(deploy.Failure, "config failed"):
            deploy.activate(self.root, self.req)
        self.assertEqual(self.env.read_text(), "KEEP=private-value\n")

    def test_readiness_only_returns_names(self):
        self.req.update(Action="readiness")
        state = deploy.dispatch(self.req, None)
        self.assertEqual(state["Present"], ["KEEP"])
        self.assertNotIn("private-value", str(state))
        self.assertGreater(state["Free"], 0)

    def test_interrupted_corrupt_and_oversized(self):
        art = dict(Size=10, Bytes=3, Sum=hashlib.sha256(b"abc").hexdigest())
        self.req.update(Upload=art)
        for data in (b"ab", b"xyz"):
            with self.assertRaises(deploy.Failure):
                deploy.receive(self.root, self.req, io.BytesIO(data))
        art["Size"] = 1 << 60
        with self.assertRaisesRegex(deploy.Failure, "disk"):
            deploy.receive(self.root, self.req, io.BytesIO(b"abc"))
        self.docker.assert_not_called()
        self.assertFalse(list(self.images.iterdir()))

    def test_activation_and_health_failure(self):
        self.docker.return_value = "sha256:abc"
        deploy.activate(self.root, self.req)
        original = self.env.read_text()
        self.assertTrue(original.startswith("KEEP=private-value\nTOKEN="))
        active = self.images/"active.json"
        self.assertNotIn("private-value", active.read_text())
        self.req.update(Release="bad", Compose="changed")
        self.verify.side_effect = deploy.Failure("unhealthy")
        with self.assertRaisesRegex(deploy.Failure, "unhealthy"):
            deploy.activate(self.root, self.req)
        self.assertEqual(self.env.read_text(), original)
        self.assertEqual(json.loads(active.read_text())["Release"], "next")
        self.assertEqual((self.images/"bad"/"previous.yaml").read_text(), "services: {}")
        self.assertTrue((self.images/"pending.json").exists())

    def test_migration_failure_blocks_retry(self):
        self.docker.return_value = "sha256:abc"
        self.req["Migration"] = dict(Service="app", Command="fixture")
        self.compose.side_effect = [None, deploy.Failure("failed")]
        with self.assertRaises(deploy.Failure):
            deploy.activate(self.root, self.req)
        pending = json.loads((self.images/"pending.json").read_text())
        self.assertIn("failed", pending["Migration"])
        self.assertFalse((self.root/"docker-compose.yaml").exists())
        with self.assertRaisesRegex(deploy.Failure, "Pending"):
            deploy.inspect_project(self.root, self.req)

    def test_shared_routes_and_restore(self):
        self.req["Routes"] = [dict(Domain="example.org", Service="app", Path="/", Port=80)]
        custom = "other.org {\n    respond 204\n}\n"
        first = deploy.candidate(custom, self.req)
        # Go Compose aliases encode the first 20 SHA-256 bytes as 40 hex digits.
        alias = deploy.digest(self.req["Root"] + "/app")[:40]
        self.assertIn(f"reverse_proxy glx-{alias}:80", first)
        self.req.update(Root="/opt/other")
        with self.assertRaises(deploy.Failure):
            deploy.candidate(first, self.req)
        self.req["Routes"][0]["Path"] = "/api"
        merged = deploy.candidate(first, self.req)
        self.assertIn(custom, merged)
        self.assertEqual(merged.count("reverse_proxy"), 2)
        self.assertIn("path /api /api/*", merged)
        self.assertEqual(deploy.candidate(merged, self.req), merged)
        site = self.root/"Caddyfile"
        site.write_text(first)
        self.mock("SITE", new=site)
        self.mock("CADDY", new=self.root)
        self.mock("container", return_value="cid")
        self.docker.side_effect = [None, deploy.Failure("reload"), None, None]
        with self.assertRaisesRegex(deploy.Failure, "reload"):
            deploy.proxy_change(self.req)
        self.assertEqual(site.read_text(), first)
