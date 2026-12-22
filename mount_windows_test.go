//go:build windows && amd64 && !cgo

package main

import (
	"bytes"
	"os"
	"os/exec"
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
	fs, err := newWindowsView(n.v)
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
		if _, err = newWindowsView(n.v); err == nil {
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
	fs, err := newWindowsView(n.v)
	if err != nil {
		t.Fatal(err)
	}
	before := readBox(t, n.v.path)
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
	f, err := os.OpenFile(root+"note", os.O_WRONLY, 0)
	if err == nil {
		f.Close()
		t.Fatal("write access granted")
	}
	if err = os.Mkdir(root+"new", 0700); err == nil {
		t.Fatal("created directory")
	}
}
