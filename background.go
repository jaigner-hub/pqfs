//go:build linux

package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"log/syslog"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"filippo.io/age"
)

// Re-exec in a new session without inheriting the terminal or the caller's
// output pipes. Only the worker opens the lock and FUSE connection.
func backgroundMount(args []string, mountpoint string, id *age.HybridIdentity) error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	cmd := exec.Command("/proc/self/exe", append([]string{"--mount-worker"}, args...)...)
	// os/exec delivers this reader through an anonymous pipe. No passphrase
	// or key material is included in argv or the environment.
	cmd.Stdin = strings.NewReader(id.String())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.ExtraFiles = []*os.File{w}
	err = cmd.Start()
	w.Close()
	if err != nil {
		return err
	}

	// EOF alone is never success. The worker could have died during startup.
	reply, err := io.ReadAll(r)
	if err != nil {
		cmd.Process.Release()
		return err
	}
	if string(reply) != "ready" {
		waitErr := cmd.Wait()
		if len(reply) > 0 {
			return errors.New(string(reply))
		}
		if waitErr != nil {
			return fmt.Errorf("mount worker exited before readiness: %w", waitErr)
		}
		return errors.New("mount worker exited before readiness")
	}
	cmd.Process.Release()
	fmt.Printf("mounted %s\n", mountpoint)
	return nil
}

func mountWorker(args []string) error {
	status := os.NewFile(3, "mount status")
	if status == nil {
		return errors.New("missing mount status pipe")
	}
	syscall.CloseOnExec(3)
	defer status.Close()
	if logger, err := syslog.New(syslog.LOG_USER|syslog.LOG_NOTICE, "pqfs"); err == nil {
		defer logger.Close()
		log.SetOutput(logger)
	}
	err := startWorker(args, status)
	if err != nil {
		fmt.Fprintf(status, "mount failed: %v", err)
	}
	return err
}

func startWorker(args []string, status *os.File) error {
	opts, paths, err := parseMount(args)
	if err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, maxKeySize+1))
	os.Stdin.Close()
	if err != nil {
		return err
	}
	defer clear(data)
	id, err := parseKey(data)
	if err != nil {
		return err
	}
	clear(data)
	return serveMount(paths, id, opts, status)
}
