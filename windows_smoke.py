"""Test pqfs.exe in a private Windows console, optionally exchanging files with WSL."""

import ctypes as c
import os
import secrets
import shutil
import signal
import struct
import subprocess as sp
import sys
import tempfile
import time
from pathlib import Path

if not __debug__:
    raise RuntimeError("run with Python assertions enabled")
if sys.argv[1:] in (
    [],
    ["--wsl"],
    ["--mount"],
    ["--mount", "--wsl"],
    ["--stress"],
    ["--stress", "--wsl"],
):
    si = sp.STARTUPINFO()
    si.dwFlags = sp.STARTF_USESHOWWINDOW
    si.wShowWindow = 0
    r = sp.run(
        [sys.executable, __file__, "child", *sys.argv[1:]],
        check=False,
        creationflags=sp.CREATE_NEW_CONSOLE,
        startupinfo=si,
        stdout=sp.PIPE,
        stderr=sp.STDOUT,
    )
    sys.stdout.buffer.write(r.stdout)
    sys.exit(r.returncode)
k = c.windll.kernel32
if sys.argv[1:2] != ["child"] or k.GetConsoleProcessList((c.c_uint * 1)(), 1) != 1:
    raise RuntimeError("expected isolated test console")
k.CreateFileW.restype = c.c_void_p


def con(s):
    return c.c_void_p(k.CreateFileW(s, 0xC0000000, 3, None, 3, 0, None))


h = con("CONIN$")
o = con("CONOUT$")


def mode():
    m = c.c_uint()
    assert k.GetConsoleMode(h, c.byref(m))
    return m.value


def screen():
    b = c.create_unicode_buffer(4096)
    assert k.ReadConsoleOutputCharacterW(o, b, len(b), 0, c.byref(c.c_uint()))
    return b.value


def win(args, *answers, success=True, mounted=None):
    m = mode()
    # Reset only this private console so prompts cannot scroll out of view.
    assert k.FillConsoleOutputCharacterW(
        o, c.c_wchar(" "), 4096, 0, c.byref(c.c_uint())
    )
    assert k.SetConsoleCursorPosition(o, 0)
    cnt = 0
    with sp.Popen(
        [".\\pqfs.exe", *args], stdin=sp.DEVNULL, stdout=sp.PIPE, stderr=sp.PIPE
    ) as p:
        try:
            for ans in answers:
                cnt += 1
                end = time.time() + 10
                while screen().count(": ") < cnt:
                    if time.time() > end or p.poll() is not None:
                        raise RuntimeError("prompt failed " + args[0])
                    time.sleep(0.01)
                assert not mode() & 4
                # INPUT_RECORD with a KEY_EVENT_RECORD for each key press and release.
                data = b"".join(
                    struct.pack(
                        "<IIHHHHI", 1, down, 1, 13 if ch == "\r" else 0, 0, ord(ch), 0
                    )
                    for ch in ans + "\r"
                    for down in [1, 0]
                )
                assert k.WriteConsoleInputW(
                    h, data, len(data) // 20, c.byref(c.c_uint())
                )
            if mounted:
                mounted(p)
            stdout, stderr = p.communicate(timeout=15)
            assert mode() == m
            assert all(
                a not in screen() and a.encode() not in stdout + stderr for a in answers
            )
            assert (p.returncode == 0) == success, (args[0], p.returncode)
            return stdout, stderr
        finally:
            if p.poll() is None:
                p.kill()


def mount_test(box, password):
    before = box.read_bytes()
    mask = k.GetLogicalDrives()
    assert mask
    letter = next(i for i in range(4,26) if not mask & (1 << i))
    drive = chr(65 + letter) + ":"
    root = Path(drive + "/")

    def await_drive(proc):
        deadline = time.monotonic() + 15
        while not root.is_dir():
            if proc.poll() is not None or time.monotonic() > deadline:
                raise RuntimeError("drive did not appear")
            time.sleep(0.05)
        # The drive letter can become visible before the mount handshake.
        while drive.encode() + b" " not in sp.check_output(
            [".\\pqfs.exe", "status"], timeout=5
        ):
            if proc.poll() is not None or time.monotonic() > deadline:
                raise RuntimeError("mount did not reach readiness")
            time.sleep(0.05)
        assert proc.poll() is None
        fsname = c.create_unicode_buffer(64)
        assert k.GetVolumeInformationW(
            str(root), None, 0, None, None, None, fsname, len(fsname)
        )
        assert fsname.value.lower() == "fuse-pqfs"

    def check_mount(proc):
        await_drive(proc)
        result = sp.run(
            [".\\pqfs.exe", "passwd", box], check=False, capture_output=True, timeout=5
        )
        assert result.returncode and b"cannot lock container" in result.stderr
        # Both processes use this test's isolated console. Ignore Ctrl+C
        # here while WinFsp handles it in the foreground mount.
        signal.signal(signal.SIGINT, signal.SIG_IGN)
        assert k.GenerateConsoleCtrlEvent(0, 0)

    win(
        ["mount", "--foreground", "--read-only", box, drive],
        password,
        mounted=check_mount,
    )
    assert not root.exists()
    assert box.read_bytes() == before
    win(["check", box], password)
    original = secrets.token_bytes(300000)
    modified = original[:262142] + b"boundary" + original[262150:270000]
    saved = "saved-" + secrets.token_hex(6)

    def writable(proc):
        await_drive(proc)
        folder = root / "test-\u00e9"
        folder.mkdir()
        folder = folder.rename(root / secrets.token_hex(8))
        note = folder / "note"
        note.write_bytes(original)
        assert note.read_bytes() == original
        with note.open("r+b") as f:
            f.seek(262142)
            f.write(b"boundary")
            f.truncate(270000)
            f.flush()
            os.fsync(f.fileno())
        assert note.read_bytes() == modified
        copy = folder / "copy"
        shutil.copyfile(note, copy)
        assert copy.read_bytes() == modified
        note.write_bytes(b"old")
        copy.replace(note)
        assert note.read_bytes() == modified
        note.rename(root / saved)
        folder.rmdir()
        scratch = root / secrets.token_hex(8)
        scratch.write_bytes(b"temporary")
        with scratch.open("ab") as f:
            f.write(b"!")
        assert scratch.read_bytes() == b"temporary!"
        scratch.unlink()
        assert not scratch.exists()
        assert k.GenerateConsoleCtrlEvent(0, 0)

    win(["mount", "--foreground", box, drive], password, mounted=writable)
    assert not root.exists()
    win(["check", box], password)
    snapshot = box.read_bytes()

    def verify(proc):
        await_drive(proc)
        assert (root / saved).read_bytes() == modified
        assert [item.name for item in root.iterdir()] == [saved]
        assert k.GenerateConsoleCtrlEvent(0, 0)

    win(["mount", "--foreground", "--read-only", box, drive], password, mounted=verify)
    assert snapshot == box.read_bytes()

    # A completed flush must survive abrupt termination of this worker.
    def crash(proc):
        await_drive(proc)
        with (root / saved).open("r+b") as f:
            f.seek(0)
            f.write(b"done")
            f.flush()
            os.fsync(f.fileno())
            proc.kill()

    win(
        ["mount", "--foreground", "--no-auto-compact", box, drive],
        password,
        mounted=crash,
        success=False,
    )
    deadline = time.monotonic() + 10
    while root.exists():
        if time.monotonic() > deadline:
            raise RuntimeError("drive still present after crash")
        time.sleep(0.05)
    modified = b"done" + modified[4:]
    win(["mount", "--foreground", "--read-only", box, drive], password, mounted=verify)
    background_test(box, password, saved, modified, drive)
    print("Windows v5 foreground mount and crash recovery passed")


def background_test(box, password, saved, modified, drive):
    def command(*args, success=True):
        result = sp.run(
            [".\\pqfs.exe", *args], check=False, capture_output=True, timeout=10
        )
        assert (result.returncode == 0) == success, (args[0], result.returncode)
        return result.stdout if success else result.stderr

    def listed():
        return any(
            line.startswith(drive.encode() + b" ") and str(box).encode() in line
            for line in command("status").splitlines()
        )

    root = Path(drive + "/")
    damaged = box.with_suffix(".damaged")
    damaged.write_bytes(box.read_bytes()[:16384])  # intact v5 envelope, missing roots
    _, error = win(["mount", damaged, drive], password, success=False)
    assert b"mount failed" in error and not listed()
    assert not root.exists()
    command("unmount", drive, success=False)

    out, _ = win(["mount", box, drive], password)
    try:
        assert drive.encode() in out and listed()
        with (root / saved).open("rb") as f:
            assert f.read() == modified
            assert b"busy" in command("unmount", drive, success=False)
        assert b"cannot lock container" in command("mount", box, "auto", success=False)
        assert b"cannot lock container" in command("passwd", box, success=False)
        command("unmount", drive.lower())
        assert not listed() and not root.exists()
    finally:
        if listed():
            command("unmount", drive)

    for _ in range(3):
        win(["mount", "--read-only", box, drive], password)
        try:
            assert listed() and (root / saved).read_bytes() == modified
        finally:
            if listed():
                command("unmount", drive)
        assert not listed() and not root.exists()

    before = box.read_bytes()
    win(["mount", "--read-only", "--idle-timeout", "2s", box, drive], password)
    try:
        assert listed()
        with (root / saved).open("rb") as held:
            time.sleep(2.4)
            assert listed() and held.read() == modified
        time.sleep(1.3)
        assert (root / saved).read_bytes() == modified
        time.sleep(1.1)
        assert listed()
        deadline = time.monotonic() + 10
        while listed():
            if time.monotonic() > deadline:
                raise RuntimeError("idle timeout failed")
            time.sleep(0.2)
        assert not root.exists() and before == box.read_bytes()
    finally:
        if listed():
            command("unmount", drive)
    print("Windows background mounts, busy refusal and idle unmount passed")


def linux(args, *answers):
    sp.run(
        [
            "wsl",
            "-d",
            "Ubuntu",
            "--",
            "python3",
            "-B",
            "-c",
            "import sys,portable_smoke as s;s.interactive(sys.argv[1:],*sys.stdin.buffer.read().splitlines())",
            *map(str, args),
        ],
        input=b"\n".join(a.encode() for a in answers),
        creationflags=sp.CREATE_NO_WINDOW,
        check=True,
    )


with tempfile.TemporaryDirectory(dir=Path.cwd()) as d:
    root = Path(d).relative_to(Path.cwd())
    v = root / "vol.pqfs"
    a, b = ["\u00e9" + secrets.token_hex(10) for i in range(2)]
    if "--stress" in sys.argv:
        sys.dont_write_bytecode = True
        import windows_stress

        windows_stress.run(win, root, a, linux if "--wsl" in sys.argv else None)
        sys.exit(0)
    win(["init", v], a, a)
    win(["info", v], a)
    win(["passwd", v], a, a, b, success=False)
    win(["check", v], a)
    win(["passwd", v], a, b, b)
    win(["check", v], a, success=False)
    win(["check", v], b)
    print("Windows console passed")
    if "--mount" in sys.argv:
        mount_test(v, b)
    if "--wsl" not in sys.argv:
        sys.exit(0)
    linux(["check", v.as_posix()], b)
    linux(["compact", v.as_posix(), root.as_posix() + "/packed"], b)
    win(["check", root / "packed"], b)
    key = root / "id.key"
    win(["keygen", "--passphrase", key], a, a)
    for init in ["init", "init-log"]:
        box = root / init
        win([init, key, box], a)
        linux(["check", key.as_posix(), box.as_posix()], a)
        linux([init, key.as_posix(), box.as_posix() + "L"], a)
        win(["check", key, str(box) + "L"], a)
    print("cross platform passed")
