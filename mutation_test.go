package main

import (
	"bytes"
	"syscall"
	"testing"
)

func TestUnmountedOperations(t *testing.T) {
	n, id := logNode(t)
	v := n.v
	root := &fileNode{v: v, e: v.tree.Root}
	v.Lock()
	dir, errno := root.addLocked("folder", true)
	v.Unlock()
	if errno != 0 {
		t.Fatal(errno)
	}
	dest := &fileNode{v: v, e: dir}
	if errno = root.rename("folder", dest, "loop", false); errno != syscall.EINVAL {
		t.Fatal(errno)
	}
	if errno = root.rename("note", dest, "moved", true); errno != 0 {
		t.Fatal(errno)
	}
	v.Lock()
	errno = n.truncateLocked(4)
	v.Unlock()
	if errno != 0 {
		t.Fatal(errno)
	}
	reopened, err := load(v.path, id)
	if err != nil {
		t.Fatal(err)
	}
	file := fileNode{v: reopened, e: reopened.tree.Root.Children["folder"].Children["moved"]}
	buf := make([]byte, 8)
	if count, errno := file.read(buf, 0); errno != 0 || count != 4 || !bytes.Equal(buf[:count], []byte("orig")) {
		t.Fatal("unexpected data", errno)
	}
	v.readOnly = true
	if dest.remove("moved", false) != syscall.EROFS || dest.rename("moved", root, "note", false) != syscall.EROFS {
		t.Fatal("read-only mutation")
	}
	v.readOnly = false
	if dest.remove("moved", false) != 0 || root.remove("folder", true) != 0 {
		t.Fatal("remove failed")
	}
	reopened, err = load(v.path, id)
	if err != nil || len(reopened.tree.Root.Children) != 0 {
		t.Fatal("removal not persisted", err)
	}
}
