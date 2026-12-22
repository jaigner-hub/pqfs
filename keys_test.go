package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func answers(t *testing.T, values ...string) promptFunc {
	t.Helper()
	return func(string) ([]byte, error) {
		if len(values) == 0 {
			t.Fatal("unexpected prompt")
		}
		p := values[0]
		values = values[1:]
		return []byte(p), nil
	}
}

func TestProtectedKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identity")
	if err := run([]string{"keygen", path}); err != nil {
		t.Fatal(err)
	}
	id, err := readKey(path)
	if err != nil {
		t.Fatal(err)
	}
	before := readBox(t, path)
	for _, input := range [][]string{{""}, {"one", "two"}} {
		if err = changePassword(path, answers(t, input...)); err == nil {
			t.Fatal("accepted bad confirmation")
		}
		if !bytes.Equal(before, readBox(t, path)) {
			t.Fatal("failed change replaced key")
		}
	}
	if err = changePassword(path, answers(t, "first", "first")); err != nil {
		t.Fatal(err)
	}
	encrypted := readBox(t, path)
	if bytes.Contains(encrypted, bytes.TrimSpace(before)) {
		t.Fatal("plaintext identity in protected file")
	}
	info, err := os.Stat(path)
	if err != nil || !privateFile(path, info) {
		t.Fatal("expected private key", err)
	}
	if err = changePassword(path, answers(t, "incorrect")); err == nil {
		t.Fatal("accepted wrong passphrase")
	}
	if !bytes.Equal(encrypted, readBox(t, path)) {
		t.Fatal("failed unlock replaced file")
	}
	if err = changePassword(path, answers(t, "first", "second", "second")); err != nil {
		t.Fatal(err)
	}
	recovered, err := unlockKey(path, answers(t, "second"))
	if err != nil || recovered.Recipient().String() != id.Recipient().String() {
		t.Fatal("identity changed", err)
	}
}

func TestPasswordLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.key")
	if err := run([]string{"keygen", path}); err != nil {
		t.Fatal(err)
	}
	f, err := openForReplacement(path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err = lockFile(f); err != nil {
		t.Fatal(err)
	}
	before := readBox(t, path)
	if err = changePassword(path, answers(t)); err == nil {
		t.Fatal("acquired second lock")
	}
	if !bytes.Equal(before, readBox(t, path)) {
		t.Fatal("changed locked file")
	}
}
