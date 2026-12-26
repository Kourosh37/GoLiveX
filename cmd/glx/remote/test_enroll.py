import os
import tempfile
import unittest
from pathlib import Path

from enroll import enroll


class EnrollTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.home = Path(tmp.name)
        self.key = b"ssh-ed25519 " + b"A" * 68 + b" golivex"
        self.path = self.home / ".ssh/authorized_keys"

    def test_append_and_reuse(self):
        self.assertEqual(enroll(self.home, self.key), "GLX_KEY_ADDED")
        self.assertEqual(self.path.stat().st_mode & 0o777, 0o600)
        self.assertEqual(self.path.parent.stat().st_mode & 0o777, 0o700)
        self.path.write_bytes(b"existing")
        enroll(self.home, self.key)
        self.assertEqual(self.path.read_bytes(), b"existing\n" + self.key + b"\n")
        restricted = b"restrict " + self.key
        self.path.write_bytes(restricted)
        self.assertEqual(enroll(self.home, self.key), "GLX_KEY_EXISTS")
        self.assertEqual(self.path.read_bytes(), restricted)

    def test_refuse_unsafe_files(self):
        with self.assertRaises(ValueError):
            enroll(self.home, b"invalid")
        self.path.parent.mkdir(mode=0o700)
        target = self.home / "other"
        target.write_bytes(b"existing")
        self.path.symlink_to(target)
        with self.assertRaises(OSError):
            enroll(self.home, self.key)
        self.path.unlink()
        os.link(target, self.path)
        with self.assertRaises(ValueError):
            enroll(self.home, self.key)
        self.assertEqual(target.read_bytes(), b"existing")
