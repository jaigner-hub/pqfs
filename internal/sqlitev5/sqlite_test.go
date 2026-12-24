package sqlitev5

import (
	"database/sql"
	"errors"
	"io"
	"slices"
	"testing"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
	"modernc.org/sqlite/vfs"
)

func run(t testing.TB, v *volume, mode string, test func(*sql.DB)) {
	t.Helper()
	if err := withDB(v, mode, func(db *sql.DB) error { test(db); return nil }); err != nil {
		t.Fatal(err)
	}
}

func withDB(v *volume, mode string, fn func(*sql.DB) error) (result error) {
	db, reg, err := connect(v, mode)
	if err != nil {
		return err
	}
	defer reg.Close()
	defer func() {
		if err := db.Close(); err != nil {
			if result == nil {
				result = err
			}
		}
	}()
	return fn(db)
}

func execSQL(t *testing.T, db *sql.DB, q string) {
	t.Helper()
	if _, err := db.Exec(q); err != nil {
		t.Fatal(err)
	}
}
func check(t *testing.T, db *sql.DB, q, want string) {
	t.Helper()
	var got string
	if err := db.QueryRow(q).Scan(&got); err != nil {
		t.Fatal(q, err)
	}
	if got != want {
		t.Fatalf("%s got %q want %q", q, got, want)
	}
}

const state = "SELECT length(data) FROM chunks WHERE id=1"
const change = "UPDATE chunks SET data=zeroblob(8192) WHERE id=1"

func seed(t *testing.T) *volume {
	v := newVolume()
	run(t, v, "rwc", func(db *sql.DB) {
		check(t, db, "PRAGMA journal_mode=DELETE", "delete")
		check(t, db, "PRAGMA synchronous", "2")
		check(t, db, "PRAGMA temp_store", "2")
		// The registered VFS has no mapping interface and may return no row.
		var size int64
		if err := db.QueryRow("PRAGMA mmap_size").Scan(&size); (err != nil && err != sql.ErrNoRows) || size != 0 {
			t.Fatal(size, err)
		}
		execSQL(t, db, "CREATE TABLE chunks(id INTEGER PRIMARY KEY,data BLOB); INSERT INTO chunks VALUES(1,zeroblob(262144))")
	})
	return v
}

func requireCode(t *testing.T, err error, code int) {
	t.Helper()
	var e *sqlite.Error
	if !errors.As(err, &e) || e.Code() != code {
		t.Fatalf("expected SQLite code %d, got %v", code, err)
	}
}

func TestTransactions(t *testing.T) {
	v := seed(t)
	run(t, v, "rw", func(db *sql.DB) {
		execSQL(t, db, "BEGIN; "+change)
		check(t, db, state, "8192")
		execSQL(t, db, "ROLLBACK")
		check(t, db, state, "262144")
		if _, err := db.Exec("ATTACH 'other' AS other"); err == nil {
			t.Fatal("unexpected database accepted")
		}
		if _, err := db.Exec("SELECT load_extension(NULL)"); err == nil {
			t.Fatal("extension loading accepted")
		}
	})
	run(t, v, "ro", func(db *sql.DB) {
		check(t, db, state, "262144")
		_, err := db.Exec(change)
		requireCode(t, err, sqlite3.SQLITE_READONLY)
	})
}

func TestRecovery(t *testing.T) {
	v := seed(t)
	v.capture = true
	v.trace = nil
	run(t, v, "rw", func(db *sql.DB) { execSQL(t, db, change) })
	if v.crash == nil || v.crash.files[journal] == nil || v.files[journal] != nil {
		t.Fatal("missing recovery fixture or leaked journal")
	}
	events := v.trace
	for _, event := range []string{"sync " + journal, "write " + mainFile, "sync " + mainFile, "delete " + journal} {
		i := slices.Index(events, event)
		if i < 0 {
			t.Fatal("missing ordered event", event)
		}
		events = events[i+1:]
	}
	run(t, v, "ro", func(db *sql.DB) { check(t, db, state, "8192") })
	run(t, v.crash, "ro", func(db *sql.DB) {
		requireCode(t, db.QueryRow(state).Scan(new(int)), sqlite3.SQLITE_READONLY_ROLLBACK)
	})
	run(t, v.crash, "rw", func(db *sql.DB) {
		check(t, db, state, "262144")
		check(t, db, "PRAGMA integrity_check", "ok")
	})
	if v.crash.files[journal] != nil {
		t.Fatal("hot journal remains")
	}
}

func TestJournalFull(t *testing.T) {
	v := seed(t)
	v.full = true
	run(t, v, "rw", func(db *sql.DB) {
		_, err := db.Exec(change)
		requireCode(t, err, sqlite3.SQLITE_FULL)
	})
	v.full = false
	run(t, v, "rw", func(db *sql.DB) { check(t, db, state, "262144"); check(t, db, "PRAGMA integrity_check", "ok") })
}

func TestFile(t *testing.T) {
	v := newVolume()
	f, _, err := v.Open(mainFile, vfs.OpenCreate|vfs.OpenMainDB|vfs.OpenReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err = f.WriteAt([]byte{1, 2}, 1); err != nil {
		t.Fatal(err)
	}
	if err = f.Truncate(2); err != nil {
		t.Fatal(err)
	}
	if err = f.Truncate(3); err != nil {
		t.Fatal(err)
	}
	var buf [4]byte
	if n, err := f.ReadAt(buf[:], 0); n != 3 || err != io.EOF || buf != [4]byte{0, 1, 0, 0} {
		t.Fatal(n, err, buf)
	}
}
