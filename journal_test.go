package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"filippo.io/age"
)

func logNode(t testing.TB) (*node, *age.HybridIdentity) {
	t.Helper()
	n, id := chunkFile(t)
	dest := n.v.path + ".log"
	if err := compact(n.v.path, dest, id); err != nil {
		t.Fatal(err)
	}
	return openLogNode(t, dest, id), id
}

func openLogNode(t testing.TB, path string, id *age.HybridIdentity) *node {
	t.Helper()
	v, err := load(path, id)
	if err != nil {
		t.Fatal(err)
	}
	if v.tree.Version != 3 || v.tree.Root.Children["note"] == nil {
		t.Fatal("missing v3 note")
	}
	return &node{v: v, e: v.tree.Root.Children["note"]}
}

func readBox(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestIncremental(t *testing.T) {
	n, id := logNode(t)
	if errno := n.update(4*chunkSize, 0, nil); errno != 0 {
		t.Fatal(errno)
	}
	path := n.v.path
	before := readBox(t, path)
	original := n.e.Blocks[0].Position
	if _, errno := n.Write(t.Context(), nil, []byte("test"), chunkSize+7); errno != 0 {
		t.Fatal(errno)
	}
	after := readBox(t, path)
	if len(after)-len(before) > chunkSize+ageOverhead || !bytes.Equal(before[logStart:], after[logStart:len(before)]) {
		t.Fatal("rewrote unchanged data or excessive growth")
	}
	n = openLogNode(t, path, id)
	if n.e.Blocks[0].Position != original || n.e.Blocks[1].Position < int64(len(before)) {
		t.Fatal("wrong chunk positions")
	}
	want := make([]byte, 4*chunkSize)
	copy(want, "original")
	copy(want[chunkSize+7:], "test")
	checkChunks(t, n, want)
	dest := filepath.Join(filepath.Dir(path), "packed")
	if err := compact(path, dest, id); err != nil {
		t.Fatal(err)
	}
	if err := compact(path, dest, id); err == nil {
		t.Fatal("overwrote destination")
	}
	if len(readBox(t, dest)) >= len(after) {
		t.Fatal("failed to reclaim space")
	}
	checkChunks(t, openLogNode(t, dest, id), want)
}

func TestLogRecovery(t *testing.T) {
	n, id := logNode(t)
	path := n.v.path
	before := readBox(t, path)
	if _, errno := n.Write(t.Context(), nil, []byte("modified"), 0); errno != 0 {
		t.Fatal(errno)
	}
	after := readBox(t, path)
	h, err := latest(bytes.NewReader(after))
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a crash after appending the payload with only a prefix of
	// the record published. Recovery must permit another complete commit.
	for _, count := range []int64{0, 8, 27, 55} {
		partial := bytes.Clone(after)
		copy(partial[h.slot()+count:h.slot()+56], before[h.slot()+count:h.slot()+56])
		if err = os.WriteFile(path, partial, 0600); err != nil {
			t.Fatal(err)
		}
		old := openLogNode(t, path, id)
		checkChunks(t, old, []byte("original"))
		if _, errno := old.Write(t.Context(), nil, []byte("replaced"), 0); errno != 0 {
			t.Fatal(errno)
		}
		checkChunks(t, openLogNode(t, path, id), []byte("replaced"))
	}
	for _, at := range []int64{h.index, n.e.Blocks[0].Position} {
		damaged := bytes.Clone(after)
		damaged[at] ^= 1
		if err = os.WriteFile(path, damaged, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = load(path, id); err == nil {
			t.Fatal("accepted damaged committed payload")
		}
	}
}

type failingLog struct {
	*os.File
	phase string
	syncs int
}

func (f *failingLog) Sync() error {
	f.syncs++
	if f.phase == fmt.Sprintf("sync%d", f.syncs) {
		return syscall.EIO
	}
	return f.File.Sync()
}
func (f *failingLog) WriteAt(p []byte, off int64) (int, error) {
	if off < logStart && f.phase == "record" {
		n, _ := f.File.WriteAt(p[:11], off)
		return n, syscall.EIO
	}
	return f.File.WriteAt(p, off)
}

func TestLogIOFailures(t *testing.T) {
	for _, phase := range []string{"sync1", "record", "sync2"} {
		t.Run(phase, func(t *testing.T) {
			n, id := logNode(t)
			f, err := os.OpenFile(n.v.path, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			info, err := f.Stat()
			if err != nil {
				t.Fatal(err)
			}
			n.e.Blocks = []block{{dirty: []byte("modified")}}
			if err = n.v.appendLog(&failingLog{File: f, phase: phase}, nil, info.Size()); err != syscall.EIO {
				t.Fatal("expected I/O error", err)
			}
			want := "original"
			if phase == "sync2" {
				want = "modified"
			}
			checkChunks(t, openLogNode(t, n.v.path, id), []byte(want))
			if n.v.uncertain != (phase != "sync1") {
				t.Fatal("wrong publication state")
			}
			if n.v.uncertain {
				if _, errno := n.Write(t.Context(), nil, []byte("another!"), 0); errno != syscall.EIO {
					t.Fatal("write after uncertain commit")
				}
			}
		})
	}
}

func BenchmarkLogOverwrite(b *testing.B) {
	for _, mib := range []int{1, 20, 64} {
		b.Run(fmt.Sprintf("%dMiB", mib), func(b *testing.B) {
			n, _ := logNode(b)
			size := int64(mib) << 20
			n.v.tree.Root.Children["padding"] = &entry{Size: size, Blocks: make([]block, blockCount(size))}
			data := make([]byte, 4096)
			if errno := n.update(4096, 0, nil); errno != 0 {
				b.Fatal(errno)
			}
			b.ReportAllocs()
			for b.Loop() {
				data[0]++
				if _, errno := n.Write(b.Context(), nil, data, 0); errno != 0 {
					b.Fatal(errno)
				}
			}
		})
	}
}
