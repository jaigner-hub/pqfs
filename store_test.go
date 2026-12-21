package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"filippo.io/age"
)

func TestContainer(t *testing.T) {
	d := t.TempDir()
	key, path := filepath.Join(d, "secret.key"), filepath.Join(d, "box.pqfs")
	for _, args := range [][]string{{"keygen", key}, {"init", key, path}} {
		if err := run(args); err != nil {
			t.Fatal(err)
		}
		if err := run(args); err == nil {
			t.Fatal("overwrote existing file")
		}
		info, err := os.Stat(args[len(args)-1])
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("expected private file", err)
		}
	}
	id, err := readKey(key)
	if err != nil {
		t.Fatal(err)
	}
	v, err := load(path, id)
	if err != nil {
		t.Fatal(err)
	}
	name := "distinctive-private-filename"
	v.tree.Root.Children[name] = &entry{}
	file := &node{v: v, e: v.tree.Root.Children[name]}
	if _, errno := file.Write(t.Context(), nil, []byte("private message"), 0); errno != 0 {
		t.Fatal(errno)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte(name)) || bytes.Contains(b, []byte("private message")) {
		t.Fatal("plaintext exposed")
	}
	wrong, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = load(path, wrong); err == nil {
		t.Fatal("accepted wrong key")
	}
	v, err = load(path, id)
	if err != nil {
		t.Fatal(err)
	}
	file = &node{v: v, e: v.tree.Root.Children[name]}
	v.path = filepath.Join(d, "missing", "box")
	if _, errno := file.Write(t.Context(), nil, []byte("changed completely"), 0); errno == 0 {
		t.Fatal("failed write did not roll back")
	}
	v.path = path
	checkChunks(t, file, []byte("private message"))
	b[len(b)-1] ^= 1
	for _, data := range [][]byte{b, b[:len(b)-1]} {
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = load(path, id); err == nil {
			t.Fatal("accepted damaged ciphertext")
		}
	}
}
