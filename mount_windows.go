//go:build windows && amd64 && !cgo

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"filippo.io/age"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const mountUsage = "pqfs mount [--foreground] [--read-only] [--idle-timeout DURATION] [--no-auto-compact] [KEY] CONTAINER DRIVE:|auto"
const mountCommands = " | pqfs status | pqfs unmount DRIVE: | " + mountUsage
const winfspNotice = "WinFsp - Windows File System Proxy, Copyright (C) Bill Zissimopoulos\nhttps://github.com/winfsp/winfsp"
const winfspHelp = "install or repair WinFsp 2.2 for x64 from https://winfsp.dev/rel/"

func mountCommand(args []string) error {
	switch args[0] {
	case "status":
		if len(args) != 1 {
			return usage
		}
		return windowsStatus(os.Stdout)
	case "unmount":
		if len(args) != 2 {
			return usage
		}
		return windowsUnmount(args[1])
	case "--mount-worker":
		return windowsWorker(args[1:])
	}
	return mountWindows(args[1:], promptPassword)
}

func mountWindows(args []string, prompt promptFunc) error {
	opts, paths, err := parseMount(args)
	if err != nil {
		return err
	}
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return err
	}
	drive, err := selectDrive(paths[len(paths)-1], mask)
	if err != nil {
		return err
	}
	if err = prepareWinFsp(drive); err != nil {
		return fmt.Errorf("%s: %w", winfspHelp, err)
	}
	path, err := filepath.Abs(paths[len(paths)-2])
	if err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("container must be a regular file")
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	lock, err := lockContainer(path)
	if err != nil {
		return err
	}
	defer lock.Close()
	var id *age.HybridIdentity
	if len(paths) == 3 {
		id, err = unlockKey(paths[0], prompt)
	} else {
		id, err = unlockContainer(path, prompt)
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, winfspNotice)
	if !opts.foreground {
		// A portable passwd replaces the container. Deny delete sharing across
		// the lock handoff so the worker sees the envelope we unlocked.
		if len(paths) == 2 {
			guard, err := os.Open(path)
			if err != nil {
				return err
			}
			defer guard.Close()
		}
		// Only the worker may hold the sidecar while serving. Release our
		// prompt-time lock before it takes its own nonblocking lock.
		if err = lock.Close(); err != nil {
			return err
		}
		return launchWindowsWorker(args, path, drive, id)
	}
	return serveWindows(path, drive, opts, id, lock, nil)
}

func serveWindows(path, drive string, opts mountOptions, id *age.HybridIdentity, lock, ready *os.File) error {
	v, err := loadMount(path, id, opts.readOnly)
	if err != nil {
		return err
	}
	defer v.closeMount()
	if opts.compact && (v.tree.Version < 3 || v.tree.Version > 4) {
		return errors.New("--auto-compact requires a v3 or v4 container")
	}
	fs, err := newWindowsView(v, opts.readOnly, opts.noCompact)
	if err != nil {
		return err
	}
	return manageWindowsMount(fs, drive, opts.idle, lock, ready)
}

func selectDrive(s string, mask uint32) (string, error) {
	if s == "auto" {
		for c := byte('Z'); c >= 'D'; c-- {
			if mask&(1<<(c-'A')) == 0 {
				return string(c) + ":", nil
			}
		}
		return "", errors.New("no free drive letter")
	}
	s = strings.ToUpper(s)
	if len(s) != 2 || s[1] != ':' || s[0] < 'A' || s[0] > 'Z' {
		return "", errors.New("expected drive letter such as P: or auto")
	}
	if mask&(1<<(s[0]-'A')) != 0 {
		return "", errors.New("drive letter already in use")
	}
	return s, nil
}

// cgofuse resolves WinFsp by basename on its first Mount. Preload the
// machine-registered DLL and retain it for the lifetime of this process.
func prepareWinFsp(drive string) error {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\WinFsp`, registry.QUERY_VALUE|registry.WOW64_32KEY)
	if err != nil {
		return err
	}
	defer key.Close()
	dir, _, err := key.GetStringValue("InstallDir")
	if err != nil {
		return err
	}
	if !filepath.IsAbs(dir) || len(filepath.VolumeName(dir)) != 2 {
		return errors.New("invalid WinFsp installation directory")
	}
	h, err := windows.LoadLibraryEx(filepath.Join(dir, "bin", "winfsp-x64.dll"), 0, windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR|windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	if err != nil {
		return err
	}
	dll := windows.DLL{Handle: h, Name: "winfsp-x64.dll"}
	for _, name := range []string{"fuse_main_real", "fuse_exit", "fuse_get_context", "fuse_opt_parse", "fuse_opt_free_args", "FspVersion", "FspFileSystemPreflight"} {
		if _, err = dll.FindProc(name); err != nil {
			return err
		}
	}
	var version uint32
	status, _, _ := dll.MustFindProc("FspVersion").Call(uintptr(unsafe.Pointer(&version)))
	if status != 0 || !supportedWinFsp(version) {
		return errors.New("unsupported WinFsp version")
	}
	device, _ := windows.UTF16PtrFromString("WinFsp.Disk")
	point, _ := windows.UTF16PtrFromString(drive)
	status, _, _ = dll.MustFindProc("FspFileSystemPreflight").Call(uintptr(unsafe.Pointer(device)), uintptr(unsafe.Pointer(point)))
	if status != 0 {
		return fmt.Errorf("driver or drive preflight failed (0x%08x)", uint32(status))
	}
	return nil
}

// FspVersion packs the major and minor numbers into two 16-bit words.
func supportedWinFsp(version uint32) bool { return version>>16 == 2 && version&0xffff >= 2 }
