// Package sqlitev5 stores pqfs v5 in an authenticated, paged SQLite VFS.
// The caller owns the file and holds the sidecar lock for writable sessions.
package sqlitev5

import (
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"

	"filippo.io/age"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
	"modernc.org/sqlite/vfs"
)

type Session struct {
	t   *tree
	v   *volume
	reg *vfs.FS
}

func connect(v *volume, mode string) (*sql.DB, *vfs.FS, error) {
	name, reg, err := vfs.Register(v)
	if err != nil {
		return nil, nil, err
	}
	db, err := sql.Open("sqlite", "file:volume?vfs="+name+"&mode="+mode+"&_pragma=trusted_schema(OFF)&_pragma=synchronous(FULL)&_pragma=temp_store(MEMORY)&_pragma=mmap_size(0)&_pragma=foreign_keys(ON)")
	if err != nil {
		reg.Close()
		return nil, nil, err
	}
	db.SetMaxOpenConns(1)
	return db, reg, nil
}

// Reject unexpected database objects before inspecting or modifying content.
func checkDB(db *sql.DB) error {
	expected := map[string]bool{}
	for _, stmt := range strings.Split(schema, ";") {
		stmt = strings.TrimSpace(stmt)
		if strings.HasPrefix(stmt, "CREATE TABLE") {
			expected[stmt] = true
		}
	}
	rows, err := db.Query("SELECT sql FROM sqlite_schema WHERE name NOT IN ('sqlite_sequence','sqlite_autoindex_nodes_1')")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ddl string
		if err = rows.Scan(&ddl); err != nil {
			return err
		}
		if !expected[ddl] {
			return errors.New("unexpected v5 schema")
		}
		delete(expected, ddl)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(expected) != 0 {
		return errors.New("incomplete v5 schema")
	}
	var status string
	if err = db.QueryRow("PRAGMA integrity_check").Scan(&status); err != nil {
		return err
	}
	if status != "ok" {
		return errors.New("v5 database integrity check failed")
	}
	return nil
}

func start(v *volume, mode string) (*Session, error) {
	db, reg, err := connect(v, mode)
	if err != nil {
		return nil, err
	}
	if mode != "rwc" {
		err = checkDB(db)
	}
	var t *tree
	if err == nil {
		t, err = startTree(db, mode == "rwc", mode == "ro")
	}
	if err != nil {
		db.Close()
		reg.Close()
		var se *sqlite.Error
		if errors.As(err, &se) && se.Code() == sqlite3.SQLITE_READONLY_ROLLBACK {
			return nil, errors.New("v5 recovery required: preserve a copy and mount writable before retrying")
		}
		return nil, err
	}
	return &Session{t, v, reg}, nil
}

func Create(f *os.File, id *age.HybridIdentity, identity []byte) (*Session, error) {
	v, err := initialize(f, id, identity)
	if err != nil {
		return nil, err
	}
	return start(v, "rwc")
}
func Open(f *os.File, id *age.HybridIdentity, ro bool) (*Session, error) {
	_, wrapped, err := Header(f)
	if err != nil {
		return nil, err
	}
	v, err := openWithIdentity(f, id, wrapped)
	if err != nil {
		return nil, err
	}
	if ro {
		return start(v, "ro")
	}
	return start(v, "rw")
}
func (s *Session) Close() error {
	err := s.t.db.Close()
	return errors.Join(err, s.reg.Close())
}
func (s *Session) Failed() bool { return s.v.store.failed }

func Errno(err error) syscall.Errno {
	if err == nil {
		return 0
	}
	var e syscall.Errno
	if errors.As(err, &e) {
		return e
	}
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code()&255 == sqlite3.SQLITE_FULL {
		return syscall.ENOSPC
	}
	return syscall.EIO
}

type Node struct {
	ID, Parent int64
	Name       string
	Dir        bool
	Size       int64
}

func (s *Session) Nodes() ([]Node, error) {
	rows, err := s.t.db.Query("SELECT id,parent,name,dir,size FROM nodes WHERE parent IS NOT NULL")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var nodes []Node
	for rows.Next() {
		var n Node
		if err = rows.Scan(&n.ID, &n.Parent, &n.Name, &n.Dir, &n.Size); err != nil {
			return nil, err
		}
		if n.ID < 2 || n.Parent < 1 {
			return nil, fs.ErrInvalid
		}
		nodes = append(nodes, n)
	}
	return nodes, rows.Err()
}
func (s *Session) DatabaseBytes() int64 { return int64(s.v.store.sizes[0]) }
func (s *Session) Add(parent int64, name string, dir bool) (int64, error) {
	return s.t.add(parent, name, dir)
}
func (s *Session) Remove(parent int64, name string, dir bool) error {
	return s.t.remove(parent, name, dir)
}
func (s *Session) Rename(parent int64, name string, to int64, dest string, noReplace bool) error {
	return s.t.rename(parent, name, to, dest, noReplace)
}

// The mount adapter serializes operations and counts opens. Pin only
// around unlink or replacement, until the last OS handle is released.
func (s *Session) Pin(id int64) { s.t.pins[id]++ }
func (s *Session) Release(id int64) error {
	if s.t.pins[id] == 0 {
		return nil
	}
	return (&opened{tree: s.t, id: id}).close()
}
func (s *Session) Read(id int64, p []byte, off int64) (int, error) {
	n, err := (&opened{tree: s.t, id: id}).read(p, off)
	if err == io.EOF {
		err = nil
	}
	return n, err
}
func (s *Session) Write(id int64, p []byte, off int64) error {
	return (&opened{tree: s.t, id: id}).write(p, off)
}
func (s *Session) Truncate(id, size int64) error { return (&opened{tree: s.t, id: id}).truncate(size) }

// Rewrap copies ciphertext only. The caller verifies the source under lock.
func Rewrap(src, dst *os.File, identity []byte) error {
	_, wrapped, err := Header(src)
	if err != nil {
		return err
	}
	header, err := makeHeader(identity, wrapped)
	if err != nil {
		return err
	}
	st, err := src.Stat()
	if err != nil {
		return err
	}
	if _, err = dst.Write(header); err != nil {
		return err
	}
	_, err = io.CopyN(dst, io.NewSectionReader(src, record, st.Size()-record), st.Size()-record)
	return err
}

// Compact rebuilds only linked rows under a fresh data key. The caller
// supplies an exclusive temporary destination and holds the source lock.
func (s *Session) Compact(dst *os.File, id *age.HybridIdentity, identity []byte) (err error) {
	v, err := initialize(dst, id, identity)
	if err != nil {
		return err
	}
	out, err := start(v, "rwc")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	return out.t.change(func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE settings SET block_size=?", s.t.unit); err != nil {
			return err
		}
		nodes, err := s.t.db.Query(`WITH RECURSIVE linked(id) AS (
 SELECT 1 UNION ALL SELECT n.id FROM nodes n JOIN linked l ON n.parent=l.id)
 SELECT n.id,n.parent,n.name,n.dir,n.size FROM linked l JOIN nodes n ON n.id=l.id WHERE n.id<>1`)
		if err != nil {
			return err
		}
		defer nodes.Close()
		if _, err = tx.Exec("PRAGMA defer_foreign_keys=ON"); err != nil {
			return err
		}
		for nodes.Next() {
			var n Node
			if err = nodes.Scan(&n.ID, &n.Parent, &n.Name, &n.Dir, &n.Size); err != nil {
				return err
			}
			if _, err = tx.Exec("INSERT INTO nodes VALUES(?,?,?,?,?)", n.ID, n.Parent, n.Name, n.Dir, n.Size); err != nil {
				return err
			}
		}
		if err = nodes.Err(); err != nil {
			return err
		}
		blocks, err := s.t.db.Query("SELECT inode,part,data FROM blocks JOIN nodes ON nodes.id=blocks.inode WHERE parent IS NOT NULL")
		if err != nil {
			return err
		}
		defer blocks.Close()
		for blocks.Next() {
			var inode, part int64
			var data sql.RawBytes
			if err = blocks.Scan(&inode, &part, &data); err != nil {
				return err
			}
			if _, err = tx.Exec("INSERT INTO blocks VALUES(?,?,?)", inode, part, data); err != nil {
				return err
			}
		}
		return blocks.Err()
	})
}
func (s *Session) CancelPin(id int64) { delete(s.t.pins, id) }
