package main

import (
	"bytes"
	"crypto/rand"
	"filippo.io/age"
	"path/filepath"
	"syscall"
	"testing"

	"pqfs/internal/sqlitev5"
)

func TestV5Default(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.pqfs")
	pass := rand.Text()
	if err := createV5(path, "", nil, answers(t, pass, pass)); err != nil {
		t.Fatal(err)
	}
	id, err := unlockContainer(path, answers(t, pass))
	if err != nil {
		t.Fatal(err)
	}
	v, err := loadMount(path, id, false)
	if err != nil {
		t.Fatal(err)
	}
	root := &fileNode{v, v.tree.Root}
	e, errno := root.addLocked("private-note", false)
	if errno != 0 {
		t.Fatal(errno)
	}
	h := &fileNode{v, e}
	e.opens++
	data := bytes.Repeat([]byte("sample"), 50000)
	if _, errno = h.write(data, 0); errno != 0 {
		t.Fatal(errno)
	}
	if errno = root.rename("private-note", root, "saved", false); errno != 0 {
		t.Fatal(errno)
	}
	newer, errno := root.addLocked("new", false)
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = (&fileNode{v, newer}).write([]byte{42}, 0); errno != 0 {
		t.Fatal(errno)
	}
	if errno = root.rename("new", root, "saved", false); errno != 0 {
		t.Fatal(errno)
	}
	got := make([]byte, len(data))
	if n, errno := h.read(got, 0); errno != 0 || n != len(data) || !bytes.Equal(got, data) {
		t.Fatal("open replacement", n, errno)
	}
	v.release(e)
	if err = v.closeMount(); err != nil {
		t.Fatal(err)
	}
	before := readBox(t, path)
	if !bytes.HasPrefix(before, []byte(sqlitev5.Magic)) || bytes.Contains(before, []byte("private-note")) || bytes.Contains(before, []byte("SQLite format 3")) {
		t.Fatal("unexpected locked layout")
	}
	var report bytes.Buffer
	if err = showInfo(&report, path, id); err != nil || !bytes.Contains(report.Bytes(), []byte("Format: v5")) {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "compact")
	if err = compact(path, dest, id); err != nil {
		t.Fatal(err)
	}
	if err = compact(path, dest, id); err == nil {
		t.Fatal("replaced destination")
	}
	if !bytes.Equal(before, readBox(t, path)) {
		t.Fatal("source changed")
	}
	v, err = loadMount(dest, id, true)
	if err != nil {
		t.Fatal(err)
	}
	defer v.closeMount()
	h = &fileNode{v, v.tree.Root.Children["saved"]}
	if n, errno := h.read(got, 0); n != 1 || errno != 0 || got[0] != 42 {
		t.Fatal("bad persisted data", n, errno)
	}
	if _, errno = h.write(data, 0); errno != syscall.EROFS {
		t.Fatal(errno)
	}
}

func TestV5Import(t *testing.T) {
	for _, tc := range []struct {
		name     string
		makeFile func(testing.TB) (*fileNode, *age.HybridIdentity)
	}{
		{"v1", testFile}, {"v2", chunkFile}, {"v3", logNode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, old := tc.makeFile(t)
			data := bytes.Repeat([]byte{13, 77, 42}, 100000)
			if _, errno := n.write(data, 0); errno != 0 {
				t.Fatal(errno)
			}
			src := n.v.path
			before := readBox(t, src)
			dst := filepath.Join(t.TempDir(), "embedded")
			pass := rand.Text()
			if err := createV5(dst, src, old, answers(t, pass, pass)); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, readBox(t, src)) {
				t.Fatal("import modified source")
			}
			if err := createV5(dst, src, old, answers(t)); err == nil {
				t.Fatal("replaced destination")
			}
			if _, err := load(dst, old); err == nil {
				t.Fatal("old key opened v5")
			}
			id, err := unlockContainer(dst, answers(t, pass))
			if err != nil {
				t.Fatal(err)
			}
			v, err := loadMount(dst, id, true)
			if err != nil {
				t.Fatal(err)
			}
			defer v.closeMount()
			got := make([]byte, len(data))
			h := fileNode{v, v.tree.Root.Children["note"]}
			if h.e == nil || v.tree.Version != 5 {
				t.Fatal("missing imported file")
			}
			if count, errno := h.read(got, 0); errno != 0 || count != len(got) || !bytes.Equal(got, data) {
				t.Fatal("import mismatch", count, errno)
			}
		})
	}
}
