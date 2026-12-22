package main

import (
	"os"
	"os/exec"
	"syscall"
)

func privateFile(_ string, info os.FileInfo) bool { return info.Mode().Perm() == 0600 }

func killSelf() error { return syscall.Kill(os.Getpid(), syscall.SIGKILL) }

func killed(exit *exec.ExitError) bool {
	return exit.Sys().(syscall.WaitStatus).Signal() == syscall.SIGKILL
}
