package main

import (
	"bytes"
	"testing"
)

func TestOpenUnlinked(t *testing.T) {
	file, id := chunkFile(t)
	n := &node{fileNode: *file}
	parent := &node{fileNode: fileNode{v: n.v, e: n.v.tree.Root}}
	h, _, _ := n.Open(t.Context(), 0)
	if errno := parent.Unlink(t.Context(), "note"); errno != 0 {
		t.Fatal(errno)
	}
	checkChunks(t, file, []byte("original"))
	if _, errno := n.Write(t.Context(), h, []byte("X"), 0); errno != 0 {
		t.Fatal(errno)
	}
	buf := make([]byte, 8)
	if _, err := n.readChunks(buf, 0); err != nil || !bytes.Equal(buf, []byte("Xriginal")) {
		t.Fatal("unlinked write failed")
	}
	n.Release(t.Context(), h)
	v, err := load(n.v.path, id)
	if err != nil || len(v.tree.Root.Children) != 0 || n.e.pinned != nil {
		t.Fatal("unlink failed", err)
	}
}
