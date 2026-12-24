"""Exercise v5 prompts and real mounts on Linux using disposable data."""
import os
import pty
import secrets
import select
import shutil
import subprocess
import tempfile
import termios
from pathlib import Path


def interactive(args, *answers, success=True):
    # Drive /dev/tty directly. Never put a test passphrase in argv or logs.
    pid, fd = pty.fork()
    if pid == 0:
        os.execv("./pqfs", ["./pqfs", *map(str, args)])
    try:
        output = b""
        for answer in answers:
            prompt = b""
            while not prompt.endswith(b": "):
                if not select.select([fd], [], [], 15)[0]:
                    raise RuntimeError("missing passphrase prompt")
                prompt += os.read(fd, 4096)
            output += prompt
            if termios.tcgetattr(fd)[3] & termios.ECHO:
                raise RuntimeError("passphrase echo enabled")
            os.write(fd, answer + b"\n")
        while True:
            if not select.select([fd], [], [], 30)[0]:
                raise RuntimeError("command timeout")
            try:
                chunk = os.read(fd, 4096)
            except OSError:
                break  # Linux PTY slave closed.
            if not chunk:
                break
            output += chunk
        if any(answer in output for answer in answers):
            raise RuntimeError("passphrase appeared in output")
        if not termios.tcgetattr(fd)[3] & termios.ECHO:
            raise RuntimeError("terminal echo not restored")
    finally:
        os.close(fd)
        _, status = os.waitpid(pid, 0)
    if (status == 0) != success:
        raise RuntimeError(f"unexpected status for {args[0]}")
    return output


def run(*args):
    subprocess.run(["./pqfs", *args], timeout=15, check=True)


def test(root):
    box, packed, mnt = root / "vault.pqfs", root / "packed.pqfs", root / "mnt"
    mnt.mkdir()
    first, second = (secrets.token_hex().encode() for _ in range(2))
    interactive(["init", box], first, first)
    if set(root.iterdir()) != {box, mnt} or box.stat().st_mode & 0o077:
        raise RuntimeError("expected only a private container")
    interactive(["mount", box, mnt], second, success=False)
    interactive(["mount", box, mnt], first)
    data = secrets.token_bytes(300000)
    try:
        interactive(["passwd", box], success=False)
        (mnt / "note").write_bytes(data)
        padding = mnt / "padding"
        padding.touch()
        capacity = box.stat().st_size
        os.truncate(padding, 64 << 20)
        padding.unlink()
        if box.stat().st_size > capacity + (1 << 20) or (mnt / "note").read_bytes() != data:
            raise RuntimeError("sparse file or data verification failed")
    finally:
        run("unmount", mnt)
    interactive(["passwd", box], first, second, second)
    interactive(["check", box], first, success=False)
    interactive(["check", box], second)
    if b"Format: v5" not in interactive(["info", box], second):
        raise RuntimeError("wrong format")
    interactive(["compact", box, packed], second)
    copy = root / "copy"
    copy.mkdir()
    moved = copy / "moved.pqfs"
    shutil.copy(packed, moved)
    interactive(["mount", "--read-only", moved, mnt], second)
    try:
        if (mnt / "note").read_bytes() != data:
            raise RuntimeError("portable copy failed")
    finally:
        run("unmount", mnt)

    key, source = root / "separate.key", root / "source.pqfs"
    run("keygen", key)
    run("init-log", key, source)
    run("mount", key, source, mnt)
    try:
        (mnt / "note").write_bytes(data)
    finally:
        run("unmount", mnt)
    dest = root / "converted.pqfs"
    interactive(["migrate", "--embed", key, source, dest], first, first)
    run("check", key, source)
    interactive(["check", dest], first)


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as directory:
        test(Path(directory))
    print("Portable container smoke test passed")
