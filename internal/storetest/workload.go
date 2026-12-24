// Package storetest defines a test-only contract for comparing open files
// across storage engines without mounting or importing either adapter.
package storetest

import (
	"bytes"
	"encoding/binary"
	"io"
	"math/rand/v2"
	"testing"
)

type File interface {
	io.ReaderAt
	io.WriterAt
	Rename(from, to string) error
	Truncate(size int64) error
}

const Size = 16 << 20
const block = 4096

func fill(t testing.TB, f File) {
	t.Helper()
	buf := make([]byte, 256<<10)
	for off := 0; off < Size; off += len(buf) {
		buf[0] = byte(off/len(buf) + 1)
		buf[len(buf)-1] = ^buf[0]
		if n, err := f.WriteAt(buf, int64(off)); err != nil || n != len(buf) {
			t.Fatal(off, n, err)
		}
	}
}

// Populate leaves a renamed file with one modified range and a zero tail.
func Populate(t testing.TB, f File) {
	t.Helper()
	fill(t, f)
	if err := f.Rename("source", "updated"); err != nil {
		t.Fatal(err)
	}
	if n, err := f.WriteAt([]byte{91, 92}, (8<<20)-1); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	for _, size := range []int64{Size - 1, Size} {
		if err := f.Truncate(size); err != nil {
			t.Fatal(err)
		}
	}
}

func Verify(t testing.TB, f File) {
	t.Helper()
	got := make([]byte, 256<<10)
	want := make([]byte, len(got))
	for off := 0; off < Size; off += len(got) {
		want[0] = byte(off/len(got) + 1)
		want[len(got)-1] = ^want[0]
		if off+len(got) == 8<<20 {
			want[len(got)-1] = 91
		}
		if off == 8<<20 {
			want[0] = 92
		}
		if off+len(got) == Size {
			want[len(got)-1] = 0
		}
		if n, err := f.ReadAt(got, int64(off)); err != nil || n != len(got) || !bytes.Equal(got, want) {
			t.Fatalf("mismatch at %d, read %d bytes, error %v", off, n, err)
		}
	}
	if n, err := f.ReadAt(got, Size); n != 0 || err != io.EOF {
		t.Fatal(n, err)
	}
}

// Each measured overwrite changes data, even when the offset repeats.
func Benchmark(b *testing.B, f File, capacity func() int64) {
	fill(b, f)
	size := capacity()
	from, to := "source", "target"
	var i uint64
	reads := rand.New(rand.NewPCG(1, 2))
	writes := rand.New(rand.NewPCG(3, 4))
	b.Run("read4K", func(b *testing.B) {
		buf := make([]byte, block)

		b.ReportAllocs()
		for b.Loop() {
			if n, err := f.ReadAt(buf, int64(reads.IntN(Size/block)*block)); err != nil || n != block {
				b.Fatal(n, err)
			}
		}
		b.ReportMetric(float64(size), "container-B")
	})
	b.Run("stream256K", func(b *testing.B) {
		buf := make([]byte, 256<<10)
		off := 0
		b.ReportAllocs()
		for b.Loop() {
			if n, err := f.ReadAt(buf, int64(off)); err != nil || n != len(buf) {
				b.Fatal(n, err)
			}
			off = (off + len(buf)) % Size
		}
	})
	b.Run("overwrite4K", func(b *testing.B) {

		buf := make([]byte, block)

		b.ReportAllocs()
		for b.Loop() {
			i++
			binary.LittleEndian.PutUint64(buf[8:], i)
			if n, err := f.WriteAt(buf, int64(writes.IntN(Size/block)*block)); err != nil || n != block {
				b.Fatal(n, err)
			}
		}
	})
	b.Run("rename", func(b *testing.B) {

		b.ReportAllocs()
		for b.Loop() {
			if err := f.Rename(from, to); err != nil {
				b.Fatal(err)
			}
			from, to = to, from
		}
	})
}
