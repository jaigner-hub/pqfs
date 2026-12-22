"""Test pqfs.exe in a private Windows console, optionally exchanging files with WSL."""

import ctypes as c
import secrets
import signal
import struct
import subprocess as sp
import sys
import tempfile
import time
from pathlib import Path

if not __debug__:
    raise RuntimeError("run with Python assertions enabled")
if sys.argv[1:] in ([], ["--wsl"], ["--mount"]):
    si = sp.STARTUPINFO()
    si.dwFlags = sp.STARTF_USESHOWWINDOW
    si.wShowWindow = 0
    r = sp.run(
        [sys.executable, __file__, "child", *sys.argv[1:]],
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
            assert (p.returncode == 0) == success, args[0]
        finally:
            if p.poll() is None:
                p.kill()


def mount_test(box, password):
    before = box.read_bytes()
    mask = k.GetLogicalDrives()
    assert mask
    letter = next(i for i in range(25, 2, -1) if not mask & (1 << i))
    drive = chr(65 + letter) + ":"
    root = Path(drive + "/")

    def check_mount(proc):
        deadline = time.monotonic() + 15
        while not root.is_dir():
            if proc.poll() is not None or time.monotonic() > deadline:
                raise RuntimeError("drive did not appear")
            time.sleep(0.05)
        assert proc.poll() is None
        result = sp.run([".\\pqfs.exe", "passwd", box], capture_output=True, timeout=5)
        assert result.returncode and b"cannot lock container" in result.stderr
        # Both processes use this test's isolated console. Ignore Ctrl+C
        # here while WinFsp handles it in the foreground mount.
        signal.signal(signal.SIGINT, signal.SIG_IGN)
        assert k.GenerateConsoleCtrlEvent(0, 0)

    win(["mount", "--read-only", box, drive], password, mounted=check_mount)
    assert not root.exists()
    assert box.read_bytes() == before
    win(["check", box], password)
    print("Windows v4 foreground mount passed")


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
    a, b = ["Ã©" + secrets.token_hex(10) for i in range(2)]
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
