"""Live stress workload for windows_smoke.py --stress. Uses its private console."""

import ctypes as c
import os
import random
import shutil
import signal
import subprocess as sp
import time
from concurrent.futures import ThreadPoolExecutor
from contextlib import nullcontext, suppress
from pathlib import Path


def command(*args):
    return sp.check_output([".\\pqfs.exe", *args], timeout=20)


class Volume:
    def __init__(self, win, password, args, drive):
        self.win = win
        self.password = password
        self.args = args
        self.box = args[-1]
        self.drive = drive
        self.root = Path(drive + "/")

    def owns_drive(self, proc=None):
        for line in command("status").decode().splitlines():
            fields = line.split(None, 5)
            if (
                len(fields) == 6
                and fields[0] == self.drive
                and fields[5] == str(self.box.resolve())
            ):
                return proc is None or fields[3] == str(proc.pid)
        return False

    def wait_ready(self, proc):
        deadline = time.monotonic() + 20
        while not self.owns_drive(proc):
            if proc.poll() is not None or time.monotonic() > deadline:
                raise RuntimeError("foreground worker not ready")
            time.sleep(0.05)

    def exercise(self, work, *opts):
        def mounted(proc):
            self.wait_ready(proc)
            work(self.root)
            signal.signal(signal.SIGINT, signal.SIG_IGN)
            assert c.windll.kernel32.GenerateConsoleCtrlEvent(0, 0)

        self.win(
            ["mount", "--foreground", *opts, *self.args, self.drive],
            self.password,
            mounted=mounted,
        )
        assert not self.root.exists()


def verify(root, model):
    names = {p.relative_to(root).as_posix() for p in root.rglob("*") if p.is_file()}
    assert names == set(model), "unexpected directory contents"
    for name, data in model.items():
        assert (root / name).read_bytes() == data, "unexpected file contents"


def randomized(vol, rng, steps):
    model = {}

    def work(root):
        for folder in ["a", "b"]:
            (root / folder).mkdir()
        for i in range(steps):
            name = rng.choice("ab") + "/" + str(rng.randrange(16))
            path = root / name
            op = rng.randrange(6)
            if name not in model or op == 0:
                data = rng.randbytes(rng.randrange(1, 8193))
                path.write_bytes(data)
                model[name] = data
            elif op == 1:
                offset = rng.randrange(32768)
                data = rng.randbytes(rng.randrange(1, 2049))
                with path.open("r+b", buffering=0) as f:
                    f.seek(offset)
                    assert f.write(data) == len(data)
                old = model[name]
                model[name] = (
                    old[:offset].ljust(offset, b"\0") + data + old[offset + len(data) :]
                )
            elif op == 2:
                size = rng.randrange(32768)
                os.truncate(path, size)
                model[name] = model[name][:size].ljust(size, b"\0")
            elif op == 3:
                path.unlink()
                del model[name]
            else:
                dest = rng.choice("ab") + "/" + str(rng.randrange(16))
                if dest != name:
                    if op == 4:
                        path.replace(root / dest)
                        model[dest] = model.pop(name)
                    else:
                        shutil.copyfile(path, root / dest)
                        model[dest] = model[name]
            if (i + 1) % 100 == 0:
                verify(root, model)
        verify(root, model)

    vol.exercise(work)
    vol.exercise(lambda root: verify(root, model), "--read-only")
    return model


def sharing(vol, model, rng):
    def work(root):
        shared = root / "shared"
        shared.write_bytes(bytes(65536))
        blocks = [rng.randbytes(4096) for _ in range(16)]

        def update(i):
            with shared.open("r+b", buffering=0) as f:
                f.seek(i * 4096)
                assert f.write(blocks[i]) == 4096

        with ThreadPoolExecutor(max_workers=4) as pool:
            list(pool.map(update, range(len(blocks))))
        model["shared"] = b"".join(blocks)
        # Deny sharing and verify that a conflicting deletion fails safely.
        kernel = c.windll.kernel32
        kernel.CreateFileW.restype = c.c_void_p
        handle = kernel.CreateFileW(str(shared), 0x80000000, 0, None, 3, 0, None)
        assert handle != c.c_void_p(-1).value
        try:
            try:
                shared.unlink()
            except PermissionError:
                pass
            else:
                raise AssertionError("deleted a file open without sharing")
        finally:
            kernel.CloseHandle(c.c_void_p(handle))
        assert shared.read_bytes() == model["shared"]
        name = "/".join(["deep"] * 12 + ["result"])
        target = root / name
        target.parent.mkdir(parents=True)
        model[name] = rng.randbytes(4000)
        target.write_bytes(model[name])
        verify(root, model)

    vol.exercise(work)


def crashes(vol, model, rng, rounds, version):
    packed = version == 2
    def work(root):
        model["record"] = rng.randbytes(4096)
        (root / "record").write_bytes(model["record"])
        size = 4 << 20 if packed else (33 << 20) + 123
        model["padding"] = bytes(size)
        with (root / "padding").open("wb") as f:
            # Exercise a single native extension without the CRT zeroing
            # the file through thousands of tiny encrypted commits.
            f.seek(size - 1)
            f.write(b"\0")

    vol.exercise(work)
    for _ in range(rounds):
        new = rng.randbytes(4096)
        ack = False

        def interrupt(proc, new=new):
            nonlocal ack
            vol.wait_ready(proc)
            deadline = time.monotonic() + 15
            record = (vol.root / "record").open("r+b", buffering=0)
            try:
                assert record.write(model["record"]) == 4096
                record.seek(0)
                stale = set(vol.box.parent.glob(".pqfs-*"))
                with (
                    (
                        nullcontext() if packed else vol.box.open("rb", buffering=0)
                    ) as source,
                    ThreadPoolExecutor(1) as pool,
                ):
                    previous = 0 if packed else source.seek(0, 2)
                    if version == 5:
                        # A transaction can reuse allocated slots without growing.
                        source.seek(16384)
                        roots = source.read(32768)
                    pending = pool.submit(record.write, new)
                    while not pending.done() and time.monotonic() < deadline:
                        if packed:
                            if not set(vol.box.parent.glob(".pqfs-*")) - stale:
                                continue
                        elif version == 5:
                            source.seek(16384)
                            if source.read(32768) == roots:
                                continue
                        elif source.seek(0, 2) <= previous:
                            continue
                        proc.kill()
                        break
                    else:
                        raise RuntimeError("missed active write")
                    try:
                        assert pending.result(timeout=10) == 4096
                        ack = True
                    except OSError:
                        pass
            finally:
                with suppress(OSError):
                    record.close()

        vol.win(
            ["mount", "--foreground", "--no-auto-compact", *vol.args, vol.drive],
            vol.password,
            mounted=interrupt,
            success=False,
        )
        deadline = time.monotonic() + 10
        while vol.root.exists():
            if time.monotonic() > deadline:
                raise RuntimeError("stale drive")
            time.sleep(0.05)

        def recovered(root, new=new, ack=ack):
            if ack or (root / "record").read_bytes() == new:
                model["record"] = new
            verify(root, model)

        if version == 5:
            # A hot SQLite rollback journal requires writable recovery.
            vol.exercise(recovered)
        vol.exercise(recovered, "--read-only")


def run(win, root, password, linux=None):
    mask = c.windll.kernel32.GetLogicalDrives()
    assert mask
    drive = next(chr(65 + i) + ":" for i in range(4, 26) if not mask & (1 << i))
    key = root / "stress.key"
    win(["keygen", "--passphrase", key], password, password)
    for version in (2, 3, 4, 5):
        rng = random.Random(42)
        box = root / f"stress{version}.pqfs"
        args = [box] if version >= 4 else [key, box]
        win(
            ["init-log" if version == 3 else "init", *(["--v4"] if version == 4 else []), *args],
            *([password] * (2 if version >= 4 else 1)),
        )
        vol = Volume(win, password, args, drive)
        model = randomized(vol, rng, 300)
        sharing(vol, model, rng)
        crashes(vol, model, rng, 3, version)
        win(["check", *args], password)
        if linux:
            linux(["check", *[p.as_posix() for p in args]], password)
        print(f"v{version} stress passed", flush=True)
