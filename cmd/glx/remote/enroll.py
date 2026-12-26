"""Install a single public key as the logged-in user. No sudo or shell input."""
import fcntl
import os
import re
import stat
import sys
from pathlib import Path


def enroll(home, key):
    if not re.fullmatch(rb"ssh-ed25519 [A-Za-z0-9+/]{68} golivex", key):
        raise ValueError("Invalid public key")
    directory = home / ".ssh"
    directory.mkdir(mode=0o700, exist_ok=True)
    fd = os.open(directory, os.O_DIRECTORY | os.O_NOFOLLOW | os.O_RDONLY)
    try:
        info = os.fstat(fd)
        if info.st_uid != os.geteuid() or info.st_mode & 0o022:
            raise ValueError("Check .ssh ownership and permissions")
        flags = os.O_RDWR | os.O_NOFOLLOW | os.O_APPEND | os.O_CREAT | os.O_NONBLOCK
        file = os.open("authorized_keys", flags, 0o600, dir_fd=fd)
        with os.fdopen(file, "a+b") as keys:
            fcntl.flock(file, fcntl.LOCK_EX | fcntl.LOCK_NB)
            info = os.fstat(file)
            if (not stat.S_ISREG(info.st_mode) or info.st_nlink != 1
                    or info.st_uid != os.geteuid() or info.st_mode & 0o022
                    or info.st_size > 4 * 1024 * 1024):
                raise ValueError("Check authorized_keys ownership, type, size and permissions")
            keys.seek(0)
            old = keys.read()
            blob = key.split()[1]
            for line in old.splitlines():
                if not line.lstrip().startswith(b"#") and blob in line.split():
                    return "GLX_KEY_EXISTS"
            separator = b"\n" if old and not old.endswith(b"\n") else b""
            keys.write(separator + key + b"\n")
            keys.flush()
            os.fsync(file)
            return "GLX_KEY_ADDED"
    finally:
        os.close(fd)


if __name__ == "__main__":
    try:
        print(enroll(Path.home(), sys.stdin.buffer.readline(256).strip()))
    except (OSError, ValueError):
        sys.exit("Cannot safely add key. Check ~/.ssh and authorized_keys ownership, permissions and links.")
