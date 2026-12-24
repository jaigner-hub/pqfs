package sqlitev5

import (
	"bytes"
	"database/sql"
	"io"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"pqfs/internal/hostfile"
)

func TestSingleFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "scratch")
	f, err := hostfile.CreatePrivate(path)
	if err != nil {
		t.Fatal(err)
	}
	key := scratchKey()
	v := newVolume()
	v.store = &store{disk: f, key: key}
	run(t, v, "rwc", func(db *sql.DB) {
		execSQL(t, db, "CREATE TABLE chunks(id INTEGER PRIMARY KEY,data BLOB); INSERT INTO chunks VALUES(1,zeroblob(262144))")
	})
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	f, err = os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	v, err = reopen(f, key)
	if err != nil {
		t.Fatal(err)
	}
	run(t, v, "rw", func(db *sql.DB) { check(t, db, state, "262144"); execSQL(t, db, change) })
	v, err = reopen(f, key)
	if err != nil {
		t.Fatal(err)
	}
	run(t, v, "ro", func(db *sql.DB) { check(t, db, state, "8192"); check(t, db, "PRAGMA integrity_check", "ok") })
	if _, err = reopen(f, scratchKey()); err == nil {
		t.Fatal("wrong key accepted")
	}
	off := int64(v.store.pages[0][0].slot) * record
	var b [1]byte
	if _, err = f.ReadAt(b[:], off); err != nil {
		t.Fatal(err)
	}
	b[0] ^= 1
	if _, err = f.WriteAt(b[:], off); err != nil {
		t.Fatal(err)
	}
	if _, err = reopen(f, key); err == nil {
		t.Fatal("damaged payload accepted")
	}
}

// Writes address individual encrypted records. A failed barrier may have
// persisted none, part or all of the pending write.
type model struct {
	writes  int
	stable  map[int64][]byte
	pending map[int64][]byte

	step, cut, variant int
}

func (m *model) ReadAt(p []byte, off int64) (int, error) {
	if b, ok := m.pending[off]; ok {
		return bytes.NewReader(b).ReadAt(p, 0)
	}
	return bytes.NewReader(m.stable[off]).ReadAt(p, 0)
}

func (m *model) WriteAt(p []byte, off int64) (int, error) {
	if m.pending == nil {
		m.pending = make(map[int64][]byte)
	}
	if len(p) != record || off%record != 0 {
		return 0, io.ErrShortWrite
	}
	m.writes++
	m.pending[off] = bytes.Clone(p)

	m.step++
	if m.step == m.cut {
		return 0, m.fail()
	}
	return len(p), nil
}

func (m *model) Sync() error {
	m.step++
	if m.step == m.cut {
		return m.fail()
	}
	maps.Copy(m.stable, m.pending)
	m.pending = nil
	return nil
}

func (m *model) fail() error {
	for off, p := range m.pending {

		old := make([]byte, max(len(p), len(m.stable[off])))
		copy(old, m.stable[off])
		switch m.variant {
		case 1:
			copy(old, p[:10])
		case 2:
			for i := sector; i < len(p); i += 2 * sector {
				copy(old[i:], p[i:min(i+sector, len(p))])
			}
		case 3:
			copy(old, p)
		}
		m.stable[off] = old
	}
	return io.ErrUnexpectedEOF
}

func TestPublicationCuts(t *testing.T) {
	key := scratchKey()
	base := &model{stable: make(map[int64][]byte)}
	v := seed(t)
	data := v.files[mainFile].data
	v.files[mainFile] = &blob{}
	v.store = &store{disk: base, key: key}
	writeFixture(t, v, data, 0)
	if err := v.checkpoint(); err != nil {
		t.Fatal(err)
	}
	steps := 0
	for cut := 0; cut <= steps; cut++ {
		for variant := 0; variant < 4; variant++ {
			d := &model{stable: maps.Clone(base.stable), cut: cut, variant: variant}
			v, err := reopen(d, key)
			if err != nil {
				t.Fatal(err)
			}
			run(t, v, "rw", func(db *sql.DB) {
				_, err := db.Exec(change)
				if (err == nil) != (cut == 0) {
					t.Fatalf("cut %d variant %d: %v", cut, variant, err)
				}
			})
			if cut == 0 {
				steps = d.step
				if steps < 12 {
					t.Fatal("missing barriers", steps)
				}
			} else {
				h := handle{volume: v, b: v.files[mainFile], name: mainFile}
				if _, err := h.WriteAt([]byte{1}, 0); err != uncertain || h.Sync(0) != uncertain || h.Truncate(0) != uncertain {
					t.Fatal("failed store still writable")
				}
			}
			crashed := &model{stable: maps.Clone(d.stable)}
			recovered, err := reopen(crashed, key)
			if err != nil {
				t.Fatal(cut, variant, err)
			}
			want := "262144"
			if cut == 0 || cut >= steps-1 && variant == 3 {
				want = "8192"
			}
			run(t, recovered, "rw", func(db *sql.DB) {
				check(t, db, "PRAGMA integrity_check", "ok")
				check(t, db, state, want)
				check(t, db, "SELECT count(*) FROM chunks WHERE data=zeroblob(length(data))", "1")
			})
			again, err := reopen(crashed, key)
			if err != nil {
				t.Fatal(cut, variant, err)
			}
			run(t, again, "ro", func(db *sql.DB) { check(t, db, state, want) })
			if cut == 0 {
				break
			}
		}
	}
	t.Logf("%d interruption cases", steps*4)
}

func TestSmallUpdate(t *testing.T) {
	key := scratchKey()
	d := &model{stable: make(map[int64][]byte)}
	v := newVolume()
	v.store = &store{disk: d, key: key}
	run(t, v, "rwc", func(db *sql.DB) {
		execSQL(t, db, "CREATE TABLE chunks(id INTEGER PRIMARY KEY,data BLOB); INSERT INTO chunks VALUES(1,zeroblob(1)),(2,zeroblob(1048576))")
	})
	before := append([]ref(nil), v.store.pages[0]...)
	v.store.hashed = 0
	d.writes = 0
	run(t, v, "rw", func(db *sql.DB) { execSQL(t, db, "UPDATE chunks SET data=x'01' WHERE id=1") })
	unchanged := 0
	for i, r := range before {
		if r == v.store.pages[0][i] {
			unchanged++
		}
	}
	t.Logf("%d of %d database records reused, %d bytes written including journal and roots", unchanged, len(before), d.writes*record)
	t.Logf("%d dirty data/journal pages hashed", v.store.hashed)
	if v.store.hashed > 8 {
		t.Fatal("unexpected checkpoint scan")
	}
	if unchanged < len(before)-2 || d.writes*record >= 1048576 {
		t.Fatal("excessive rewrite")
	}
	v, err := reopen(d, key)
	if err != nil {
		t.Fatal(err)
	}
	run(t, v, "ro", func(db *sql.DB) {
		check(t, db, "SELECT hex(data) FROM chunks WHERE id=1", "01")
		check(t, db, "SELECT data=zeroblob(1048576) FROM chunks WHERE id=2", "1")
	})
	a, b := int64(v.store.pages[0][0].slot)*record, int64(v.store.pages[0][1].slot)*record
	d.stable[a], d.stable[b] = d.stable[b], d.stable[a]
	if _, err := reopen(d, key); err == nil {
		t.Fatal("swapped pages accepted")
	}
}

func TestRetryPage(t *testing.T) {
	key := scratchKey()
	d := &model{stable: make(map[int64][]byte)}
	v := newVolume()
	v.store = &store{disk: d, key: key}
	v.files[mainFile] = &blob{}
	writeFixture(t, v, []byte{1}, 0)
	if err := v.checkpoint(); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, v, []byte{2}, 0)
	d.cut = d.step + 3 // fail root write after page sync
	if err := v.checkpoint(); err == nil {
		t.Fatal("missed injected failure")
	}
	stale := maps.Clone(d.stable)
	v, err := reopen(d, key)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, v, []byte{3}, 0)
	if err := v.checkpoint(); err != nil {
		t.Fatal(err)
	}
	off := int64(v.store.pages[0][0].slot) * record
	d.stable[off] = stale[off]
	if _, err := reopen(d, key); err == nil {
		t.Fatal("abandoned page accepted")
	}
}

func writeFixture(t *testing.T, v *volume, data []byte, off int64) {
	t.Helper()
	h := handle{volume: v, b: v.files[mainFile], name: mainFile}
	if n, err := h.WriteAt(data, off); err != nil || n != len(data) {
		t.Fatal(n, err)
	}
}

func TestCacheAndIndex(t *testing.T) {
	key := scratchKey()
	d := &model{stable: make(map[int64][]byte)}
	v := newVolume()
	v.store = &store{disk: d, key: key}
	v.files[mainFile] = &blob{}
	data := bytes.Repeat([]byte{7}, 8<<20)
	writeFixture(t, v, data, 0)
	if len(v.store.cache) != cacheLimit || len(v.files[mainFile].data) != 0 {
		t.Fatal("unbounded cache")
	}
	if err := v.checkpoint(); err != nil {
		t.Fatal(err)
	}
	v, err := reopen(d, key)
	if err != nil {
		t.Fatal(err)
	}
	s := v.store
	old := append([]ref(nil), s.leaves[0]...)
	d.writes = 0
	off := fanout*payload + 5
	writeFixture(t, v, []byte{9}, int64(off))
	data[off] = 9
	if err = v.checkpoint(); err != nil {
		t.Fatal(err)
	}
	if s.hashed != 1 || d.writes != 3 || len(old) < 2 || old[0] == s.leaves[0][0] {
		t.Fatal("expected one page, one leaf and root", s.hashed, d.writes)
	}
	for i := 1; i < len(old); i++ {
		if old[i] != s.leaves[0][i] {
			t.Fatal("clean leaf rewritten")
		}
	}
	v, err = reopen(d, key)
	if err != nil {
		t.Fatal(err)
	}
	h := handle{volume: v, b: v.files[mainFile], name: mainFile}
	got := make([]byte, len(data))
	if _, err = h.ReadAt(got, 0); err != nil || !bytes.Equal(got, data) {
		t.Fatal("wrong contents", err)
	}
	if err = h.Truncate(17); err != nil {
		t.Fatal(err)
	}
	if err = h.Truncate(int64(len(data))); err != nil {
		t.Fatal(err)
	}
	if err = v.checkpoint(); err != nil {
		t.Fatal(err)
	}
	v, err = reopen(d, key)
	if err != nil {
		t.Fatal(err)
	}
	clear(data[17:])
	h = handle{volume: v, b: v.files[mainFile], name: mainFile}
	if _, err = h.ReadAt(got, 0); err != nil || !bytes.Equal(got, data) {
		t.Fatal("stale bytes after regrowth", err)
	}
	d.stable[int64(v.store.leaves[0][0].slot)*record][0] ^= 1
	if _, err = reopen(d, key); err == nil {
		t.Fatal("corrupt leaf accepted")
	}
}

// Force eviction of a modified page beyond the inline index. Fail each
// write and barrier, including the spill before checkpoint starts.
func TestSpillCuts(t *testing.T) {
	key := scratchKey()
	base := &model{stable: make(map[int64][]byte)}
	v := newVolume()
	v.files[mainFile] = &blob{}
	v.store = &store{disk: base, key: key}
	const off = fanout * payload
	writeFixture(t, v, []byte{1}, off)
	if err := v.checkpoint(); err != nil {
		t.Fatal(err)
	}
	for cut := 1; cut <= 5; cut++ {
		for variant := 0; variant < 4; variant++ {
			d := &model{stable: maps.Clone(base.stable), cut: cut, variant: variant}
			v, err := reopen(d, key)
			if err != nil {
				t.Fatal(err)
			}
			writeFixture(t, v, []byte{2}, off)
			h := handle{volume: v, b: v.files[mainFile], name: mainFile}
			var b [1]byte
			for i := 0; i < cacheLimit; i++ {
				if _, err = h.ReadAt(b[:], int64(i*payload)); err != nil {
					break
				}
			}
			if err == nil {
				err = v.checkpoint()
			}
			if err == nil || !v.store.failed || d.step != cut {
				t.Fatal("missed interruption", cut, variant)
			}
			recovered, err := reopen(&model{stable: d.stable}, key)
			if err != nil {
				t.Fatal(cut, variant, err)
			}
			h = handle{volume: recovered, b: recovered.files[mainFile], name: mainFile}
			want := byte(1)
			if cut >= 4 && variant == 3 {
				want = 2
			}
			if _, err = h.ReadAt(b[:], off); err != nil || b[0] != want {
				t.Fatal(cut, variant, err, b[0])
			}
		}
	}
}

func TestRootUpgrade(t *testing.T) {
	d := &model{stable: make(map[int64][]byte)}
	key := scratchKey()
	v := newVolume()
	v.store = &store{disk: d, key: key}
	v.files[mainFile] = &blob{}
	writeFixture(t, v, []byte{7}, legacyBytes-1)
	must(t, v.checkpoint())
	v, err := reopen(d, key)
	must(t, err)
	if v.store.wide {
		t.Fatal("premature upgrade")
	}
	// Interrupt the first branch write after the data and leaf.
	d.cut = d.step + 3
	writeFixture(t, v, []byte{8}, legacyBytes)
	if v.checkpoint() == nil || v.checkpoint() != uncertain {
		t.Fatal("failed upgrade did not block writes")
	}
	d.pending = nil
	v, err = reopen(d, key)
	must(t, err)
	if v.store.wide || v.store.sizes[0] != legacyBytes {
		t.Fatal("lost original root")
	}
	writeFixture(t, v, []byte{8}, legacyBytes)
	writeFixture(t, v, []byte{9}, maxBytes-1)
	must(t, v.checkpoint())
	v, err = reopen(d, key)
	must(t, err)
	h := handle{volume: v, b: v.files[mainFile], name: mainFile}
	var b [2]byte
	_, err = h.ReadAt(b[:], legacyBytes-1)
	must(t, err)
	if b != [2]byte{7, 8} || !v.store.wide {
		t.Fatal("upgrade lost boundary data")
	}
	must(t, h.Truncate(legacyBytes))
	must(t, v.checkpoint())
	v, err = reopen(d, key)
	must(t, err)
	if !v.store.wide {
		t.Fatal("downgraded after shrink")
	}
	h = handle{volume: v, b: v.files[mainFile], name: mainFile}
	must(t, h.Truncate(maxBytes))
	must(t, v.checkpoint())
	v, err = reopen(d, key)
	must(t, err)
	h = handle{volume: v, b: v.files[mainFile], name: mainFile}
	_, err = h.ReadAt(b[:], legacyBytes-1)
	must(t, err)
	if b != [2]byte{7, 0} {
		t.Fatal("stale tail")
	}
	_, err = h.ReadAt(b[:], maxBytes-2)
	must(t, err)
	if b != [2]byte{} {
		t.Fatal("stale branch")
	}
	d.stable[int64(v.store.branches[0][0].slot)*record][0] ^= 1
	if _, err := reopen(d, key); err == nil {
		t.Fatal("accepted damaged branch")
	}
}
