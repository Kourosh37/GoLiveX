import base64
import contextlib
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import deploy
import host
import operations
import recovery
import snapshot


class RecoveryTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.base = Path(tmp.name)
        for mod in (host, deploy, operations, recovery, snapshot):
            mock = patch.object(mod, "trusted")
            mock.start()
            self.addCleanup(mock.stop)

    def test_root_and_target_checks(self):
        for name in ("../escape", "caddy", "nested/project", ".hidden"):
            with self.assertRaises(deploy.Failure):
                recovery.recovery_roots(dict(Roots=[str(self.base/name)]), self.base)
        with self.assertRaises(deploy.Failure):
            recovery.recovery_destination([self.base], False)

    def test_probe_raw_ubuntu(self):
        with patch.object(deploy.platform, "freedesktop_os_release",
                          return_value=dict(ID="ubuntu", VERSION_ID="24.04", PRETTY_NAME="Ubuntu")):
            state = deploy.offline_install(dict(Dry=True, Bundle=None), None)
            self.assertEqual(state["Ubuntu"], "24.04")

    def test_media_rewrite(self):
        root = self.base
        (root/"images"/"r1").mkdir(parents=True)
        (root/".glx-hub.json").write_text(json.dumps(dict(App="jitsi", IP="192.0.2.1")))
        file = root/"docker-compose.yaml"
        file.write_text('    JVB_ADVERTISE_IPS: "192.0.2.1"\n    SECRET: 192.0.2.1\n')
        record = dict(Release="r1")
        recovery.recovery_ip(root, "192.0.2.2", record)
        self.assertIn("JVB_ADVERTISE_IPS: 192.0.2.2", file.read_text())
        self.assertIn("SECRET: 192.0.2.1", file.read_text())
        self.assertEqual(record["Compose"], deploy.digest(file.read_text()))
        self.assertEqual(file.read_text(), (root/"images"/"r1"/"compose.yaml").read_text())

    def test_uninstall_preserves_data_and_checks_revision(self):
        root = self.base
        (root/"images").mkdir()
        (root/"data").mkdir()
        (root/"data"/"keep").write_text("ok")
        file = root/"docker-compose.yaml"
        file.write_text("test")
        active = root/"images"/"active.json"
        record = dict(Release="r1", Compose=deploy.digest("test"), Env="", Routes=[{}])
        active.write_text(json.dumps(record))
        with patch.object(deploy, "compose") as compose, patch.object(deploy, "proxy_change") as proxy:
            compose.side_effect = deploy.Failure("busy")
            with self.assertRaises(deploy.Failure):
                deploy.uninstall_release(root, record, "")
            self.assertEqual(proxy.call_count, 2)
            self.assertTrue(active.exists())
            compose.side_effect = None
            deploy.uninstall_release(root, record, "")
            compose.assert_called_with(root, file, "down")
            self.assertFalse(active.exists())
            self.assertEqual((root/"data"/"keep").read_text(), "ok")
            self.assertTrue((root/"images"/"uninstalled.yaml").exists())

    @unittest.skipUnless(os.environ.get("GLX_TEST_RECOVERY") == "1", "needs Docker and preloaded Python")
    def test_cold_recovery(self):
        image = "python:3.12-slim-bookworm"
        identity = deploy.docker("image", "inspect", "-f", "{{.Id}}", image)
        roots = [self.base/"api", self.base/"worker"]
        req = dict(Action="server-backup", Roots=list(map(str,roots)), Domain="", Dry=True, Recovery=dict(Proxy=False))
        with contextlib.ExitStack() as cleanup, tempfile.TemporaryFile() as output:
            for root in roots:
                (root/"images"/"one").mkdir(parents=True)
                (root/"data").mkdir()
                (root/"data"/"file").write_text(root.name)
                (root/".env").write_text("PASSWORD=secret")
                file = root/"docker-compose.yaml"
                service = dict(image=image, volumes=["./data:/data"], network_mode="none",
                               command=["python","-c","import signal,time; signal.signal(signal.SIGTERM,lambda *_:exit());time.sleep(600)"])
                text = json.dumps(dict(services=dict(app=service)))
                file.write_text(text)
                (root/"images"/"one"/"compose.yaml").write_text(text)
                record = dict(Release="one", Health="passed", Compose=deploy.digest(text),
                              Env=deploy.stamp(root/".env"), Images=dict(app=identity), Checks=[], Routes=[])
                (root/"images"/"active.json").write_text(json.dumps(record))
                cleanup.callback(lambda r=root,f=file: deploy.compose(r,f,"down","-v","-t","1") if f.exists() else None)
                deploy.compose(root,file,*deploy.UP)
            req["Expected"] = recovery.server_recovery(req,None,self.base)["Revision"]
            req["Dry"] = False
            def emit(Data, TransferTotal):
                output.write(base64.b64decode(Data))
            with patch.object(operations,"emit",side_effect=emit):
                result = recovery.server_recovery(req,None,self.base)
            for root in roots:
                file = root/"docker-compose.yaml"
                deploy.verify(root,file,record["Images"],[])
                deploy.compose(root,file,"down","-v","-t","1")
                root.rename(self.base/("old-"+root.name))
            req.update(Action="server-restore", Recovery=dict(Size=output.tell(),Sum=result["Checksum"],Proxy=False,IP=""))
            output.seek(0)
            recovery.server_recovery(req,output,self.base)
            for root in roots:
                self.assertEqual((root/"data"/"file").read_text(),root.name)
                self.assertEqual((root/".env").read_text(),"PASSWORD=secret")
                self.assertEqual(snapshot.snapshot_active(root)["Env"],deploy.stamp(root/".env"))
                deploy.verify(root,root/"docker-compose.yaml",record["Images"],[])
