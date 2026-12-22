//go:build windows && amd64 && !cgo

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"

	"filippo.io/age"
	"golang.org/x/sys/windows"
)

// Use explicit anonymous pipes so neither the console nor the launcher's
// redirected output streams stay attached to a long-running mount.
func launchWindowsWorker(args []string, path, drive string, id *age.HybridIdentity) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	keyIn, keyOut, err := os.Pipe()
	if err != nil {
		return err
	}
	defer keyIn.Close()
	defer keyOut.Close()
	reply, ready, err := os.Pipe()
	if err != nil {
		return err
	}
	defer reply.Close()
	defer ready.Close()
	workerArgs := append([]string{"--mount-worker"}, args...)
	workerArgs[len(workerArgs)-2] = path
	workerArgs[len(workerArgs)-1] = drive
	cmd := exec.Command(exe, workerArgs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	cmd.Stdin = keyIn
	cmd.Stdout = ready
	if err = cmd.Start(); err != nil {
		return err
	}
	keyIn.Close()
	ready.Close()
	_, writeErr := keyOut.WriteString(id.String())
	keyOut.Close()
	response, err := io.ReadAll(io.LimitReader(reply, 65536))
	if err != nil {
		cmd.Process.Release()
		return err
	}
	if string(response) != "ready" {
		cmd.Wait()
		if len(response) != 0 {
			return errors.New(string(response))
		}
		if writeErr != nil {
			return writeErr
		}
		return errors.New("mount worker exited before readiness")
	}
	cmd.Process.Release()
	fmt.Printf("mounted %s\n", drive)
	return nil
}

func windowsWorker(args []string) (err error) {
	opts, paths, err := parseMount(args)
	if err != nil || opts.foreground {
		return usage
	}
	for _, f := range []*os.File{os.Stdin, os.Stdout} {
		if kind, err := windows.GetFileType(windows.Handle(f.Fd())); err != nil || kind != windows.FILE_TYPE_PIPE {
			return errors.New("worker requires private pipes")
		}
	}
	defer func() {
		if err != nil {
			fmt.Fprintf(os.Stdout, "mount failed: %v", err)
		}
		os.Stdout.Close()
	}()
	data, err := io.ReadAll(io.LimitReader(os.Stdin, maxKeySize+1))
	os.Stdin.Close()
	if err != nil || len(data) > maxKeySize {
		clear(data)
		return errors.New("invalid worker input")
	}
	id, err := parseKey(data)
	clear(data)
	if err != nil {
		return err
	}
	path, drive := paths[len(paths)-2], paths[len(paths)-1]
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return err
	}
	if _, err = selectDrive(drive, mask); err != nil || drive == "auto" {
		return errors.New("worker needs an available drive letter")
	}
	if err = prepareWinFsp(drive); err != nil {
		return fmt.Errorf("%s: %w", winfspHelp, err)
	}
	lock, err := lockContainer(path)
	if err != nil {
		return err
	}
	defer lock.Close()
	return serveWindows(path, drive, opts, id, lock, os.Stdout)
}
