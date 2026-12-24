package sqlitev5

import (
	"bytes"
	"database/sql"
	"io"
	"slices"
	"syscall"
	"testing"
)

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func session(t testing.TB, db *sql.DB, create, ro bool) *tree {
	t.Helper()
	tr, err := startTree(db, create, ro)
	must(t, err)
	return tr
}
func addNode(t testing.TB, tr *tree, parent int64, name string, dir bool) int64 {
	t.Helper()
	id, err := tr.add(parent, name, dir)
	must(t, err)
	return id
}
func openNode(t testing.TB, tr *tree, parent int64, name string) *opened {
	t.Helper()
	h, err := tr.open(parent, name)
	must(t, err)
	return h
}
func expectRead(t *testing.T, h *opened, off int64, want []byte) {
	t.Helper()
	b := bytes.Repeat([]byte{255}, len(want)+1)
	n, err := h.read(b, off)
	if n != len(want) || err != io.EOF || !bytes.Equal(b[:n], want) {
		t.Fatalf("unexpected read at %d: %d bytes, %v", off, n, err)
	}
}

func TestTree(t *testing.T) {
	f, pass, v := fixture(t)
	var dir int64
	run(t, v, "rwc", func(db *sql.DB) {
		tr := session(t, db, true, false)
		dir = addNode(t, tr, rootID, "docs", true)
		sub := addNode(t, tr, dir, "sub", true)
		if err := tr.rename(rootID, "docs", sub, "cycle", false); err != syscall.EINVAL {
			t.Fatal(err)
		}
		if err := tr.remove(rootID, "docs", true); err != syscall.ENOTEMPTY {
			t.Fatal(err)
		}
		if _, err := tr.add(dir, "..", false); err != syscall.EINVAL {
			t.Fatal(err)
		}
		addNode(t, tr, dir, "report", false)
		if _, err := tr.add(dir, "report", false); err != syscall.EEXIST {
			t.Fatal(err)
		}
		h := openNode(t, tr, dir, "report")
		must(t, h.write([]byte{1, 2, 3, 4}, chunkSize-2))
		expectRead(t, h, chunkSize-3, []byte{0, 1, 2, 3, 4})
		must(t, h.truncate(chunkSize-1))
		must(t, h.truncate(chunkSize+2))
		expectRead(t, h, chunkSize-2, []byte{1, 0, 0, 0})
		must(t, tr.rename(dir, "report", rootID, "rÃ©sumÃ©", false))
		must(t, h.write([]byte{9}, chunkSize+1))
		must(t, h.close())
		if err := h.write(nil, 0); err != syscall.EBADF {
			t.Fatal(err)
		}
		must(t, tr.remove(dir, "sub", true))
		names, err := tr.list(rootID)
		must(t, err)
		if !slices.Equal(names, []string{"docs", "rÃ©sumÃ©"}) {
			t.Fatal("wrong listing")
		}
	})
	v, err := openScratch(f, pass)
	must(t, err)
	run(t, v, "ro", func(db *sql.DB) {
		tr := session(t, db, false, true)
		h := openNode(t, tr, rootID, "rÃ©sumÃ©")
		expectRead(t, h, chunkSize-2, []byte{1, 0, 0, 9})
		for _, err := range []error{h.truncate(0), h.write([]byte{1}, 0), tr.remove(rootID, "rÃ©sumÃ©", false), tr.rename(rootID, "rÃ©sumÃ©", dir, "x", false)} {
			if err != syscall.EROFS {
				t.Fatal(err)
			}
		}
		must(t, h.close())
		check(t, db, "PRAGMA integrity_check", "ok")
	})
}

func TestReplacePinned(t *testing.T) {
	f, pass, v := fixture(t)
	run(t, v, "rwc", func(db *sql.DB) {
		tr := session(t, db, true, false)
		addNode(t, tr, rootID, "a", false)
		addNode(t, tr, rootID, "b", false)
		src := openNode(t, tr, rootID, "a")
		dst := openNode(t, tr, rootID, "b")
		second := openNode(t, tr, rootID, "b")
		must(t, src.write([]byte{1}, 0))
		must(t, dst.write([]byte{2}, 0))
		if err := tr.rename(rootID, "a", rootID, "b", true); err != syscall.EEXIST {
			t.Fatal(err)
		}
		must(t, tr.rename(rootID, "a", rootID, "b", false))
		must(t, dst.write([]byte{3}, 1))
		must(t, dst.close())
		expectRead(t, second, 0, []byte{2, 3})
		fresh := openNode(t, tr, rootID, "b")
		expectRead(t, fresh, 0, []byte{1})
		must(t, second.close())
		check(t, db, "SELECT count(*) FROM blocks", "1")
		must(t, tr.remove(rootID, "b", false))
		if _, err := tr.open(rootID, "b"); err != syscall.ENOENT {
			t.Fatal(err)
		}
		must(t, src.close())
		expectRead(t, fresh, 0, []byte{1})
		must(t, fresh.close())
	})
	v, err := openScratch(f, pass)
	must(t, err)
	run(t, v, "ro", func(db *sql.DB) {
		check(t, db, "SELECT count(*) FROM nodes", "1")
		check(t, db, "SELECT count(*) FROM blocks", "0")
	})
}

func TestTreeRollback(t *testing.T) {
	f, pass, v := fixture(t)
	run(t, v, "rwc", func(db *sql.DB) {
		tr := session(t, db, true, false)
		addNode(t, tr, rootID, "a", false)
		addNode(t, tr, rootID, "b", false)
		h := openNode(t, tr, rootID, "a")
		must(t, h.write([]byte{1}, chunkSize-1))
		execSQL(t, db, `CREATE TEMP TRIGGER fail_write BEFORE INSERT ON blocks WHEN NEW.part=1 BEGIN SELECT RAISE(ABORT,'injected');END;
 CREATE TEMP TRIGGER fail_move BEFORE UPDATE OF name ON nodes BEGIN SELECT RAISE(ABORT,'injected');END;`)
		if err := h.write([]byte{2, 3}, chunkSize-1); err == nil {
			t.Fatal("write succeeded")
		}
		if err := tr.rename(rootID, "a", rootID, "b", false); err == nil {
			t.Fatal("rename succeeded")
		}
		must(t, h.close())
	})
	v, err := openScratch(f, pass)
	must(t, err)
	run(t, v, "ro", func(db *sql.DB) {
		tr := session(t, db, false, true)
		a := openNode(t, tr, rootID, "a")
		expectRead(t, a, chunkSize-1, []byte{1})
		must(t, a.close())
		b := openNode(t, tr, rootID, "b")
		expectRead(t, b, 0, nil)
		must(t, b.close())
	})
}

func TestTreeValidation(t *testing.T) {
	for _, bad := range []string{
		"UPDATE settings SET block_size=0",
		"INSERT INTO nodes(id,parent,name,dir) VALUES(3,3,'cycle',1)",
		"INSERT INTO nodes(parent,name,dir) VALUES(1,'..',0)",
		"INSERT INTO blocks VALUES(1,0,x'01')",
		"INSERT INTO blocks VALUES(2,0,x'01')",
	} {
		v := newVolume()
		run(t, v, "rwc", func(db *sql.DB) {
			session(t, db, true, false)
			execSQL(t, db, "INSERT INTO nodes(id,dir) VALUES(2,0)")
			execSQL(t, db, bad)
		})
		run(t, v, "rw", func(db *sql.DB) {
			if _, err := startTree(db, false, false); err != syscall.EINVAL {
				t.Fatal("invalid tree accepted", err)
			}
			check(t, db, "SELECT count(*) FROM nodes WHERE id=2", "1")
		})
	}
}

func TestTreeDepth(t *testing.T) {
	run(t, newVolume(), "rwc", func(db *sql.DB) {
		tr := session(t, db, true, false)
		execSQL(t, db, `WITH RECURSIVE seq(i) AS (VALUES(2) UNION ALL SELECT i+1 FROM seq WHERE i<129)
 INSERT INTO nodes(id,parent,name,dir) SELECT i,i-1,'d',1 FROM seq`)
		must(t, validateTree(db))
		if _, err := tr.add(129, "too-deep", false); err != syscall.EINVAL {
			t.Fatal(err)
		}
		id := addNode(t, tr, 1, "move", true)
		addNode(t, tr, id, "child", false)
		if err := tr.rename(1, "move", 128, "move", false); err != syscall.EINVAL {
			t.Fatal(err)
		}
		must(t, tr.rename(1, "move", 127, "move", false))
		must(t, validateTree(db))
	})
}

func TestRangeRead(t *testing.T) {
	v := newVolume()
	run(t, v, "rwc", func(db *sql.DB) {
		tr := session(t, db, true, false)
		addNode(t, tr, rootID, "sparse", false)
		h := openNode(t, tr, rootID, "sparse")
		must(t, h.write([]byte{1, 2}, 3))
		must(t, h.write([]byte{3, 4}, 2*chunkSize+7))
		must(t, h.truncate(4*chunkSize))
		want := make([]byte, 4*chunkSize)
		want[3], want[4] = 1, 2
		want[2*chunkSize+7], want[2*chunkSize+8] = 3, 4
		for _, span := range [][2]int{{0, 4 * chunkSize}, {5, chunkSize + 1}, {4, 2*chunkSize + 8}, {chunkSize + 7, chunkSize + 23}, {chunkSize, 2*chunkSize + 3}} {
			start, end := span[0], span[1]
			b := bytes.Repeat([]byte{255}, end-start)
			n, err := h.read(b, int64(start))
			if err != nil || n != len(b) || !bytes.Equal(b, want[start:end]) {
				t.Fatal("range mismatch", span, n, err)
			}
		}
		expectRead(t, h, 2, want[2:])
		expectRead(t, h, 4*chunkSize+1, nil)
		must(t, h.close())
	})
}
