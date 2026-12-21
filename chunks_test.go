package main

import (
	"bytes"
	"fmt"
	"os"
	"syscall"
	"testing"

	"filippo.io/age"
)

func chunkFile(t testing.TB) (*node, *age.HybridIdentity) {
	t.Helper()
	n, id := testFile(t)
	dest := n.v.path + ".v2"
	if err := migrate(n.v.path, dest, id); err != nil {
		t.Fatal(err)
	}
	return reopen(t, dest, id), id
}

func reopen(t testing.TB, path string, id *age.HybridIdentity) *node {
	t.Helper()
	v, err := load(path, id)
	if err != nil {
		t.Fatal(err)
	}
	if v.tree.Version != 2 || v.tree.Root.Children["note"] == nil {
		t.Fatal("missing v2 file")
	}
	return &node{v: v, e: v.tree.Root.Children["note"]}
}

func checkChunks(t testing.TB, n *node, want []byte) {
	t.Helper()
	buf := make([]byte, len(want)+1)
	count, err := n.readChunks(buf, 0)
	if err != nil || count != len(want) || !bytes.Equal(buf[:count], want) {
		t.Fatal("unexpected chunk contents", err)
	}
	for _, b := range n.e.Blocks {
		if b.dirty != nil {
			t.Fatal("retained plaintext")
		}
	}
}

func TestMigration(t *testing.T) {
	n, id := testFile(t)
	dest := n.v.path + ".v2"
	want := bytes.Repeat([]byte("abc"), chunkSize)
	n.e.Data = want
	n.v.tree.Root.Children["empty"] = &entry{Children: map[string]*entry{}}
	if err := n.v.save(false); err != nil {
		t.Fatal(err)
	}
	if err := migrate(n.v.path, dest, id); err != nil {
		t.Fatal(err)
	}
	if err := migrate(n.v.path, dest, id); err == nil {
		t.Fatal("overwrote destination")
	}
	if err := migrate(dest, dest+".new", id); err == nil {
		t.Fatal("accepted v2 source")
	}
	checkFile(t, n, id, want)
	migrated := reopen(t, dest, id)
	checkChunks(t, migrated, want)
	if migrated.v.tree.Root.Children["empty"].Children == nil {
		t.Fatal("lost empty directory")
	}
}

func TestChunkUpdates(t *testing.T) {
	n, id := chunkFile(t)
	want := make([]byte, 3*chunkSize+7)
	copy(want, "original")
	if errno := n.update(int64(len(want)), 0, nil); errno != 0 {
		t.Fatal(errno)
	}
	before := n.e.Blocks
	patch := []byte("boundary")
	copy(want[chunkSize-2:], patch)
	if _, errno := n.Write(t.Context(), nil, patch, chunkSize-2); errno != 0 {
		t.Fatal(errno)
	}
	n = reopen(t, n.v.path, id)
	checkChunks(t, n, want)
	for i, b := range n.e.Blocks {
		if bytes.Equal(before[i].Digest, b.Digest) != (i >= 2) {
			t.Fatalf("unexpected ciphertext reuse at %d", i)
		}
	}
	for _, size := range []int64{chunkSize - 1, chunkSize + 9, 0} {
		if errno := n.update(size, 0, nil); errno != 0 {
			t.Fatal(errno)
		}
		next := make([]byte, size)
		copy(next, want)
		want = next
		n = reopen(t, n.v.path, id)
		checkChunks(t, n, want)
	}
	if _, errno := n.Write(t.Context(), nil, []byte{1}, maxFileSize); errno != syscall.EFBIG {
		t.Fatal(errno)
	}
}

func TestChunkDamage(t *testing.T) {
	n, id := chunkFile(t)
	if errno := n.update(2*chunkSize, 0, nil); errno != 0 {
		t.Fatal(errno)
	}
	raw, err := os.ReadFile(n.v.path)
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []int{len(magic), int(n.e.Blocks[1].offset), len(raw) - 9, len(raw) - 1} {
		raw[at] ^= 1
		if err = os.WriteFile(n.v.path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = load(n.v.path, id); err == nil {
			t.Fatalf("accepted damage at %d", at)
		}
		raw[at] ^= 1
	}
}

func TestOpenUnlinked(t *testing.T) {
	n, id := chunkFile(t)
	parent := &node{v: n.v, e: n.v.tree.Root}
	h, _, _ := n.Open(t.Context(), 0)
	if errno := parent.Unlink(t.Context(), "note"); errno != 0 {
		t.Fatal(errno)
	}
	checkChunks(t, n, []byte("original"))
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

func TestLargeChunkFile(t *testing.T) {
	if testing.Short() {
		t.Skip("large container")
	}
	n, id := chunkFile(t)
	off := int64(33 << 20)
	if _, errno := n.Write(t.Context(), nil, []byte{42}, off); errno != 0 {
		t.Fatal(errno)
	}
	n = reopen(t, n.v.path, id)
	buf := make([]byte, 2)
	if count, err := n.readChunks(buf, off-1); err != nil || count != 2 || buf[0] != 0 || buf[1] != 42 {
		t.Fatal("large file mismatch", err)
	}
}

func BenchmarkChunkOverwrite(b *testing.B) {
	for _, mib := range []int{0, 1, 8, 20, 64} {
		b.Run(fmt.Sprintf("%dMiB", mib), func(b *testing.B) {
			n, _ := chunkFile(b)
			size := int64(mib) << 20
			n.v.tree.Root.Children["padding"] = &entry{Size: size, Blocks: make([]block, blockCount(size))}
			data := make([]byte, 4096)
			if errno := n.update(4096, 0, nil); errno != 0 {
				b.Fatal(errno)
			}
			b.ReportAllocs()
			for b.Loop() {
				data[0]++
				if count, errno := n.Write(b.Context(), nil, data, 0); errno != 0 || count != uint32(len(data)) {
					b.Fatalf("write returned %d, %v", count, errno)
				}
			}
		})
	}
}
