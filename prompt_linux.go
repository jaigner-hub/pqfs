package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// Always use the controlling terminal. Restore echo on Ctrl+C as well as
// normal completion, even when stdin or stdout has been redirected.
func promptPassword(label string) ([]byte, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, errors.New("passphrase requires a controlling terminal")
	}
	defer tty.Close()
	fd := int(tty.Fd())
	state, err := term.GetState(fd)
	if err != nil {
		return nil, err
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	defer fmt.Fprintln(tty)
	defer term.Restore(fd, state)
	// Turn echo off before displaying the prompt, including for fast paste.
	attrs, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return nil, err
	}
	attrs.Lflag &^= unix.ECHO
	if err = unix.IoctlSetTermios(fd, unix.TCSETS, attrs); err != nil {
		return nil, err
	}
	fmt.Fprint(tty, label)
	type result struct {
		data []byte
		err  error
	}
	done := make(chan result, 1)
	go func() { p, err := term.ReadPassword(fd); done <- result{p, err} }()
	select {
	case r := <-done:
		return r.data, r.err
	case <-signals:
		return nil, errors.New("passphrase entry interrupted")
	}
}
