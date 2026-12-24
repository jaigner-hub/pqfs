package sqlitev5

import (
	"database/sql"
	"fmt"
	"testing"

	"modernc.org/sqlite/vfs"
	"pqfs/internal/storetest"
)

type treeFile struct{ *opened }

func (f treeFile) ReadAt(p []byte, off int64) (int, error) { return f.read(p, off) }
func (f treeFile) WriteAt(p []byte, off int64) (int, error) {
	if err := f.write(p, off); err != nil {
		return 0, err
	}
	return len(p), nil
}
func (f treeFile) Rename(from, to string) error { return f.rename(rootID, from, rootID, to, true) }
func (f treeFile) Truncate(size int64) error    { return f.truncate(size) }

func withTreeFile(t testing.TB, v *volume, size int64, fn func(treeFile)) {
	run(t, v, "rwc", func(db *sql.DB) {
		tr, err := startSizedTree(db, true, false, size)
		must(t, err)
		addNode(t, tr, rootID, "source", false)
		f := treeFile{openNode(t, tr, rootID, "source")}
		fn(f)
		must(t, f.close())
	})
}

func TestV5StoreContract(t *testing.T) {
	for _, size := range []int64{4, 16, 64, 256} {
		t.Run(fmt.Sprintf("%dKiB", size), func(t *testing.T) {
			disk, pass, v := fixture(t)
			withTreeFile(t, v, size<<10, func(f treeFile) { storetest.Populate(t, f) })
			v, err := openScratch(disk, pass)
			must(t, err)
			run(t, v, "ro", func(db *sql.DB) {
				tr := session(t, db, false, true)
				if tr.unit != size<<10 {
					t.Fatal("wrong block size after reopen")
				}
				check(t, db, "SELECT count(*) FROM nodes WHERE name='source'", "0")
				f := treeFile{openNode(t, tr, rootID, "updated")}
				storetest.Verify(t, f)
				must(t, f.close())
				check(t, db, "PRAGMA integrity_check", "ok")
			})
		})
	}
}
func BenchmarkV5Storage(b *testing.B) {
	for _, size := range []int64{4, 16, 64, 256} {
		b.Run(fmt.Sprintf("%dKiB", size), func(b *testing.B) {
			disk, _, v := fixture(b)
			withTreeFile(b, v, size<<10, func(f treeFile) {
				storetest.Benchmark(b, f, func() int64 { st, err := disk.Stat(); must(b, err); return st.Size() })
			})
		})
	}
}

func TestFullIndex(t *testing.T) {
	d := &model{stable: make(map[int64][]byte)}
	key := scratchKey()
	v := newVolume()
	v.store = &store{disk: d, key: key}
	for i, name := range names {
		v.files[name] = &blob{}
		h := handle{volume: v, b: v.files[name], name: name}
		if err := h.Truncate(maxBytes + 1); err != vfs.ErrFull {
			t.Fatal(err)
		}
		if _, err := h.WriteAt([]byte{9}, maxBytes); err != vfs.ErrFull {
			t.Fatal(err)
		}
		_, err := h.WriteAt([]byte{byte(i + 1)}, maxBytes-1)
		must(t, err)
	}
	must(t, v.checkpoint())
	v, err := reopen(d, key)
	must(t, err)
	for i, name := range names {
		h := handle{volume: v, b: v.files[name], name: name}
		var buf [2]byte
		_, err := h.ReadAt(buf[:], maxBytes-2)
		must(t, err)
		if buf != [2]byte{0, byte(i + 1)} || len(v.store.leaves[i]) != maxLeaves {
			t.Fatal("bad final page")
		}
	}
}
