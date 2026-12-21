package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"filippo.io/age"
)

func TestPortableMigration(t *testing.T) {
	for _, source := range []struct {
		name    string
		newFile func(testing.TB) (*node, *age.HybridIdentity)
	}{
		{"v1", testFile}, {"v2", chunkFile}, {"v3", logNode},
	} {
		t.Run(source.name, func(t *testing.T) {
			n, oldID := source.newFile(t)
			want := bytes.Repeat([]byte("private data"), chunkSize/10)
			if _, errno := n.Write(t.Context(), nil, want, 0); errno != 0 {
				t.Fatal(errno)
			}
			original := readBox(t, n.v.path)
			dest := filepath.Join(t.TempDir(), "portable.pqfs")
			if err := createPortable(dest, n.v.path, oldID, answers(t, "test pass", "test pass")); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(original, readBox(t, n.v.path)) {
				t.Fatal("source changed")
			}
			if _, err := load(dest, oldID); err == nil {
				t.Fatal("separate identity opened converted file")
			}
			id, err := unlockContainer(dest, answers(t, "test pass"))
			if err != nil {
				t.Fatal(err)
			}
			v, err := load(dest, id)
			if err != nil {
				t.Fatal(err)
			}
			if v.tree.Version != 4 {
				t.Fatal("wrong version")
			}
			checkChunks(t, &node{v: v, e: v.tree.Root.Children["note"]}, want)
			raw := readBox(t, dest)
			if bytes.Contains(raw, []byte(id.String())) || bytes.Contains(raw, []byte("private data")) {
				t.Fatal("plaintext in migrated file")
			}
			if err := createPortable(dest, "", nil, answers(t)); err == nil {
				t.Fatal("overwrote destination")
			}
		})
	}
}

func TestPortablePassword(t *testing.T) {
	path := filepath.Join(t.TempDir(), "volume.pqfs")
	if err := createPortable(path, "", nil, answers(t, "", "")); err == nil {
		t.Fatal("empty password")
	}
	if err := createPortable(path, "", nil, answers(t, "first", "first")); err != nil {
		t.Fatal(err)
	}
	before := readBox(t, path)
	lock, err := lockContainer(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = changePassword(path, answers(t)); err == nil {
		t.Fatal("changed mounted container")
	}
	lock.Close()
	if err = changePassword(path, answers(t, "first", "one", "two")); err == nil {
		t.Fatal("accepted mismatch")
	}
	if !bytes.Equal(before, readBox(t, path)) {
		t.Fatal("failed password change replaced original")
	}
	if err = changePassword(path, answers(t, "first", "second", "second")); err != nil {
		t.Fatal(err)
	}
	after := readBox(t, path)
	if !bytes.Equal(before[page:], after[page:]) {
		t.Fatal("journal changed")
	}
	if _, err = unlockContainer(path, answers(t, "first")); err == nil {
		t.Fatal("accepted previous password")
	}
	id, err := unlockContainer(path, answers(t, "second"))
	if err != nil {
		t.Fatal(err)
	}
	v, err := load(path, id)
	if err != nil {
		t.Fatal(err)
	}
	// Leave a complete appended payload with a torn commit record.
	v.tree.Root.Children["pending"] = &entry{}
	if err = v.save(false); err != nil {
		t.Fatal(err)
	}
	interrupted := readBox(t, path)
	if !bytes.Equal(interrupted[:page], after[:page]) {
		t.Fatal("commit changed key header")
	}
	h, err := latest(bytes.NewReader(interrupted))
	if err != nil {
		t.Fatal(err)
	}
	interrupted[h.slot()+24] ^= 1
	if err = os.WriteFile(path, interrupted, 0600); err != nil {
		t.Fatal(err)
	}
	recovered, err := load(path, id)
	if err != nil || len(recovered.tree.Root.Children) != 0 {
		t.Fatal("failed v4 recovery", err)
	}
	if err = recovered.save(false); err != nil {
		t.Fatal(err)
	}
	if _, err = load(path, id); err != nil {
		t.Fatal(err)
	}
	after[envelopeStart] ^= 1
	if err = os.WriteFile(path, after, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = unlockContainer(path, answers(t, "second")); err == nil {
		t.Fatal("accepted damaged key")
	}
	binary.LittleEndian.PutUint32(after[len(portableMagic):], page)
	if _, _, err = readLogHeader(bytes.NewReader(after)); err == nil {
		t.Fatal("accepted overflowing length")
	}
}
