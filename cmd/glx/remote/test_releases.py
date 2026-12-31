import gzip
import hashlib
import io
import json
import os
import socket
import ssl
import subprocess
import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import patch

import deploy
import host


class ReleaseTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.enter(patch.object(deploy, "CHUNKS", self.root/"test-cache"))
        self.images = self.root/"images"
        self.images.mkdir()
        (self.root/"data").mkdir()
        (self.root/".env").write_text("SECRET=private-canary")
        self.req = dict(Root=str(self.root), Domain="", Images={"app":"sha256:abc"},
                        Source="hash", Routes=[], Checks=[], Required=[], Generate=[],
                        Release="one", Migration=None, Compose="services: {}", Force=False,
                        Dry=True, Target="", Keep=1)
        self.enter(patch.object(deploy, "trusted"))
        self.enter(patch.object(host, "trusted"))
        self.docker = self.enter(patch.object(deploy, "docker", return_value="sha256:abc"))
        self.compose = self.enter(patch.object(deploy, "compose"))
        self.verify = self.enter(patch.object(deploy, "verify"))

    def enter(self, p):
        self.addCleanup(p.stop)
        return p.start()

    def operation(self, action):
        req = dict(self.req, Action=action)
        state = deploy.dispatch(req, None)
        if "Revision" in state:
            return deploy.dispatch(dict(req, Dry=False, Expected=state["Revision"]), None)
        return state

    def test_history_rollback_prune_and_drift(self):
        for name in ("one", "two", "three"):
            self.req.update(Release=name, Compose=name)
            deploy.activate(self.root, self.req)
        self.assertNotIn("private-canary", str(self.operation("history")))
        self.operation("prune")
        self.assertTrue((self.images/"two").exists())
        self.operation("rollback")
        self.assertEqual((self.root/"docker-compose.yaml").read_text(), "two")
        self.req["Target"] = "three"
        (self.root/".env").write_text("SECRET=changed")
        with self.assertRaisesRegex(deploy.Failure, "Environment changed"):
            self.operation("rollback")

    def test_auto_and_recovery(self):
        deploy.activate(self.root, self.req)
        self.req.update(Release="two", AutoRollback=True)
        self.verify.side_effect = [deploy.Failure("unhealthy"), None]
        with self.assertRaisesRegex(deploy.Failure, "restored"):
            deploy.activate(self.root, self.req)
        self.assertFalse((self.images/"pending.json").exists())
        self.req.update(Release="three", AutoRollback=False)
        self.verify.side_effect = deploy.Failure("unhealthy")
        with self.assertRaises(deploy.Failure):
            deploy.activate(self.root, self.req)
        self.verify.side_effect = None
        self.operation("resume")
        self.assertEqual(json.loads((self.images/"active.json").read_text())["Release"],"three")

    def test_backup_failure_restores_environment(self):
        self.req.update(EnvKeys=["NEW_KEY"], EnvPatch={"NEW_KEY":"replacement"},
                        MigrationID="id", Migration=dict(Service="app", Command="up",
                        Backup="required", BackupCommand="backup"))
        self.compose.side_effect = [None, deploy.Failure("backup error")]
        with self.assertRaisesRegex(deploy.Failure, "backup error"):
            deploy.activate(self.root, self.req)
        self.assertEqual((self.root/".env").read_text(), "SECRET=private-canary")
        self.assertFalse((self.images/"pending.json").exists())
        self.assertEqual(json.loads((self.images/"one"/"release.json").read_text())["Migration"], "backup failed")

    def test_migration_safety(self):
        deploy.activate(self.root, self.req)
        self.req.update(Release="two", MigrationID="id", Migration=dict(Service="app", Command="up",
                        Backup="required", BackupCommand="backup", Rollback="down"))
        deploy.activate(self.root, self.req)
        with self.assertRaisesRegex(deploy.Failure, "compatibility"):
            self.operation("rollback")
        self.req.update(Release="three")
        deploy.activate(self.root, self.req)
        self.assertEqual(sum("run" in c.args for c in self.compose.call_args_list), 2)
        self.req.update(Release="four", MigrationID="new")
        self.compose.side_effect = [None, None, deploy.Failure("failed")]
        with self.assertRaises(deploy.Failure):
            deploy.activate(self.root, self.req)
        for action in ("resume","abort"):
            with self.assertRaisesRegex(deploy.Failure, "uncertain"):
                self.operation(action)

    def test_chunk_resume_and_corruption(self):
        self.enter(patch.object(deploy,"CHUNKS",self.root/"chunks"))
        raw = [b"a"*5000,b"b"*3000]
        blobs = list(map(gzip.compress,raw))
        parts = [dict(Sum=hashlib.sha256(b).hexdigest(), Size=len(a), Bytes=len(b)) for a,b in zip(raw,blobs)]
        art = dict(Chunks=parts, ID="sha256:abc", Sum=hashlib.sha256(b"".join(raw)).hexdigest(), Size=8000)
        def transfer(action, data=b""):
            return deploy.transfer(self.root, dict(Action=action, Upload=art), io.BytesIO(data))
        self.docker.return_value=""
        with self.assertRaises(deploy.Failure):
            transfer("chunks", blobs[0]+blobs[1][:10])
        self.assertEqual(transfer("missing")["Missing"], {parts[1]["Sum"]:True})
        deploy.chunk_path(parts[0]).write_bytes(b"bad")
        self.assertEqual(len(transfer("missing")["Missing"]),2)
        transfer("chunks",b"".join(blobs))
        self.docker.return_value="sha256:abc"
        transfer("assemble")
        self.assertEqual(deploy.cache_operation(dict(Action="cache-clean",Dry=True,Days=0))["Cache"]["Count"],2)

    def test_offline_routes(self):
        for mode, value in (("internal","tls internal"),("manual","/certificates/"),("off","http://test.example")):
            self.req["Routes"]=[dict(Domain="test.example",Port=80,Path="/",Service="app",TLS=mode,Slot="a"*64)]
            site=deploy.candidate(host.MARK+"\n",self.req)
            self.assertIn(value,site)
            self.assertEqual(site,deploy.candidate(site,self.req))

    def test_strategy_switch(self):
        deploy.activate(self.root, self.req)
        self.req.update(Release="two",Strategy="blue-green",Preview="services: {}",
                        Routes=[dict(Domain="test.example",Port=80,Path="/",Service="app")])
        self.docker.side_effect=lambda *a,**kw:"" if a[0]=="ps" else "sha256:abc"
        with patch.object(deploy,"proxy_change") as switch:
            deploy.activate(self.root,self.req)
            self.assertEqual(switch.call_count,2)
            self.assertEqual(switch.call_args_list[0].args[0]["Routes"][0]["Preview"],"two")
            self.assertNotIn("Preview",switch.call_args_list[1].args[0]["Routes"][0])


@unittest.skipUnless(os.environ.get("GLX_TEST_DOCKER")=="1","needs cached Caddy and OpenSSL")
class OfflineTLSTest(unittest.TestCase):
    def test_caddy_manual(self):
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp)
            (root/"certificates").mkdir()
            domain="manual.test"
            slot=deploy.digest(domain)
            site=root/"Caddyfile"
            req=dict(Root="/opt/test",Domain=domain,Routes=[dict(Domain=domain,Service="app",Port=80,
                     Path="/",TLS="manual",Slot=slot)])
            site.write_text(":80 {\n respond 200\n}\n")
            def docker(*args):
                return subprocess.check_output(["docker",*args],text=True).strip()
            cid=docker("run","--rm","--pull","never","-d","-p","127.0.0.1::443",
                       "-v",f"{site}:/etc/caddy/Caddyfile:ro","-v",f"{root}/certificates:/certificates:ro","caddy:2-alpine")
            try:
                port=int(docker("port",cid,"443/tcp").split(":")[-1])
                def probe(routes):
                    ca=root/"certificates"/slot/"live"/"ca.pem"
                    ctx=ssl.create_default_context(cafile=str(ca))
                    with socket.create_connection(("127.0.0.1",port),timeout=5) as conn:
                        with ctx.wrap_socket(conn,server_hostname=domain) as sock:
                            sock.sendall(b"GET / HTTP/1.1\r\nHost: manual.test\r\nConnection: close\r\n\r\n")
                            self.assertIn(b"200",sock.recv(128))
                with patch.object(deploy,"CADDY",root),patch.object(deploy,"SITE",site), \
                     patch.object(deploy,"trusted"),patch.object(host,"trusted"), \
                     patch.object(deploy,"routed",side_effect=probe),patch.object(deploy,"container",return_value=cid):
                    old=""
                    for i in range(2):
                        subprocess.run(["openssl","req","-x509","-newkey","rsa:2048","-nodes","-days","2",
                            "-subj","/CN="+domain,"-addext","subjectAltName=DNS:"+domain,"-out",str(root/"leaf"),
                            "-keyout",str(root/"key")],check=True,capture_output=True)
                        chain=(root/"leaf").read_text()
                        cert=dict(Slot=slot,Domain=domain,Chain=chain,CA=chain,Key=(root/"key").read_text(),
                                  Expected=old,Sum=deploy.digest(chain+chain),Expires=int(time.time())+86400)
                        deploy.certificates(dict(Action="cert-sync",Cert=cert))
                        if not i:
                            first=cert["Sum"]
                            text=deploy.candidate("",req).replace("reverse_proxy glx-"+deploy.digest("/opt/test/app")[:20]+":80","respond 200")
                            site.write_text(text)
                            deploy.reload_tls(cid)
                            probe(req["Routes"])
                        old=cert["Sum"]
                    deploy.certificates(dict(Action="cert-rollback",Cert=dict(cert,Expected=old)))
                    self.assertEqual(deploy.cert_version(root/"certificates"/slot,"live"),first)
            finally:
                docker("stop","-t","1",cid)
