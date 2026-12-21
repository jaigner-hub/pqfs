"""Live Linux FUSE stress tests. Run after building ./pqfs."""
import argparse
import errno
import os
import random
import signal
import subprocess
import tempfile
import time
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
from pathlib import Path


def run(*args):
    subprocess.run(args, check=True, timeout=15)


class Volume:
    def __init__(self, root, incremental=False):
        self.incremental = incremental
        self.root = root
        self.mnt = root / "mnt"
        self.mnt.mkdir()
        self.key = root / "test.key"
        self.box = root / "box.pqfs"
        run("./pqfs", "keygen", self.key)
        run("./pqfs", "init-log" if incremental else "init", self.key, self.box)

    @contextmanager
    def mount(self, crash=False):
        proc = subprocess.Popen(["./pqfs", "mount", "--foreground", self.key, self.box, self.mnt])
        try:
            deadline = time.monotonic() + 10
            while not self.mnt.is_mount():
                if proc.poll() is not None or time.monotonic() > deadline:
                    raise RuntimeError("mount failed or timed out")
                time.sleep(0.01)
            try:
                yield proc
            finally:
                # A disconnected FUSE mount cannot be stat'ed after SIGKILL.
                run("fusermount3", "-u", self.mnt)
            expected = -signal.SIGKILL if crash else 0
            if proc.wait(timeout=10) != expected:
                raise RuntimeError(f"unexpected daemon status {proc.returncode}")
        finally:
            if proc.poll() is None:
                proc.kill()
                proc.wait()
        run("./pqfs", "check", self.key, self.box)


def verify(mnt, model):
    if {p.name for p in mnt.iterdir()} != {"a", "b"}:
        raise RuntimeError("unexpected root entries")
    actual = {p for d in ("a", "b") for p in (mnt / d).iterdir()}
    if actual != model.keys():
        raise RuntimeError("directory listing mismatch")
    for path, data in model.items():
        if path.read_bytes() != data:
            raise RuntimeError(f"contents mismatch at {path.name}")


def randomized(vol, rng, steps):
    model = {}
    names = [vol.mnt / d / str(i) for d in ("a", "b") for i in range(32)]
    with vol.mount():
        for d in ("a", "b"):
            (vol.mnt / d).mkdir()
        for i in range(steps):
            path = rng.choice(names)
            if path not in model:
                data = rng.randbytes(rng.randrange(4097))
                path.write_bytes(data)
                model[path] = data
            else:
                old = model[path]
                op = rng.choice(("write", "rename", "truncate", "delete"))
                if op == "write":
                    off = rng.randrange(8192)
                    data = rng.randbytes(rng.randint(1, 1024))
                    with path.open("r+b", buffering=0) as f:
                        if os.pwrite(f.fileno(), data, off) != len(data):
                            raise RuntimeError("short write")
                    model[path] = old[:off].ljust(off, b"\0") + data + old[off+len(data):]
                elif op == "rename":
                    dest = rng.choice(names)
                    path.replace(dest)
                    model[dest] = model.pop(path)
                elif op == "truncate":
                    size = rng.randrange(8192)
                    os.truncate(path, size)
                    model[path] = old[:size].ljust(size, b"\0")
                else:
                    path.unlink()
                    del model[path]
            if i % 100 == 99:
                verify(vol.mnt, model)
        verify(vol.mnt, model)
    with vol.mount():
        verify(vol.mnt, model)
    return model


@contextmanager
def interrupted_file(path):
    f = path.open("r+b", buffering=0)
    try:
        yield f
    finally:
        try:
            f.close()
        except OSError as exc:
            # The killed FUSE worker may abort a pending close request.
            if exc.errno not in (errno.ENOTCONN, errno.ECONNABORTED):
                raise


def partial_snapshot(root, stale):
    for tmp in set(root.glob(".pqfs-*")) - stale:
        try:
            if tmp.stat().st_size >= 65536:
                return True
        except FileNotFoundError:
            pass  # Rename won the race.
    return False


def crashes(vol, rng, rounds, model):
    # A sparse extension makes the encrypted write long enough to observe.
    pad = vol.mnt / "a/padding"
    note = vol.mnt / "b/record"
    with vol.mount():
        pad.touch()
        os.truncate(pad, 4 << 20)
        model[pad] = bytes(4 << 20)
        model[note] = rng.randbytes(4096)
        note.write_bytes(model[note])
    for i in range(rounds):
        new = rng.randbytes(4096)
        stale = set(vol.root.glob(".pqfs-*"))
        with vol.mount(crash=True) as proc, interrupted_file(note) as f:
            if vol.incremental:
                # Reclaim any abandoned tail before measuring append growth.
                if os.pwrite(f.fileno(), model[note], 0) != len(model[note]):
                    raise RuntimeError("short baseline write")
            previous = vol.box.stat().st_size
            with ThreadPoolExecutor(max_workers=1) as pool:
                # One aligned request. Kill after ciphertext starts reaching disk.
                write = pool.submit(os.pwrite, f.fileno(), new, 0)
                deadline = time.monotonic() + 10
                while not (vol.box.stat().st_size > previous if vol.incremental else partial_snapshot(vol.root, stale)):
                    if write.done() or time.monotonic() > deadline:
                        proc.kill()
                        raise RuntimeError(f"missed active write in round {i + 1}")
                    if not vol.incremental:
                        time.sleep(0.0005)
                proc.kill()
                try:
                    if write.result(timeout=5) != len(new):
                        raise RuntimeError("short write")
                    model[note] = new
                except OSError as exc:
                    if exc.errno not in (errno.EIO, errno.ENOTCONN, errno.ECONNABORTED):
                        raise
        with vol.mount():
            # An unacknowledged write may have committed before the kill.
            if note.read_bytes() == new:
                model[note] = new
            verify(vol.mnt, model)
        for tmp in set(vol.root.glob(".pqfs-*")) - stale:
            tmp.unlink()


def disk_full(root, incremental):
    # Only mount inside the child namespace. Never fill a shared filesystem.
    run("mount", "-t", "tmpfs", "-o", "size=1M", "tmpfs", root)
    try:
        vol = Volume(root, incremental)
        note = vol.mnt / "note"
        with vol.mount():
            note.write_bytes(b"original")
            try:
                os.truncate(note, 1 << 20)
            except OSError as exc:
                if exc.errno != errno.ENOSPC:
                    raise
            else:
                raise RuntimeError("expected ENOSPC")
            if note.read_bytes() != b"original" or list(root.glob(".pqfs-*")):
                raise RuntimeError("failed rollback or temporary file cleanup")
        with vol.mount():
            if note.read_bytes() != b"original":
                raise RuntimeError("disk-full recovery failed")
            note.write_bytes(b"recovered")
        with vol.mount():
            if note.read_bytes() != b"recovered":
                raise RuntimeError("subsequent write failed")
    finally:
        run("umount", root)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--seed", type=int, default=42)
    parser.add_argument("--steps", type=int, default=1000)
    parser.add_argument("--crashes", type=int, default=10)
    parser.add_argument("--incremental", action="store_true")
    parser.add_argument("--disk-full", action="store_true")
    args = parser.parse_args()
    with tempfile.TemporaryDirectory() as directory:
        root = Path(directory)
        if args.disk_full:
            disk_full(root, args.incremental)
        else:
            print(f"seed={args.seed} steps={args.steps} crashes={args.crashes}", flush=True)
            rng = random.Random(args.seed)
            vol = Volume(root, args.incremental)
            model = randomized(vol, rng, args.steps)
            if args.crashes:
                crashes(vol, rng, args.crashes, model)
    print("Stress test passed")
