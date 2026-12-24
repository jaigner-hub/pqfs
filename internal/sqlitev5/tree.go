package sqlitev5

import (
	"database/sql"
	"errors"
	"io"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"
)

const chunkSize = 16 << 10
const rootID int64 = 1

// One name per linked inode. A null parent marks root or an open,
// unlinked file. Never reuse an inode number within a session.
const schema = `
CREATE TABLE settings(id INTEGER PRIMARY KEY CHECK(id=1),block_size INTEGER NOT NULL) STRICT;
CREATE TABLE nodes(
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 parent INTEGER REFERENCES nodes(id),
 name TEXT,
 dir INTEGER NOT NULL CHECK(dir IN (0,1)),
 size INTEGER NOT NULL DEFAULT 0 CHECK(size BETWEEN 0 AND 4294967296),
 UNIQUE(parent,name),
 CHECK((parent IS NULL)=(name IS NULL)),
 CHECK(dir=0 OR size=0)
) STRICT;
INSERT INTO nodes(id,dir) VALUES(1,1);
CREATE TABLE blocks(
 inode INTEGER REFERENCES nodes(id) ON DELETE CASCADE,
 part INTEGER CHECK(part BETWEEN 0 AND 1048575),
 data BLOB NOT NULL CHECK(length(data) BETWEEN 1 AND 262144),
 PRIMARY KEY(inode,part)
) STRICT, WITHOUT ROWID;`

type tree struct {
	mu   sync.Mutex // separate from the VFS lock acquired inside SQLite
	db   *sql.DB
	ro   bool
	unit int64
	pins map[int64]int
}

func startTree(db *sql.DB, create, ro bool) (*tree, error) {
	return startSizedTree(db, create, ro, chunkSize)
}
func startSizedTree(db *sql.DB, create, ro bool, size int64) (*tree, error) {
	t := &tree{unit: size, db: db, ro: ro, pins: make(map[int64]int)}
	if create && ro {
		return nil, syscall.EROFS
	}
	if !create {
		if err := db.QueryRow("SELECT block_size FROM settings WHERE id=1").Scan(&t.unit); err != nil {
			return nil, err
		}
	}
	switch t.unit {
	case 4096, 16384, 65536, 262144:
	default:
		return nil, syscall.EINVAL
	}
	if !create {
		if err := validateTree(db); err != nil {
			return nil, err
		}
	}
	if !ro {
		err := t.change(func(tx *sql.Tx) error {
			if create {
				if _, err := tx.Exec(schema); err != nil {
					return err
				}
				_, err := tx.Exec("INSERT INTO settings VALUES(1,?)", t.unit)
				return err
			}
			// Only run after exclusive ownership, before accepting handles.
			_, err := tx.Exec("DELETE FROM nodes WHERE parent IS NULL AND id<>1 AND dir=0")
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return t, nil
}

// Validate before orphan cleanup. Only detached regular files may be
// unreachable, and regular files cannot own children.
func validateTree(db *sql.DB) error {
	var ok bool
	err := db.QueryRow(`WITH RECURSIVE live(id,dir,depth) AS (
 SELECT id,dir,0 FROM nodes WHERE id=1 AND parent IS NULL AND dir=1
 UNION ALL SELECT n.id,n.dir,l.depth+1 FROM nodes n JOIN live l
 ON n.parent=l.id WHERE l.dir=1 AND l.depth<128
 ) SELECT EXISTS(SELECT 1 FROM live)
 AND (SELECT count(*) FROM live)=(SELECT count(*) FROM nodes WHERE id=1 OR parent IS NOT NULL OR dir=1)
 AND NOT EXISTS(SELECT 1 FROM blocks b CROSS JOIN settings s LEFT JOIN nodes n ON n.id=b.inode
 WHERE n.id IS NULL OR n.dir OR length(b.data)>s.block_size OR b.part*s.block_size+length(b.data)>n.size)`).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return syscall.EINVAL
	}
	rows, err := db.Query("SELECT name FROM nodes WHERE parent IS NOT NULL")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if !validName(name) {
			return syscall.EINVAL
		}
	}
	return rows.Err()
}

// A new child has height zero. A moved subtree must fit in its entirety.
func placement(tx *sql.Tx, parent, moving int64) error {
	if err := directory(tx, parent); err != nil {
		return err
	}
	var depth int
	var cycle bool
	err := tx.QueryRow(`WITH RECURSIVE ancestors(id) AS (
 SELECT ? UNION SELECT parent FROM nodes JOIN ancestors ON nodes.id=ancestors.id
 ) SELECT count(id),EXISTS(SELECT 1 FROM ancestors WHERE id=?) FROM ancestors`, parent, moving).Scan(&depth, &cycle)
	if err != nil {
		return err
	}
	if cycle {
		return syscall.EINVAL
	}
	var height int
	if moving != 0 {
		err = tx.QueryRow(`WITH RECURSIVE subtree(id,d) AS (
 SELECT ?,0 UNION ALL SELECT n.id,s.d+1 FROM nodes n JOIN subtree s ON n.parent=s.id
 ) SELECT max(d) FROM subtree`, moving).Scan(&height)
		if err != nil {
			return err
		}
	}
	if depth+height > 128 {
		return syscall.EINVAL
	}
	return nil
}

// Callers hold mu for the whole operation once the session is published.
func (t *tree) change(fn func(*sql.Tx) error) error {
	if t.ro {
		return syscall.EROFS
	}
	tx, err := t.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

type queryer interface{ QueryRow(string, ...any) *sql.Row }

func validName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= 255 && utf8.ValidString(name) && !strings.ContainsAny(name, "/\x00")
}

func lookup(q queryer, parent int64, name string) (int64, bool, error) {
	if !validName(name) {
		return 0, false, syscall.EINVAL
	}
	var id int64
	var dir bool
	err := q.QueryRow("SELECT id,dir FROM nodes WHERE parent=? AND name=?", parent, name).Scan(&id, &dir)
	if errors.Is(err, sql.ErrNoRows) {
		err = syscall.ENOENT
	}
	return id, dir, err
}

func directory(q queryer, id int64) error {
	var dir bool
	err := q.QueryRow("SELECT dir FROM nodes WHERE id=?", id).Scan(&dir)
	if err == sql.ErrNoRows {
		return syscall.ENOENT
	}
	if err != nil {
		return err
	}
	if !dir {
		return syscall.ENOTDIR
	}
	return nil
}

func (t *tree) add(parent int64, name string, dir bool) (int64, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var id int64
	err := t.change(func(tx *sql.Tx) error {
		if err := placement(tx, parent, 0); err != nil {
			return err
		}
		_, _, err := lookup(tx, parent, name)
		if err == nil {
			return syscall.EEXIST
		}
		if err != syscall.ENOENT {
			return err
		}
		return tx.QueryRow("INSERT INTO nodes(parent,name,dir) VALUES(?,?,?) RETURNING id", parent, name, dir).Scan(&id)
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func (t *tree) list(parent int64) ([]string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := directory(t.db, parent); err != nil {
		return nil, err
	}
	rows, err := t.db.Query("SELECT name FROM nodes WHERE parent=? ORDER BY name", parent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func (t *tree) detach(tx *sql.Tx, id int64, dir, wantDir bool) error {
	if dir && !wantDir {
		return syscall.EISDIR
	}
	if !dir && wantDir {
		return syscall.ENOTDIR
	}
	if dir {
		var busy bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM nodes WHERE parent=?)", id).Scan(&busy); err != nil {
			return err
		}
		if busy {
			return syscall.ENOTEMPTY
		}
	}
	if t.pins[id] != 0 {
		_, err := tx.Exec("UPDATE nodes SET parent=NULL,name=NULL WHERE id=?", id)
		return err
	}
	_, err := tx.Exec("DELETE FROM nodes WHERE id=?", id)
	return err
}

func (t *tree) remove(parent int64, name string, dir bool) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.change(func(tx *sql.Tx) error {
		id, isDir, err := lookup(tx, parent, name)
		if err != nil {
			return err
		}
		return t.detach(tx, id, isDir, dir)
	})
}

func (t *tree) rename(parent int64, name string, to int64, dest string, noReplace bool) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.change(func(tx *sql.Tx) error {
		id, dir, err := lookup(tx, parent, name)
		if err != nil {
			return err
		}
		if err = placement(tx, to, id); err != nil {
			return err
		}
		old, isDir, err := lookup(tx, to, dest)
		if err == nil {
			if noReplace {
				return syscall.EEXIST
			}
			if old == id {
				return nil
			}
			if err = t.detach(tx, old, isDir, dir); err != nil {
				return err
			}
		} else if err != syscall.ENOENT {
			return err
		}
		_, err = tx.Exec("UPDATE nodes SET parent=?,name=? WHERE id=?", to, dest, id)
		return err
	})
}

type opened struct {
	*tree
	id     int64
	closed bool
}

func (t *tree) open(parent int64, name string) (*opened, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	id, dir, err := lookup(t.db, parent, name)
	if err != nil {
		return nil, err
	}
	if dir {
		return nil, syscall.EISDIR
	}
	t.pins[id]++
	return &opened{tree: t, id: id}, nil
}

func (h *opened) close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return syscall.EBADF
	}
	h.closed = true
	h.pins[h.id]--
	if h.pins[h.id] != 0 {
		return nil
	}
	delete(h.pins, h.id)
	if h.ro {
		return nil
	}
	_, err := h.db.Exec("DELETE FROM nodes WHERE id=? AND parent IS NULL", h.id)
	return err
}

// Missing rows and short block tails represent zeros.
func (h *opened) block(q queryer, i int64) ([]byte, error) {
	var b []byte
	err := q.QueryRow("SELECT data FROM blocks WHERE inode=? AND part=?", h.id, i).Scan(&b)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return b, err
}

func (h *opened) read(p []byte, off int64) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return 0, syscall.EBADF
	}
	if off < 0 {
		return 0, syscall.EINVAL
	}
	var size int64
	if err := h.db.QueryRow("SELECT size FROM nodes WHERE id=?", h.id).Scan(&size); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if off >= size {
		return 0, io.EOF
	}
	n := int(min(int64(len(p)), size-off))
	end := off + int64(n)
	firstPart, lastPart := off/h.unit, (end-1)/h.unit
	if firstPart == lastPart {
		data, err := h.block(h.db, firstPart)
		if err != nil {
			return 0, err
		}
		clear(p[:n])
		if start := off % h.unit; start < int64(len(data)) {
			copy(p[:n], data[start:])
		}
		if n < len(p) {
			return n, io.EOF
		}
		return n, nil
	}
	rows, err := h.db.Query("SELECT part,data FROM blocks WHERE inode=? AND part BETWEEN ? AND ? ORDER BY part", h.id, firstPart, lastPart)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	// Missing blocks and truncated tails must read as zeros. Copy each
	// borrowed BLOB before advancing to the next SQLite row.
	clear(p[:n])
	for rows.Next() {
		var part int64
		var data sql.RawBytes
		if err := rows.Scan(&part, &data); err != nil {
			return 0, err
		}
		start := part * h.unit
		first := max(off, start)
		last := min(end, start+int64(len(data)))
		if last > first {
			copy(p[first-off:last-off], data[first-start:last-start])
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (h *opened) write(p []byte, off int64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return syscall.EBADF
	}
	if off < 0 || off > 1<<32-int64(len(p)) {
		return syscall.EFBIG
	}
	return h.change(func(tx *sql.Tx) error {
		if len(p) == 0 {
			return nil
		}
		for len(p) > 0 {
			i, start := off/h.unit, int(off%h.unit)
			n := min(len(p), int(h.unit)-start)
			b, err := h.block(tx, i)
			if err != nil {
				return err
			}
			if len(b) < start+n {
				b = append(b, make([]byte, start+n-len(b))...)
			}
			copy(b[start:], p[:n])
			if _, err = tx.Exec("INSERT OR REPLACE INTO blocks VALUES(?,?,?)", h.id, i, b); err != nil {
				return err
			}
			off += int64(n)
			p = p[n:]
		}
		_, err := tx.Exec("UPDATE nodes SET size=max(size,?) WHERE id=?", off, h.id)
		return err
	})
}

func (h *opened) truncate(size int64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return syscall.EBADF
	}
	if size < 0 || size > 1<<32 {
		return syscall.EFBIG
	}
	return h.change(func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM blocks WHERE inode=? AND part>=?", h.id, (size+h.unit-1)/h.unit); err != nil {
			return err
		}
		if tail := size % h.unit; tail != 0 {
			if _, err := tx.Exec("UPDATE blocks SET data=substr(data,1,?) WHERE inode=? AND part=? AND length(data)>?", tail, h.id, size/h.unit, tail); err != nil {
				return err
			}
		}
		_, err := tx.Exec("UPDATE nodes SET size=? WHERE id=?", size, h.id)
		return err
	})
}
