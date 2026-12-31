import hashlib
import json
import os
import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import patch

import deploy
import host


class CleanupTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        base = Path(tmp.name)
        self.root = base/"opt"/"app"
        self.other = base/"opt"/"other"
        self.cache = base/"chunks"
        for folder in (self.root/"images", self.other/"images", self.cache):
            folder.mkdir(parents=True)
        for mod, name, value in [(host, "trusted", lambda *a, **k: None),
                                 (deploy, "trusted", lambda *a, **k: None),
                                 (deploy, "CHUNKS", self.cache)]:
            mock = patch.object(mod, name, value)
            mock.start()
            self.addCleanup(mock.stop)
        self.old, self.prev, self.live, self.shared = ["sha256:" + c*64 for c in "abcd"]
        self.images = self.root/"images"
        for name, image in [("old", self.old), ("prev", self.prev), ("live", self.live)]:
            folder = self.images/name
            folder.mkdir()
            record = dict(Release=name, Health="passed", Images={"app": image})
            if name == "old":
                record["Images"]["db"] = self.shared
            if name == "live":
                record["Previous"] = "prev"
                (self.images/"active.json").write_text(json.dumps(record))
            (folder/"release.json").write_text(json.dumps(record))
        (self.other/"images"/"pending.json").write_text(json.dumps(dict(Images={"db": self.shared})))
        self.common = self.part(b"common")
        self.unique = self.part(b"old")
        deploy.remember_transfer(self.root, dict(ID=self.old, Chunks=[self.unique, self.common]))
        deploy.remember_transfer(self.root, dict(ID=self.live, Chunks=[self.common]))

    def part(self, data):
        name = hashlib.sha256(data).hexdigest()
        (self.cache/name).write_bytes(data)
        return dict(Sum=name, Size=len(data), Bytes=len(data))

    def test_shared_and_aged_chunks_and_rollback(self):
        old = time.time() - 10*86400
        orphan = self.part(b"orphan")
        for part in (self.common, orphan):
            os.utime(deploy.chunk_path(part), (old, old))
        (self.images/"migrations.json").write_text("{}")
        with patch.object(deploy, "docker", return_value=self.old) as docker:
            deploy.cleanup_verified(self.root)
            deploy.cleanup_verified(self.root)
            self.assertEqual([c.args for c in docker.call_args_list],
                             [("image", "inspect", "-f", "{{.Id}}", deploy.runtime_tag(self.old)),
                              ("image", "rm", deploy.runtime_tag(self.old))])
        self.assertEqual(deploy.chunk_data(self.common), b"common")
        self.assertIsNone(deploy.chunk_data(self.unique))
        self.assertIsNone(deploy.chunk_data(orphan))
        self.assertEqual({p.name for p in self.images.iterdir()},
                         {"active.json", "live", "prev", "migrations.json"})

    def test_in_flight_and_busy_docker(self):
        deploy.remember_transfer(self.other, dict(ID=self.old, Chunks=[self.unique]))
        with patch.object(deploy, "docker") as docker:
            deploy.cleanup_verified(self.root)
            docker.assert_not_called()
            self.assertEqual(deploy.chunk_data(self.unique), b"old")
            for lease in (self.cache/".refs").glob("lease-*"):
                os.utime(lease, (1, 1))
            docker.side_effect = [self.old, ""]
            deploy.cleanup_verified(self.root)
            self.assertTrue((self.images/"old").exists())

    def test_pending_unknown_files_and_invalid_cache(self):
        pending = self.images/"pending.json"
        pending.write_text("{}")
        with patch.object(deploy, "docker") as docker:
            deploy.cleanup_verified(self.root)
            self.assertTrue((self.images/"old").exists())
            pending.unlink()
            extra = self.images/"old"/"user.txt"
            extra.write_text("keep")
            deploy.cleanup_verified(self.root)
            self.assertEqual(extra.read_text(), "keep")
            extra.unlink()
            (self.cache/".refs"/self.live[7:]).write_text("broken")
            deploy.cleanup_verified(self.root)
            docker.assert_not_called()
            self.assertTrue((self.images/"old").exists())
            self.assertEqual(deploy.chunk_data(self.unique), b"old")
