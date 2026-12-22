//go:build windows && amd64 && !cgo

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"filippo.io/age"
	"github.com/winfsp/cgofuse/fuse"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const windowsMountUsage = "pqfs mount [--foreground] [--read-only] [--no-auto-compact] [KEY] CONTAINER DRIVE:|auto"
const mountCommands = " | " + windowsMountUsage
const winfspNotice = "WinFsp - Windows File System Proxy, Copyright (C) Bill Zissimopoulos\nhttps://github.com/winfsp/winfsp"
const winfspHelp = "install or repair WinFsp 2.2 for x64 from https://winfsp.dev/rel/"

func mountCommand(args []string) error {
	if args[0] != "mount" {
		return errors.New("Windows currently supports foreground mounts only; use Ctrl+C in the mount console to detach")
	}
	flags := flag.NewFlagSet("mount", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	foreground := flags.Bool("foreground", true, "")
	noCompact := flags.Bool("no-auto-compact", false, "")
	ro := flags.Bool("read-only", false, "")
	if flags.Parse(args[1:]) != nil || !*foreground || (flags.NArg() != 2 && flags.NArg() != 3) {
		return errors.New("usage: " + windowsMountUsage)
	}
	paths := flags.Args()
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
		id, err = readKey(paths[0])
	} else {
		id, err = unlockContainer(path, promptPassword)
	}
	if err != nil {
		return err
	}
	v, err := load(path, id)
	if err != nil {
		return err
	}
	fs, err := newWindowsView(v, *ro, *noCompact)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, winfspNotice)
	mode := "writable"
	if *ro {
		mode = "read-only"
	}
	fmt.Fprintf(os.Stderr, "Starting %s mount on %s (Ctrl+C to detach)\n", mode, drive)
	if !fuse.NewFileSystemHost(fs).Mount(drive, fs.options) {
		return errors.New("WinFsp mount failed; check drive availability and driver installation")
	}
	return nil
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
