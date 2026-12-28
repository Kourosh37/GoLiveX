import base64
import contextlib
import json
import os
from pathlib import Path
import secrets
import subprocess
import tempfile
import time
import unittest
from unittest.mock import patch

import deploy
import host


class HubTest(unittest.TestCase):
    def test_first_install_capacity(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(deploy, "trusted"), patch.object(host, "trusted"):
            base = Path(tmp)
            h = dict(App="filebrowser", Name="files", Domain="", IP="", CPU=2, Disk=128, Memory=512)
            req = dict(Action="hub-init", Hub=h)
            capacity = dict(CPUs=1, Memory=256 << 20, Free=128 << 20)
            with patch.object(deploy, "hub_capacity", return_value=capacity):
                for value in (False, "true", 1):
                    h["AllowLowResources"] = value
                    with self.assertRaisesRegex(deploy.Failure, "CPU or RAM"):
                        deploy.hub_manage(req, base)
                h["AllowLowResources"] = True
                capacity["Free"] -= 1
                with self.assertRaisesRegex(deploy.Failure, "disk"):
                    deploy.hub_manage(req, base)
                self.assertFalse((base/"glx-files").exists())
                capacity["Free"] += 1
                deploy.hub_manage(req, base)
                marker = json.loads((base/"glx-files"/".glx-hub.json").read_text())
                self.assertNotIn("AllowLowResources", marker)

    def test_rocketchat_requires_avx(self):
        with patch.object(deploy.platform, "machine", return_value="x86_64"), patch.object(Path, "read_text", return_value="flags : sse avx2"):
            with self.assertRaisesRegex(deploy.Failure, "AVX"):
                deploy.hub_capacity(Path("/"), "rocketchat")

    def test_inventory(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(deploy, "trusted"), patch.object(host, "trusted"):
            base = Path(tmp)
            h = dict(App="forgejo", Name="git", Domain="", IP="", CPU=1, Disk=1, Memory=1)
            req = dict(Action="hub-init", Hub=h)
            deploy.hub_manage(req, base)
            deploy.hub_manage(req, base)
            self.assertEqual(deploy.hub_inventory(base)["Instances"][0]["Status"], "reserved")
            with self.assertRaises(deploy.Failure):
                deploy.hub_manage(dict(req, Hub=dict(h, App="jitsi")), base)
            with self.assertRaises(deploy.Failure):
                deploy.hub_manage(dict(req, Hub=dict(h, Name="../escape")), base)
            data = base/"glx-git"/"data"/"keep"
            data.write_text("test")
            deploy.hub_manage(dict(req, Action="hub-remove"), base)
            self.assertEqual(data.read_text(), "test")

    def test_runner_opt_in(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(deploy, "trusted"), patch.object(host, "trusted"):
            base = Path(tmp)
            h = dict(App="forgejo", Name="git", Runner=True, Domain="", IP="", CPU=1, Disk=1, Memory=1)
            req = dict(Action="hub-init", Hub=h)
            deploy.hub_manage(req, base)
            self.assertTrue((base/"glx-git"/".glx-runner").is_dir())
            self.assertTrue(deploy.hub_inventory(base)["Instances"][0]["Runner"])
            with self.assertRaises(deploy.Failure):
                deploy.hub_manage(dict(req, Hub=dict(h, Runner=False)), base)
            with self.assertRaises(deploy.Failure):
                deploy.hub_manage(dict(req, Hub=dict(h, Name="other", App="jitsi")), base)

    @unittest.skipUnless(os.getenv("GLX_TEST_RUNNER") == "1", "requires trusted Docker socket and preloaded job image")
    def test_runner_workflow(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(deploy, "trusted"), patch.object(host, "trusted"):
            root = Path(tmp)
            file = root/"compose.json"
            (root/".env").touch()
            (root/".glx-runner").mkdir()
            manifest = json.loads((Path(__file__).parent.parent/"hub"/"forgejo.json").read_text())
            web = manifest["services"]["web"]
            web.pop("ports")
            web["image"] = manifest["images"]["web"]["digest"]
            web["volumes"] = ["git:/data"]
            web["environment"].update(FORGEJO__actions__ENABLED="true", FORGEJO__server__SSH_PORT="22",
                                      FORGEJO__server__SSH_DOMAIN="localhost", FORGEJO__server__ROOT_URL="http://localhost:3000/")
            runner = dict(image=manifest["images"]["runner"]["digest"], user="0:0",
                          volumes=["/var/run/docker.sock:/var/run/docker.sock", "./.glx-runner:/etc/glx:ro"],
                          command=["sh", "-ec", "until test -s /etc/glx/config.json; do sleep 1; done; exec forgejo-runner daemon --config /etc/glx/config.json"])
            file.write_text(json.dumps(dict(services=dict(web=web, runner=runner), volumes=dict(git={}),
                                            networks=dict(default=dict(internal=True)))))
            try:
                deploy.compose(root, file, "up", "-d", "--pull", "never")
                cid = deploy.compose(root, file, "ps", "-q", "web")
                for _ in range(25):
                    try:
                        deploy.account_api(cid, 3000, "/api/healthz", "GET")
                        break
                    except (OSError, deploy.Failure):
                        time.sleep(1)
                account = dict(App="forgejo", Username="glxowner", Email="test@example.com", Password="Demo$Test!42")
                deploy.provision_account(root, file, account)
                deploy.setup_runner(root, file)
                deploy.setup_runner(root, file)

                def api(path, method="GET", data=None):
                    return deploy.account_api(cid, 3000, "/api/v1/"+path, method, data, auth="glxowner:"+account["Password"])

                api("user/repos", "POST", dict(name="test", auto_init=True, default_branch="main"))
                repo = "repos/glxowner/test/"
                workflow = b"""name: Smoke
on: [push]
jobs:
  verify:
    runs-on: ubuntu-latest
    steps:
      - run: test ! -S /var/run/docker.sock && node -v
"""
                api(repo+"contents/.forgejo/workflows/test.yml", "POST",
                    dict(content=base64.b64encode(workflow).decode(), message="test"))
                for _ in range(30):
                    runs = api(repo+"actions/runs")["workflow_runs"]
                    if runs and runs[0]["status"] == "success":
                        return
                    time.sleep(2)
                self.fail("Forgejo Actions workflow did not succeed")
            finally:
                deploy.compose(root, file, "down", "-v", "-t", "1")

    def test_first_account_only(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(deploy, "trusted"):
            root = Path(tmp)
            (root/"images").mkdir()
            (root/".glx-hub.json").write_text(json.dumps(dict(Name="git", App="forgejo")))
            account = dict(Instance="git", App="forgejo", Username="owner")
            self.assertEqual(deploy.initial_account(root, dict(Account=account)), account)
            with self.assertRaises(deploy.Failure):
                deploy.initial_account(root, {})
            for path in ("images/active.json", "images/uninstalled.json", ".glx-account.json"):
                (root/path).write_text("{}")
                with self.assertRaises(deploy.Failure):
                    deploy.initial_account(root, dict(Account=account))
                self.assertIsNone(deploy.initial_account(root, {}))
                (root/path).unlink()

    def test_mismatch(self):
        with self.assertRaises(deploy.Failure), patch.object(deploy, "docker") as docker:
            deploy.hub_image(dict(Hub=dict(Sources=["a@sha256:"+"a"*64, "b@sha256:"+"b"*64]), Offline=False))
        docker.assert_not_called()

    @unittest.skipUnless(os.getenv("GLX_TEST_HUB") == "1", "requires preloaded pinned images")
    def test_offline(self):
        # No published ports, external network or access to the Docker socket.
        first = None
        cases = "forgejo forgejo filebrowser jitsi rocketchat"
        for idx,app in enumerate(os.getenv("GLX_TEST_APPS", cases).split()):
            with self.subTest(app=app), contextlib.ExitStack() as stack:
                cleanup = self.addCleanup if idx < 4 else stack.callback
                manifest = json.loads((Path(__file__).parent.parent/"hub"/(app+".json")).read_text())
                tmp = tempfile.TemporaryDirectory()
                cleanup(tmp.cleanup)
                path = Path(tmp.name)/"compose.json"
                name = deploy.compose_name(path.parent, path)
                account = dict(App=app, Username="demoowner", Email="owner@example.com", DisplayName="Demo Owner",
                               Password="Demo$Test!42", Hash="$2b$12$6loVHMVjv6B1QH07kxHQ5Od8P957e.7eNua86UUUmR31P8txr2Zw.")
                args = ["docker", "compose", "-p", name, "-f", str(path)]
                volumes = {}
                services = manifest["services"]
                for key, svc in services.items():
                    pin = manifest["images"][key]
                    svc["image"] = pin["digest"]
                    svc.pop("ports", None)
                    svc.pop("restart", None)
                    env = svc.get("environment", {})
                    for k, v in env.items():
                        env[k] = v.replace("@HOST@", "meet.test").replace("@URL@", "https://meet.test").replace("@MEDIA@", "10000").replace("@SSH@", "2222").replace("@IP@", "192.0.2.1")
                    for idx, mount in enumerate(svc.get("volumes", [])):
                        directory, target = mount.split(":", 1)
                        volume = Path(directory).name
                        if volume in manifest.get("owners", {}):
                            folder = path.parent/directory
                            folder.mkdir(parents=True, exist_ok=True)
                            folder.chmod(0o777)
                        else:
                            volumes[volume] = {}
                            svc["volumes"][idx] = volume + ":" + target
                (path.parent/".env").write_text("".join(k+"="+secrets.token_hex(32)+"\n" for k in manifest["generate"]))
                path.write_text(json.dumps(dict(services=services, volumes=volumes, networks=dict(default=dict(internal=True)))))
                cleanup(subprocess.run, args+["down", "-v", "-t", "1"], capture_output=True)
                deploy.bootstrap_web(path.parent, path, account)
                subprocess.run(args+["up", "-d", "--pull", "never", "--no-build"], check=True, stdout=subprocess.DEVNULL)
                cid = subprocess.check_output(args+["ps", "-q", "web"], text=True).strip()
                env = json.loads(deploy.docker("inspect", cid))[0]["Config"]["Env"]
                self.assertFalse(any(item.startswith(("FB_PASSWORD=", "ADMIN_PASS=")) for item in env))
                if not first:
                    first = cid
                url = "http://web:"+str(manifest["port"])+manifest["check"]
                code = "import http.client; c=http.client.HTTPConnection('web',%d,timeout=4);c.request('GET',%r);r=c.getresponse();assert 200<=r.status<400,r.status" % (manifest["port"], manifest["check"])
                probe = ["docker", "run", "--rm", "--pull=never", "--network", name+"_default", "python:3.12-slim-bookworm", "python", "-c", code]
                for _ in range(10):
                    if subprocess.run(probe, capture_output=True).returncode == 0:
                        break
                    time.sleep(2)
                else:
                    self.fail(url)
                self.assertEqual(deploy.docker("inspect", "-f", "{{.State.Running}}", first), "true")
                deploy.provision_account(path.parent, path, account)
                if app == "forgejo":
                    admin = ("exec", "-u", "git", cid, app, "admin", "user")
                    deploy.docker(*admin, "create", "--username", "testowner", "--email",
                                  "second@example.com", "--admin", "--random-password", "--must-change-password=true")
                    self.assertIn("testowner", deploy.docker(*admin, "list"))
                if app=="rocketchat":
                    self.assertIn("rs0",subprocess.check_output(args+["exec","-T","mongo","mongosh","--quiet","--eval","db.hello().setName"],text=True))
                    self.assertTrue(subprocess.check_output(args+["ps","-q","nats"],text=True).strip())
                if app == "filebrowser":
                    probe[-1] = """import http.client,json,sys
c=http.client.HTTPConnection('web',80,timeout=4)
c.request('POST','/api/login',json.dumps(dict(username='demoowner',password=sys.stdin.read())),{'Content-Type':'application/json'})
r=c.getresponse()
assert r.status==200,r.status
jwt=r.read().decode()
c.request('GET','/api/resources/',headers={'X-Auth':jwt})
assert c.getresponse().status==200"""
                    subprocess.run(probe[:2]+["-i"]+probe[2:],input=account["Password"].encode(),check=True)
                if app == "jitsi":
                    probe[-1] = """import http.client
c = http.client.HTTPConnection('web',80,timeout=5)
c.request('GET','/xmpp-websocket',headers={'Connection':'Upgrade','Upgrade':'websocket',
 'Sec-WebSocket-Protocol':'xmpp','Sec-WebSocket-Version':'13','Sec-WebSocket-Key':'dGhlIHNhbXBsZSBub25jZQ=='})
r=c.getresponse()
assert r.status==101,r.status"""
                    for _ in range(20):
                        logs = subprocess.check_output(args+["logs", "prosody"], text=True)
                        if all("Authenticated as "+user+"@" in logs for user in ("focus", "jvb")):
                            break
                        time.sleep(1)
                    else:
                        self.fail("Jicofo or JVB not authenticated")
                    if subprocess.run(probe).returncode:
                        logs = subprocess.check_output(args+["logs", "web"], text=True)
                        for line in logs.splitlines():
                            if "upstream" in line:
                                print(line[:200])
                        self.fail("XMPP WebSocket handshake failed")

    def test_signed_apt_fallback(self):
        calls = []
        def apt(*args, **kwargs):
            calls.append(args)
            if len(calls) == 1:
                raise ValueError("unavailable")
            source = next(a.split("=", 1)[1] for a in args if a.startswith("Dir::Etc::sourcelist="))
            text = Path(source).read_text()
            self.assertIn("signed-by=/usr/share/keyrings/ubuntu-archive-keyring.gpg", text)
            self.assertIn("noble-security", text)
            self.assertNotIn("trusted=yes", text)
        with patch.object(host, "run", side_effect=apt), patch.object(host.platform, "machine", return_value="x86_64"), patch.object(host.platform, "freedesktop_os_release", return_value=dict(ID="ubuntu", VERSION_CODENAME="noble")):
            host.packages(["docker.io", "docker-compose-v2"], ["https://example.org/ubuntu/"])
        self.assertIn("--download-only", calls[-2])
        self.assertIn("--no-download", calls[-1])
