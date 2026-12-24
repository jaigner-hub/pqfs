package sqlitev5

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"os"
	"testing"

	"filippo.io/age"
	"pqfs/internal/hostfile"
)

// Ownership covers opening, authentication, SQLite shutdown and any
// replacement. Callers must not keep handles past the callback.
func withLockedScratch(path string, writable bool, fn func(*os.File) error) error {
	lock, err := hostfile.LockContainer(path)
	if err != nil {
		return err
	}
	defer lock.Close()
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fs.ErrInvalid
	}
	f, err := hostfile.OpenForReplacement(path, writable)
	if err != nil {
		return err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, actual) {
		return fs.ErrInvalid
	}
	return fn(f)
}

func changeScratchPassword(path string, old, next, confirm []byte) error {
	return withLockedScratch(path, false, func(src *os.File) error {
		if len(next) == 0 || !bytes.Equal(next, confirm) {
			return fs.ErrInvalid
		}
		id, wrapped, err := unlockHeader(src, old)
		if err != nil {
			return err
		}
		v, err := openWithIdentity(src, id, wrapped)
		if err != nil {
			return err
		}
		// Never modify the source to recover an interrupted transaction here.
		if v.files[journal] != nil {
			return errors.New("reopen writable for recovery first")
		}
		if err = withDB(v, "ro", func(db *sql.DB) error {
			var result string
			if err := db.QueryRow("PRAGMA integrity_check").Scan(&result); err != nil {
				return err
			}
			if result != "ok" {
				return fs.ErrInvalid
			}
			_, err := startTree(db, false, true)
			return err
		}); err != nil {
			return err
		}
		pw, err := age.NewScryptRecipient(string(next))
		if err != nil {
			return err
		}
		pw.SetWorkFactor(testWorkFactor)
		secret := []byte(id.String())
		defer clear(secret)
		identity, err := wrap(pw, secret)
		if err != nil {
			return err
		}
		header, err := makeHeader(identity, wrapped)
		if err != nil {
			return err
		}
		info, err := src.Stat()
		if err != nil {
			return err
		}
		return hostfile.AtomicContainer(path, false, func(dst *os.File) error {
			if _, err := dst.Write(header); err != nil {
				return err
			}
			_, err := io.CopyN(dst, io.NewSectionReader(src, record, info.Size()-record), info.Size()-record)
			return err
		})
	})
}

func TestScratchPassword(t *testing.T) {
	f, pass, v := fixture(t)
	path := f.Name()
	withTreeFile(t, v, chunkSize, func(h treeFile) { must(t, h.write([]byte{1, 2}, chunkSize-1)) })
	oldID, oldKey, err := unlockHeader(f, pass)
	must(t, err)
	must(t, f.Close())
	before, err := os.ReadFile(path)
	must(t, err)
	next := make([]byte, 32)
	rand.Read(next)
	defer clear(next)
	must(t, withLockedScratch(path, false, func(*os.File) error {
		if err := changeScratchPassword(path, pass, next, next); err == nil {
			t.Fatal("locked password change succeeded")
		}
		return nil
	}))
	for _, args := range [][3][]byte{{next, next, next}, {pass, next, pass}, {pass, nil, nil}} {
		if changeScratchPassword(path, args[0], args[1], args[2]) == nil {
			t.Fatal("invalid password change succeeded")
		}
	}
	same, err := os.ReadFile(path)
	must(t, err)
	if !bytes.Equal(before, same) {
		t.Fatal("failed change mutated source")
	}
	must(t, changeScratchPassword(path, pass, next, next))
	after, err := os.ReadFile(path)
	must(t, err)
	if !bytes.Equal(before[record:], after[record:]) {
		t.Fatal("payload changed")
	}
	must(t, withLockedScratch(path, false, func(src *os.File) error {
		if _, err := openScratch(src, pass); err == nil {
			t.Fatal("old passphrase accepted")
		}
		id, key, err := unlockHeader(src, next)
		must(t, err)
		if oldID.Recipient().String() != id.Recipient().String() || !bytes.Equal(oldKey, key) {
			t.Fatal("key material changed")
		}
		v, err := openScratch(src, next)
		must(t, err)
		run(t, v, "ro", func(db *sql.DB) {
			tr := session(t, db, false, true)
			h := openNode(t, tr, rootID, "source")
			expectRead(t, h, chunkSize-1, []byte{1, 2})
			must(t, h.close())
		})
		return nil
	}))
}

func TestPasswordCorruptSource(t *testing.T) {
	f, pass, v := fixture(t)
	withTreeFile(t, v, chunkSize, func(h treeFile) { must(t, h.write([]byte{9}, 0)) })
	off := int64(v.store.pages[0][0].slot+1) * record
	var b [1]byte
	_, err := f.ReadAt(b[:], off)
	must(t, err)
	b[0] ^= 1
	_, err = f.WriteAt(b[:], off)
	must(t, err)
	must(t, f.Close())
	before, err := os.ReadFile(f.Name())
	must(t, err)
	if changeScratchPassword(f.Name(), pass, pass[:16], pass[:16]) == nil {
		t.Fatal("corrupt file accepted")
	}
	after, err := os.ReadFile(f.Name())
	must(t, err)
	if !bytes.Equal(before, after) {
		t.Fatal("corrupt source modified")
	}
}
