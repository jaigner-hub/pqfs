package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"log/syslog"
	"os"
	"os/exec"
	"syscall"
)

// Re-exec in a new session without inheriting the terminal or the caller's
// output pipes. The worker alone opens the key, lock and FUSE connection.
func backgroundMount(args []string, compaction string) error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	worker := []string{"--mount-worker"}
	if compaction != "" {
		worker = append(worker, compaction)
	}
	cmd := exec.Command("/proc/self/exe", append(worker, args...)...)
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
	fmt.Printf("mounted %s\n", args[2])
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
	var compaction string
	if len(args) == 4 {
		compaction = args[0]
		args = args[1:]
	}
	err := runWithStatus(append([]string{"mount"}, args...), status, compaction)
	if err != nil {
		fmt.Fprintf(status, "mount failed: %v", err)
	}
	return err
}
