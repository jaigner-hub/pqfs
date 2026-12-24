package main

import (
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"testing"

	"filippo.io/age"
	"pqfs/internal/storetest"
)

type v4TestFile struct{ node, root *fileNode }

func (f v4TestFile) ReadAt(p []byte, off int64) (int, error) {
	n, errno := f.node.read(p, off)
	if errno != 0 {
		return n, errno
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}
func (f v4TestFile) WriteAt(p []byte, off int64) (int, error) {
	n, errno := f.node.write(p, off)
	if errno != 0 {
		return int(n), errno
	}
	return int(n), nil
}
func (f v4TestFile) Rename(from, to string) error {
	if errno := f.root.rename(from, f.root, to, true); errno != 0 {
		return errno
	}
	return nil
}
func (f v4TestFile) Truncate(size int64) error {
	f.node.v.Lock()
	defer f.node.v.Unlock()
	if errno := f.node.truncateLocked(uint64(size)); errno != 0 {
		return errno
	}
	return nil
}

func newV4TestFile(t testing.TB) (v4TestFile, *age.HybridIdentity) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "scratch.pqfs")
	var pass [32]byte
	rand.Read(pass[:])
	defer clear(pass[:])
	prompt := func(string) ([]byte, error) { return append([]byte(nil), pass[:]...), nil }
	if err := createPortable(path, "", nil, prompt); err != nil {
		t.Fatal(err)
	}
	id, err := unlockContainer(path, prompt)
	if err != nil {
		t.Fatal(err)
	}
	v, err := load(path, id)
	if err != nil {
		t.Fatal(err)
	}
	root := &fileNode{v: v, e: v.tree.Root}
	v.Lock()
	e, errno := root.addLocked("source", false)
	v.Unlock()
	if errno != 0 {
		t.Fatal(errno)
	}
	return v4TestFile{&fileNode{v: v, e: e}, root}, id
}

func TestV4StoreContract(t *testing.T) {
	f, id := newV4TestFile(t)
	storetest.Populate(t, f)
	v, err := load(f.node.v.path, id)
	if err != nil {
		t.Fatal(err)
	}
	if v.tree.Root.Children["source"] != nil || v.tree.Root.Children["updated"] == nil {
		t.Fatal("rename did not persist")
	}
	storetest.Verify(t, v4TestFile{&fileNode{v: v, e: v.tree.Root.Children["updated"]}, &fileNode{v: v, e: v.tree.Root}})
}

func BenchmarkV4Storage(b *testing.B) {
	f, _ := newV4TestFile(b)
	storetest.Benchmark(b, f, func() int64 {
		st, err := os.Stat(f.node.v.path)
		if err != nil {
			b.Fatal(err)
		}
		return st.Size()
	})
}
