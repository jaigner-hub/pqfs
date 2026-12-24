package sqlitev5

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"pqfs/internal/hostfile"

	sqlite3 "modernc.org/sqlite/lib"
)

func fixture(t testing.TB) (*os.File, []byte, *volume) {
	t.Helper()
	f, err := hostfile.CreatePrivate(filepath.Join(t.TempDir(), "scratch"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	// Keep a fixed-length text passphrase for the worker pipe.
	pass := []byte((rand.Text() + rand.Text())[:32])
	t.Cleanup(func() { clear(pass) })
	v, err := createScratch(f, pass)
	if err != nil {
		t.Fatal(err)
	}
	return f, pass, v
}

func TestLockedLayout(t *testing.T) {
	for _, tc := range []struct {
		rows, size int
		want       string
	}{{1, 65536, "1"}, {64, 1024, "64"}} {
		f, pass, v := fixture(t)
		run(t, v, "rwc", func(db *sql.DB) {
			tr := session(t, db, true, false)
			for i := range tc.rows {
				name := "private-test-name-" + strconv.Itoa(i)
				addNode(t, tr, rootID, name, false)
				h := openNode(t, tr, rootID, name)
				must(t, h.write(make([]byte, tc.size), 0))
				must(t, h.close())
			}
		})
		locked, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		if len(locked) != bucket {
			t.Fatal("different capacity", len(locked))
		}
		marker := []byte("age-encryption.org/v1")
		if bytes.Count(locked[:record], marker) != 2 || bytes.Contains(locked[record:], marker) {
			t.Fatal("unexpected age boundaries")
		}
		for _, tag := range [][]byte{[]byte("private-test-name-"), []byte("SQLite format 3"), []byte("CREATE TABLE nodes"), []byte("AGE-SECRET-KEY"), make([]byte, sector)} {
			if bytes.Contains(locked, tag) {
				t.Fatal("visible marker or unfilled sector")
			}
		}
		wrong := bytes.Clone(pass)
		wrong[0] ^= 1
		_, err = openScratch(f, wrong)
		clear(wrong)
		if err == nil {
			t.Fatal("wrong password accepted")
		}
		v, err = openScratch(f, pass)
		if err != nil {
			t.Fatal(err)
		}
		run(t, v, "ro", func(db *sql.DB) { check(t, db, "SELECT count(*) FROM nodes WHERE dir=0", tc.want) })
		// Flip the final authenticated byte of each age stream in turn.
		pos := len(Magic)
		for range 2 {
			pos += 4 + int(order.Uint32(locked[pos:]))
			for _, mask := range []byte{1, 0} {
				if _, err = f.WriteAt([]byte{locked[pos-1] ^ mask}, int64(pos-1)); err != nil {
					t.Fatal(err)
				}
				if mask != 0 {
					if _, err = openScratch(f, pass); err == nil {
						t.Fatal("damaged envelope accepted")
					}
				}
			}
		}
	}
}

func TestBucketGrowth(t *testing.T) {
	f, pass, v := fixture(t)
	run(t, v, "rwc", func(db *sql.DB) {
		execSQL(t, db, "CREATE TABLE chunks(id INTEGER PRIMARY KEY,data BLOB); INSERT INTO chunks VALUES(1,zeroblob(1200000))")
	})
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() < 2*bucket || st.Size()%bucket != 0 {
		t.Fatal(st.Size())
	}
	v, err = openScratch(f, pass)
	if err != nil {
		t.Fatal(err)
	}
	run(t, v, "ro", func(db *sql.DB) { check(t, db, "SELECT data=zeroblob(1200000) FROM chunks", "1") })
}

func TestScratchWorker(t *testing.T) {
	mode := os.Getenv("PQFS_SQLITE_TEST_CHILD")
	if mode != "pending" && mode != "committed" && mode != "orphan" && mode != "exchange" {
		t.Skip("subprocess only")
	}
	pass := make([]byte, 32)
	defer clear(pass)
	if _, err := io.ReadFull(os.Stdin, pass); err != nil {
		t.Fatal(err)
	}
	must(t, withLockedScratch("scratch", true, func(f *os.File) error {
		v, err := openScratch(f, pass)
		if err != nil {
			t.Fatal(err)
		}
		run(t, v, "rw", func(db *sql.DB) {
			switch mode {
			case "exchange":
				tr := session(t, db, false, false)
				h := openNode(t, tr, rootID, "source")
				expectRead(t, h, chunkSize-1, []byte{1, 2})
				must(t, tr.rename(rootID, "source", rootID, "updated", false))
				must(t, h.write([]byte{3}, chunkSize+1))
				must(t, h.close())
				return
			case "orphan":
				tr := session(t, db, false, false)
				h := openNode(t, tr, rootID, "temporary")
				must(t, tr.remove(rootID, "temporary", false))
				must(t, h.write([]byte{8}, 0))
			default:
				execSQL(t, db, "PRAGMA cache_size=5; BEGIN; UPDATE chunks SET data=zeroblob(524288)")
				if mode == "committed" {
					execSQL(t, db, "COMMIT")
				}
			}
			if _, err := os.Stdout.Write([]byte{42}); err != nil {
				t.Fatal(err)
			}
			var wait [1]byte
			os.Stdin.Read(wait[:])
		})
		return nil
	}))
}

func TestKilledWorker(t *testing.T) {
	for _, mode := range []string{"pending", "committed", "orphan"} {
		t.Run(mode, func(t *testing.T) {
			f, pass, v := fixture(t)
			run(t, v, "rwc", func(db *sql.DB) {
				if mode == "orphan" {
					addNode(t, session(t, db, true, false), rootID, "temporary", false)
					return
				}
				execSQL(t, db, "CREATE TABLE chunks(id INTEGER PRIMARY KEY,data BLOB); INSERT INTO chunks VALUES(1,zeroblob(262144))")
			})
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestScratchWorker$")
			cmd.Dir = filepath.Dir(f.Name())
			cmd.Env = append(os.Environ(), "PQFS_SQLITE_TEST_CHILD="+mode)
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err = cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if cmd.ProcessState == nil {
					cmd.Process.Kill()
					cmd.Wait()
				}
			}()
			if _, err = in.Write(pass); err != nil {
				t.Fatal(err)
			}
			var ready [1]byte
			if _, err = io.ReadFull(out, ready[:]); err != nil || ready[0] != 42 {
				t.Fatal("worker failed to reach checkpoint", err)
			}
			if err := withLockedScratch(f.Name(), false, func(*os.File) error { return nil }); err == nil {
				t.Fatal("worker lock missing")
			}
			if err = cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			if cmd.Wait() == nil {
				t.Fatal("worker exited normally")
			}
			must(t, withLockedScratch(f.Name(), false, func(*os.File) error { return nil }))
			disk, err := os.OpenFile(f.Name(), os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer disk.Close()
			v, err = openScratch(disk, pass)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "orphan" {
				run(t, v, "ro", func(db *sql.DB) {
					tr := session(t, db, false, true)
					names, err := tr.list(rootID)
					must(t, err)
					if len(names) != 0 {
						t.Fatal("unlinked file visible")
					}
					check(t, db, "SELECT count(*) FROM blocks", "1")
				})
				run(t, v, "rw", func(db *sql.DB) { session(t, db, false, false) })
				v, err = openScratch(disk, pass)
				must(t, err)
				run(t, v, "ro", func(db *sql.DB) {
					check(t, db, "SELECT count(*) FROM nodes", "1")
					check(t, db, "SELECT count(*) FROM blocks", "0")
				})
				return
			}
			want := "524288"
			if mode == "pending" {
				want = "262144"
				if v.files[journal] == nil {
					t.Fatal("expected persisted rollback journal")
				}
				run(t, v, "ro", func(db *sql.DB) {
					requireCode(t, db.QueryRow(state).Scan(new(int)), sqlite3.SQLITE_READONLY_ROLLBACK)
				})
			}
			run(t, v, "rw", func(db *sql.DB) { check(t, db, state, want); check(t, db, "PRAGMA integrity_check", "ok") })
			v, err = openScratch(disk, pass)
			if err != nil {
				t.Fatal(err)
			}
			run(t, v, "ro", func(db *sql.DB) { check(t, db, state, want) })
		})
	}
}
