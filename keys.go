package main

import (
	"bytes"
	"errors"

	"io"
	"os"

	"strings"

	"filippo.io/age"
	"pqfs/internal/sqlitev5"
)

const maxKeySize = 16 << 10

type promptFunc func(string) ([]byte, error)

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
	// On Windows Lstat resolves the file ID lazily. Capture it before opening.
	if !info.Mode().IsRegular() || !os.SameFile(info, info) {
		return errors.New("passwd requires a regular key or container file")
	}
	// Serialize passphrase changes. A waiter must not replace a different
	// identity after another process has already published a new inode.
	f, err := openForReplacement(path, false)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = lockFile(f); err != nil {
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
	if string(prefix[:]) == portableMagic || string(prefix[:]) == sqlitev5.Magic {
		return changeContainerPassword(path, f, prompt)
	}
	id, err := unlockKey(path, prompt)
	if err != nil {
		return err
	}
	return protectKey(path, id, false, prompt)
}
