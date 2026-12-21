package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"filippo.io/age"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

const maxKeySize = 16 << 10

type promptFunc func(string) ([]byte, error)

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

func parseKey(b []byte) (*age.HybridIdentity, error) {
	id, err := age.ParseHybridIdentity(strings.TrimSpace(string(b)))
	if err != nil {
		return nil, errors.New("expected a single hybrid age secret key")
	}
	return id, nil
}

func readKey(path string) (*age.HybridIdentity, error) {
	return unlockKey(path, promptPassword)
}

func unlockKey(path string, prompt promptFunc) (*age.HybridIdentity, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxKeySize+1))
	if err != nil {
		return nil, err
	}
	defer clear(b)
	if len(b) > maxKeySize {
		return nil, errors.New("oversized key file")
	}
	if !bytes.HasPrefix(b, []byte("age-encryption.org/v1\n")) {
		return parseKey(b)
	}
	return unlockEnvelope(b, prompt)
}

func unlockEnvelope(b []byte, prompt promptFunc) (*age.HybridIdentity, error) {
	pass, err := prompt("Passphrase: ")
	if err != nil {
		return nil, err
	}
	defer clear(pass)
	identity, err := age.NewScryptIdentity(string(pass))
	if err != nil {
		return nil, err
	}
	identity.SetMaxWorkFactor(18)
	plain, err := decrypt(bytes.NewReader(b), identity, maxKeySize)
	if err != nil {
		return nil, errors.New("incorrect passphrase or damaged key file")
	}
	defer clear(plain)
	return parseKey(plain)
}

func protectKey(path string, id *age.HybridIdentity, create bool, prompt promptFunc) error {
	wrapped, err := wrapIdentity(id, prompt)
	if err != nil {
		return err
	}
	return atomicFile(path, create, func(w io.Writer) error { _, err := w.Write(wrapped); return err })
}

func wrapIdentity(id *age.HybridIdentity, prompt promptFunc) ([]byte, error) {
	pass, err := prompt("New passphrase: ")
	if err != nil {
		return nil, err
	}
	defer clear(pass)
	if len(pass) == 0 {
		return nil, errors.New("empty passphrase")
	}
	confirm, err := prompt("Confirm passphrase: ")
	if err != nil {
		return nil, err
	}
	defer clear(confirm)
	if !bytes.Equal(pass, confirm) {
		return nil, errors.New("passphrases do not match")
	}
	recipient, err := age.NewScryptRecipient(string(pass))
	if err != nil {
		return nil, err
	}
	recipient.SetWorkFactor(18)
	var out bytes.Buffer
	plain := []byte(id.String() + "\n")
	defer clear(plain)
	if err = encrypt(&out, recipient, plain); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func changePassword(path string, prompt promptFunc) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("passwd requires a regular key or container file")
	}
	// Serialize passphrase changes. A waiter must not replace a different
	// identity after another process has already published a new inode.
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	locked, err := f.Stat()
	if err != nil {
		return err
	}
	current, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(locked, current) || !os.SameFile(info, current) {
		return errors.New("key file changed, retry")
	}
	var prefix [len(portableMagic)]byte
	if _, err := f.ReadAt(prefix[:], 0); err != nil {
		return err
	}
	if string(prefix[:]) == portableMagic {
		return changeContainerPassword(path, f, prompt)
	}
	id, err := unlockKey(path, prompt)
	if err != nil {
		return err
	}
	return protectKey(path, id, false, prompt)
}
