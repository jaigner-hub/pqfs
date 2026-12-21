package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"filippo.io/age"
)

func testFile(t testing.TB) (*node, *age.HybridIdentity) {
	t.Helper()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	e := &entry{Data: []byte("original")}
	v := &volume{
		path: filepath.Join(t.TempDir(), "box.pqfs"),
		to:   id.Recipient(),
		tree: snapshot{Version: 1, Root: &entry{Children: map[string]*entry{"note": e}}},
	}
	if err := v.save(true); err != nil {
		t.Fatal(err)
	}
	return &node{v: v, e: e}, id
}

func checkFile(t *testing.T, n *node, id *age.HybridIdentity, want []byte) {
	t.Helper()
	if !bytes.Equal(n.e.Data, want) {
		t.Fatal("unexpected in-memory contents")
	}
	v, err := load(n.v.path, id)
	if err != nil {
		t.Fatal(err)
	}
	e := v.tree.Root.Children["note"]
	if e == nil || e.Children != nil || !bytes.Equal(e.Data, want) {
		t.Fatal("unexpected persisted contents")
	}
}

func TestInterruptedPublication(t *testing.T) {
	// Run in a child so SIGKILL bypasses all deferred cleanup. The child
	// works only in the disposable directory selected by the parent.
	if os.Getenv("PQFS_CRASH_HELPER") == "1" {
		err := atomicFile("box.pqfs", false, func(w io.Writer) error {
			if _, err := w.Write([]byte("age-encryption.org/v1\n")); err != nil {
				return err
			}
			return syscall.Kill(os.Getpid(), syscall.SIGKILL)
		})
		t.Fatalf("child survived interrupted write: %v", err)
	}
	n, id := testFile(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestInterruptedPublication$")
	cmd.Dir = filepath.Dir(n.v.path)
	cmd.Env = append(os.Environ(), "PQFS_CRASH_HELPER=1")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if ctx.Err() != nil || !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("expected SIGKILL, got %v (%v): %s", err, ctx.Err(), out)
	}
	stale, err := filepath.Glob(filepath.Join(cmd.Dir, ".pqfs-*"))
	if err != nil || len(stale) != 1 {
		t.Fatal("expected one interrupted temporary file", err)
	}
	checkFile(t, n, id, []byte("original"))
	if _, errno := n.Write(t.Context(), nil, []byte("recovery"), 0); errno != 0 {
		t.Fatal(errno)
	}
	checkFile(t, n, id, []byte("recovery"))
}

func TestSnapshotLimitRollback(t *testing.T) {
	n, id := testFile(t)
	// Base64 alone fills the limit. JSON metadata pushes it over.
	count, errno := n.Write(t.Context(), nil, []byte{1}, maxSnapshot*3/4-1)
	if count != 0 || errno != syscall.ENOSPC {
		t.Fatalf("got %d bytes, %v", count, errno)
	}
	checkFile(t, n, id, []byte("original"))
}

func TestConcurrentWrites(t *testing.T) {
	n, id := testFile(t)
	concurrentWrites(t, n)
	checkFile(t, n, id, []byte("abcdefgh"))
}

func TestConcurrentChunkWrites(t *testing.T) {
	n, id := chunkFile(t)
	concurrentWrites(t, n)
	checkChunks(t, reopen(t, n.v.path, id), []byte("abcdefgh"))
}

func concurrentWrites(t *testing.T, n *node) {
	t.Helper()
	want := []byte("abcdefgh")
	var wg sync.WaitGroup
	for i := range want {
		wg.Go(func() {
			count, errno := n.Write(t.Context(), nil, want[i:i+1], int64(i))
			if count != 1 || errno != 0 {
				t.Errorf("write at %d returned %d, %v", i, count, errno)
			}
		})
	}
	wg.Wait()
}

func TestPartialWriteFailure(t *testing.T) {
	n, id := testFile(t)
	err := atomicFile(n.v.path, false, func(w io.Writer) error {
		if _, err := w.Write([]byte("age-encryption.org/v1\n")); err != nil {
			return err
		}
		return syscall.ENOSPC
	})
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("expected ENOSPC, got %v", err)
	}
	checkFile(t, n, id, []byte("original"))
	files, err := os.ReadDir(filepath.Dir(n.v.path))
	if err != nil || len(files) != 1 {
		t.Fatal("expected failed write to remove temporary file", err)
	}
}

// BenchmarkOverwrite measures a fixed-size update as the rest of the tree grows.
func BenchmarkOverwrite(b *testing.B) {
	for _, mib := range []int{0, 1, 8, 20} {
		b.Run(fmt.Sprintf("%dMiB", mib), func(b *testing.B) {
			n, _ := testFile(b)
			n.v.tree.Root.Children["padding"] = &entry{Data: make([]byte, mib<<20)}
			data := make([]byte, 4096)
			n.e.Data = make([]byte, len(data))
			if err := n.v.save(false); err != nil {
				b.Fatal(err)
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
