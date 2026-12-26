import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import deploy
import host
import observe


class InventoryTest(unittest.TestCase):
    def test_access_credentials_use_stdin(self):
        with tempfile.TemporaryDirectory() as tmp:
            provider, client = Path(tmp)/"provider", Path(tmp)/"client"
            for project in (provider, client):
                (project/"images").mkdir(parents=True)
            (provider/"images"/"active.json").write_text('{"Images":{"postgres":"sha256:example"}}')
            spec = dict(Consumer=str(client), Service="postgres", Account="shop", Database="shop_db",
                        Hook="/opt/access/grant", Generate=True, Credential="SHOP_PASSWORD")
            with patch.object(deploy, "trusted"), patch.object(host, "trusted"), \
                    patch.object(deploy, "dependency"), patch.object(deploy, "compose", return_value="cid"), \
                    patch.object(deploy.subprocess, "run") as run:
                run.return_value.returncode = 0
                deploy.access(provider, "grant", spec)
                password = (client/".env").read_text().partition("=")[2]
                self.assertTrue(password.strip())
                self.assertEqual(run.call_args.kwargs["input"], password.encode())
                self.assertNotIn(password.strip(), str(run.call_args.args))
                deploy.access(provider, "grant", spec)
                self.assertEqual(run.call_args.kwargs["input"], password.encode())
                spec["Hook"] = "/opt/access/revoke"
                deploy.access(provider, "revoke", spec)
                self.assertEqual(run.call_args.kwargs["input"], b"")
                self.assertEqual((client/".env").read_text(), "SHOP_PASSWORD=" + password)
                run.return_value.returncode = 1
                with self.assertRaisesRegex(deploy.Failure, "Access hook failed"):
                    deploy.access(provider, "grant", spec)

    def test_inventory_rechecks_removed_containers(self):
        with patch.object(deploy, "listeners", return_value={}), patch.object(
                deploy, "docker", side_effect=["gone", deploy.Failure("inspect"), "", ""]):
            self.assertEqual(deploy.inventory([])["Containers"], [])
        with patch.object(deploy, "listeners", return_value={}), patch.object(
                deploy, "docker", side_effect=["same", deploy.Failure("inspect"), "same"]):
            with self.assertRaises(deploy.Failure):
                deploy.inventory([])

    def test_inventory_ownership(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root/"images").mkdir()
            (root/"images"/"active.json").write_text("{}")
            labels = {"com.docker.compose.project": "glx" + deploy.digest(tmp)[:20],
                      "com.docker.compose.project.working_dir": tmp, "com.docker.compose.service": "web"}
            def item(name, port, tags):
                return {"Name": name, "Config": {"Labels": tags, "Env": ["SECRET=canary"]},
                        "NetworkSettings": {"Ports": {"3000/tcp": [{"HostPort": port}]}},
                        "State": {"Status": "running"}}
            data = [item("/web", "11000", labels), item("/unrelated", "12000", {})]
            with patch.object(deploy, "trusted"), patch.object(deploy, "listeners", return_value={"53/udp"}), \
                    patch.object(deploy, "docker", side_effect=["a b", json.dumps(data)]):
                state = deploy.inventory([tmp])
            self.assertEqual(state["Ports"], {"53/udp": "host", "11000/tcp": tmp + ":web:3000/tcp",
                                               "12000/tcp": "external/unrelated"})
            self.assertNotIn("canary", str(state))

    @unittest.skipUnless(os.environ.get("GLX_TEST_DOCKER") == "1", "requires local cached Python image")
    def test_frontend_only(self):
        image = "python:3.12-slim-bookworm"
        docker = deploy.docker
        image_id = docker("image", "inspect", "-f", "{{.Id}}", image)
        def local(*args, **kwargs):
            if args[:2] == ("image", "tag"):
                return ""
            if args[:2] == ("info", "--format"):
                return "/tmp"
            return docker(*args, **kwargs)

        with tempfile.TemporaryDirectory() as tmp, patch.object(deploy, "trusted"), \
                patch.object(host, "trusted"), patch.object(deploy, "docker", side_effect=local):
            roots = [Path(tmp)/name for name in ("backend", "frontend")]
            def release(root, revision):
                port = "10000/tcp"
                old = deploy.read(root/"images"/"active.json")
                if old:
                    port = next(iter(json.loads(old)["Bindings"].values()))
                else:
                    used = deploy.inventory([])["Ports"]
                    port = next(f"{i}/tcp" for i in range(11000, 29000) if f"{i}/tcp" not in used)
                doc = {"services": {"app": {"image": image,
                         "command": ["python", "-m", "http.server", "3000"],
                         "environment": {"REV": revision}, "env_file": [".env"],
                         "volumes": ["./data:/data"], "ports": ["127.0.0.1:" + port.split("/")[0] + ":3000"]}}}
                req = dict(Root=str(root), Roots=[str(root)], Action="inspect", Domain="", Required=["KEY"],
                           Generate=[], Routes=[], Checks=[dict(Service="app", Port=3000, Path="/")],
                           Images={"app": image_id}, Release=revision, Migration=None, Compose=json.dumps(doc),
                           Source=revision, Force=False, Offline=True, Bindings={str(root)+":app:3000/tcp": port})
                state = deploy.dispatch(req, None)
                req.update(Action="activate", Expected=state["Revision"])
                deploy.dispatch(req, None)
                deploy.dependency(root)
                return deploy.compose(root, root/"docker-compose.yaml", "ps", "-q", "app")
            try:
                for root in roots:
                    (root/"images").mkdir(parents=True)
                    (root/"data").mkdir()
                    (root/"data"/"keep").write_text(root.name)
                    (root/".env").write_text("KEY=" + root.name)
                backend, frontend = roots
                first = release(backend, "one")
                with patch.object(observe, "trusted"):
                    sample = observe.observe_sample(dict(Projects={"api": str(backend)}, Policy={"Backups": {}}))
                    self.assertTrue(sample["checks"]["api/service/app"])
                    self.assertTrue(sample["checks"]["api/http/app:3000/"])
                    self.assertNotIn("KEY=", str(sample))
                second = release(frontend, "one")
                before = (backend/"images"/"active.json").read_text()
                self.assertNotEqual(second, release(frontend, "two"))
                rollback = dict(Root=str(frontend), Domain="", Action="rollback", Target="", Dry=True)
                preview = deploy.dispatch(rollback, None)
                deploy.dispatch(dict(rollback, Dry=False, Expected=preview["Revision"]), None)
                self.assertEqual(json.loads((frontend/"images"/"active.json").read_text())["Release"], "one")
                deploy.dependency(frontend)
                self.assertEqual(first, deploy.compose(backend, backend/"docker-compose.yaml", "ps", "-q", "app"))
                self.assertEqual(before, (backend/"images"/"active.json").read_text())
                for root in roots:
                    self.assertEqual((root/".env").read_text(), "KEY="+root.name)
                    self.assertEqual((root/"data"/"keep").read_text(), root.name)
            finally:
                for root in roots:
                    if (root/"images"/"one"/"compose.yaml").exists():
                        deploy.compose(root, root/"images"/"one"/"compose.yaml", "down", "-t", "1")
