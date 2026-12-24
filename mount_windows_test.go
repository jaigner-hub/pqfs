//go:build windows && amd64 && !cgo

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/winfsp/cgofuse/fuse"
	"golang.org/x/sys/windows"
)

func TestOfflineWithoutWinFsp(t *testing.T) {
	// Run in a fresh process even when a live mount test ran first.
	if os.Getenv("PQFS_OFFLINE_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestOfflineWithoutWinFsp$")
		cmd.Env = append(os.Environ(), "PQFS_OFFLINE_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
		return
	}
	chunkFile(t)
	name, _ := windows.UTF16PtrFromString("winfsp-x64.dll")
	var h windows.Handle
	if err := windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, name, &h); err != windows.ERROR_MOD_NOT_FOUND {
		t.Fatal("expected WinFsp to remain unloaded", err)
	}
}

func TestWinFspVersions(t *testing.T) {
	for _, version := range []uint32{0, 0x10009, 0x20001, 0x30000} {
		if supportedWinFsp(version) {
			t.Fatal("accepted incompatible version", version)
		}
	}
	if !supportedWinFsp(0x20002) {
		t.Fatal("rejected WinFsp 2.2")
	}
}

func TestDriveSelection(t *testing.T) {
	for _, s := range []string{"C:", "P", "P:/", "1:", ""} {
		if _, err := selectDrive(s, 4); err == nil {
			t.Fatal("accepted", s)
		}
	}
	if d, err := selectDrive("auto", 1<<25); err != nil || d != "Y:" {
		t.Fatal(d, err)
	}
	if _, err := selectDrive("auto", ^uint32(0)); err == nil {
		t.Fatal("expected full drive mask")
	}
}

func TestWindowsView(t *testing.T) {
	n, _ := chunkFile(t)
	fs, err := newWindowsView(n.v, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if rc, _ := fs.Open("/note", fuse.O_RDWR); rc != -fuse.EROFS || fs.Write("/note", nil, 0, 0) != -fuse.EROFS {
		t.Fatal("write permitted")
	}
	if fs.lookup("/../note") != nil || fs.lookup("/note") == nil {
		t.Fatal("path lookup")
	}
	for _, name := range []string{"NOTE", "a:b", "CON", "invalid.", "a\\b"} {
		root := n.v.tree.Root
		root.Children[name] = &entry{}
		if _, err = newWindowsView(n.v, true, false); err == nil {
			t.Fatal("accepted incompatible name")
		}
		delete(root.Children, name)
	}
}

func TestLiveWindowsView(t *testing.T) {
	if os.Getenv("PQFS_TEST_WINFSP") != "1" {
		t.Skip("requires WinFsp and a free drive letter")
	}
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		t.Fatal(err)
	}
	drive, err := selectDrive("auto", mask)
	if err != nil {
		t.Fatal(err)
	}
	if err = prepareWinFsp(drive); err != nil {
		t.Fatal(err)
	}
	n, id := chunkFile(t)
	want := bytes.Repeat([]byte("chunked"), chunkSize/6)
	if _, errno := n.write(want, 0); errno != 0 {
		t.Fatal(errno)
	}
	n = reopen(t, n.v.path, id)
	fs, err := newWindowsView(n.v, true, false)
	if err != nil {
		t.Fatal(err)
	}
	before := readBox(t, n.v.path)
	fs.initialized = make(chan struct{})
	host := fuse.NewFileSystemHost(fs)
	done := make(chan bool, 1)
	go func() { done <- host.Mount(drive, fs.options) }()
	root := drive + "\\"
	deadline := time.Now().Add(10 * time.Second)
	for {
		select {
		case <-done:
			t.Fatal("mount failed")
		case <-time.After(100 * time.Millisecond):
		}
		if _, err = os.Stat(root); err == nil {
			break
		}
		if time.Now().After(deadline) {
			host.Unmount()
			t.Fatal(err)
		}
	}
	defer func() {
		if !host.Unmount() {
			t.Fatal("unmount failed")
		}
		select {
		case ok := <-done:
			if !ok {
				t.Fatal("mount exited with error")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("unmount timeout")
		}
		if !bytes.Equal(before, readBox(t, n.v.path)) {
			t.Fatal("container changed")
		}
	}()
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 || entries[0].Name() != "note" {
		t.Fatal("readdir failed", err, len(entries))
	}
	data, err := os.ReadFile(root + "note")
	if err != nil || !bytes.Equal(data, want) {
		t.Fatal("read failed", err)
	}
	device, err := driveDevice(drive)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("MappedFileCleanup", func(t *testing.T) {
		file, err := os.Open(root + "note")
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		section, err := windows.CreateFileMapping(windows.Handle(file.Fd()), nil, windows.PAGE_READONLY, 0, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(section)
		view, err := windows.MapViewOfFile(section, windows.FILE_MAP_READ, 0, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer windows.UnmapViewOfFile(view)
		// Fault in a page as a preview handler would.
		var b [1]byte
		if err := windows.ReadProcessMemory(windows.CurrentProcess(), view, &b[0], 1, nil); err != nil || b[0] != want[0] {
			t.Fatal("mapped read", err)
		}
		if err = file.Close(); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			fs.v.Lock()
			pending := false
			for _, h := range fs.handles {
				if h.e == n.e && h.cleaned {
					pending = true
				}
			}
			fs.v.Unlock()
			if pending {
				fs.retryCleanup(device, os.Getpid())
				time.Sleep(100 * time.Millisecond)
				if _, err := fs.reserveDetach(0, os.Getpid()); err == nil {
					t.Fatal("detached with active mapping")
				}
				return
			}
		}
		t.Fatal("no cleanup callback before mapped file release")
	})
	// Stand in for the shell with the test process as the known opener.
	for i := 0; i < 20; i++ {
		fs.v.Lock()
		pending := false
		for _, h := range fs.handles {
			if h.e == n.e {
				pending = true
			}
		}
		fs.v.Unlock()
		if !pending {
			break
		}
		if i == 19 {
			t.Fatal("mapped file never released")
		}
		fs.retryCleanup(device, os.Getpid())
		time.Sleep(100 * time.Millisecond)
	}
	f, err := os.OpenFile(root+"note", os.O_WRONLY, 0)
	if err == nil {
		f.Close()
		t.Fatal("write access granted")
	}
	if err = os.Mkdir(root+"new", 0700); err == nil {
		t.Fatal("created directory")
	}
}

func TestWindowsReplacementHandles(t *testing.T) {
	n, id := chunkFile(t)
	fs, err := newWindowsView(n.v, false, false)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Destroy()
	rc, old := fs.Open("/note", fuse.O_RDWR)
	if rc != 0 {
		t.Fatal(rc)
	}
	rc, fresh := fs.Create("/new", fuse.O_RDWR, 0600)
	if rc != 0 || fs.Write("/new", []byte("new"), 0, fresh) != 3 {
		t.Fatal("create/write failed", rc)
	}
	if fs.Rename("/new", "/note") != 0 {
		t.Fatal("rename failed")
	}
	if fs.Write("/note", []byte("X"), 0, old) != 1 {
		t.Fatal("detached write")
	}
	buf := make([]byte, 8)
	if fs.Read("/note", buf, 0, old) != 8 || string(buf) != "Xriginal" {
		t.Fatal("lost old handle")
	}
	if fs.Write("/new", []byte("!"), 3, fresh) != 1 {
		t.Fatal("renamed handle")
	}
	checkChunks(t, reopen(t, n.v.path, id), []byte("new!"))
	if fs.Unlink("/note") != 0 || fs.Read("/note", buf, 0, fresh) != 4 || string(buf[:4]) != "new!" {
		t.Fatal("unlinked handle")
	}
	fs.Release("/note", old)
	fs.Release("/new", fresh)
	if n.e.pinned != nil || len(fs.handles) != 0 || fs.Read("/note", buf, 0, fresh) != -fuse.EBADF {
		t.Fatal("released handle")
	}
	v, err := load(n.v.path, id)
	if err != nil || len(v.tree.Root.Children) != 0 {
		t.Fatal("unlink was not persisted", err)
	}
}

func TestWindowsMutationFailures(t *testing.T) {
	n, id := logNode(t)
	fs, err := newWindowsView(n.v, false, false)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Destroy()
	if !fs.v.autoCompact {
		t.Fatal("compaction disabled")
	}
	rc, h := fs.Open("/note", fuse.O_RDWR)
	if rc != 0 {
		t.Fatal(rc)
	}
	if fs.Mkdir("/NOTE", 0700) != -fuse.EEXIST || fs.Rename("/note", "/NUL") != -fuse.EINVAL {
		t.Fatal("unsafe name")
	}
	if fs.Mkdir("/folder", 0700) != 0 || fs.Rename("/folder", "/folder/nested") != -fuse.EINVAL {
		t.Fatal("directory cycle")
	}
	path := n.v.path
	n.v.path = path + ".missing"
	if fs.Write("/note", []byte("edit"), 0, h) != -fuse.EIO || fs.Rename("/note", "/folder/note") != -fuse.EIO || fs.Unlink("/note") != -fuse.EIO {
		t.Fatal("ignored publication failure")
	}
	n.v.path = path
	if fs.lookup("/note") != n.e || fs.lookup("/folder/note") != nil {
		t.Fatal("namespace rollback failed")
	}
	checkChunks(t, n, []byte("original"))
	checkChunks(t, openLogNode(t, path, id), []byte("original"))
	n.v.uncertain = true
	if fs.Fsync("/note", false, h) != -fuse.EIO || fs.Write("/note", []byte("edit"), 0, h) != -fuse.EIO || fs.Truncate("/note", 0, h) != -fuse.EIO {
		t.Fatal("ignored uncertain commit")
	}
}

func TestWindowsCompactionOptions(t *testing.T) {
	for _, ro := range []bool{true, false} {
		for _, off := range []bool{true, false} {
			n, _ := logNode(t)
			fs, err := newWindowsView(n.v, ro, off)
			if err != nil || fs.v.autoCompact != (!ro && !off) {
				t.Fatal("compaction configuration", ro, off, err)
			}
		}
	}
}

func TestWindowsDetachGate(t *testing.T) {
	n, _ := chunkFile(t)
	fs, err := newWindowsView(n.v, false, false)
	if err != nil {
		t.Fatal(err)
	}
	fs.v.lastActivity = time.Now()
	if wait, err := fs.beginDetach(time.Minute, ""); wait <= 0 || err != nil || fs.stopping {
		t.Fatal("ignored recent activity")
	}
	rc, fh := fs.Open("/note", fuse.O_RDONLY)
	if rc != 0 {
		t.Fatal(rc)
	}
	fs.v.lastActivity = time.Now().Add(-time.Minute)
	if wait, err := fs.beginDetach(time.Second, ""); wait <= 0 || err == nil || fs.stopping {
		t.Fatal("idle detach ignored open file")
	}
	if fs.Fsync("/note", false, fh) != 0 || fs.handles[fh].cleaned {
		t.Fatal("fsync incorrectly marked cleanup")
	}
	fs.v.uncertain = true
	if fs.Flush("/note", fh) != -fuse.EIO || !fs.handles[fh].cleaned {
		t.Fatal("cleanup lost uncertainty or failed to record pending release")
	}
	fs.v.uncertain = false
	if _, err := fs.reserveDetach(0, 42); err == nil || !strings.Contains(err.Error(), "final release is pending") || fs.stopping {
		t.Fatal("cleanup must remain busy", err)
	}
	fs.Release("/note", fh)
	if wait, err := fs.beginDetach(0, ""); wait != 0 || err != nil || !fs.stopping {
		t.Fatal("manual detach failed")
	}
	if rc, _ := fs.Open("/note", fuse.O_RDONLY); rc != -fuse.EBUSY {
		t.Fatal("opened after shutdown began")
	}
	if fs.Unlink("/note") != -fuse.EBUSY {
		t.Fatal("changed namespace during shutdown")
	}
}

func TestDriveMapping(t *testing.T) {
	if d, err := singleDevice([]uint16{'a', 0, 0}); err != nil || d != "a" {
		t.Fatal(d, err)
	}
	for _, names := range [][]uint16{nil, {0}, {'a', 0, 'b', 0, 0}} {
		if _, err := singleDevice(names); err == nil {
			t.Fatal("accepted empty or stacked mapping")
		}
	}
}

func TestDesktopRootWatches(t *testing.T) {
	n, _ := chunkFile(t)
	fs, err := newWindowsView(n.v, false, false)
	if err != nil {
		t.Fatal(err)
	}
	root := n.v.tree.Root
	for _, tc := range []struct {
		entry *entry
		pid   int
		busy  bool
	}{
		{root, 42, false}, {root, 0, true}, {root, 41, true}, {n.e, 42, true}, {&entry{Children: map[string]*entry{}}, 42, true},
	} {
		fs.stopping = false
		fs.handles[1] = winHandle{e: tc.entry, pid: tc.pid}
		_, err = fs.reserveDetach(0, 42)
		if tc.busy && tc.pid == 42 && (err == nil || !strings.Contains(err.Error(), "Windows Explorer")) {
			t.Fatal("missing shell diagnostic", err)
		}
		if (err != nil) != tc.busy || fs.stopping == tc.busy {
			t.Fatal("unexpected detach decision", tc.pid, tc.busy)
		}
	}
}

func TestBusyUnmountRetry(t *testing.T) {
	for _, tc := range []struct {
		busy  int
		fail  bool
		calls int
	}{{0, false, 1}, {2, false, 3}, {8, false, 5}, {1, true, 2}} {
		calls := 0
		blocked := busyDrive{message: "drive is busy"}
		changed := errors.New("mapping changed")
		err := retryBusyUnmount(func() error {
			calls++
			if calls <= tc.busy {
				return blocked
			}
			if tc.fail {
				return changed
			}
			return nil
		}, func(time.Duration) {})
		var want error
		if tc.fail {
			want = changed
		} else if tc.busy >= 5 {
			want = blocked
		}
		if calls != tc.calls || err != want {
			t.Fatal(tc, calls, err)
		}
	}
}

func TestExplorerReleaseDuringUnmount(t *testing.T) {
	n, _ := chunkFile(t)
	fs, err := newWindowsView(n.v, false, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		release, other, want int
		success              bool
	}{
		{9, 0, 9, true}, {0, 0, 24, false}, {0, 1, 4, false}, {0, 8, 8, false},
	} {
		fs.stopping = false
		fs.handles = map[uint64]winHandle{1: {e: n.e, pid: 42}, 2: {e: n.v.tree.Root, pid: 42}}
		pauses := 0
		err = retryBusyUnmount(func() error {
			_, err := fs.reserveDetach(0, 42)
			return err
		}, func(d time.Duration) {
			if d != 250*time.Millisecond || fs.stopping {
				t.Fatal("unsafe retry")
			}
			pauses++
			if pauses == tc.release {
				delete(fs.handles, 1)
			}
			if pauses == tc.other {
				fs.handles[3] = winHandle{e: n.e, pid: 0}
			}
		})
		if pauses != tc.want || (err == nil) != tc.success || fs.stopping != tc.success {
			t.Fatal(tc, pauses, err)
		}
	}
}
