package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"

	"filippo.io/age"
	"pqfs/internal/sqlitev5"
)

func createV5(dest, source string, oldID *age.HybridIdentity, prompt promptFunc) error {
	if _, err := os.Lstat(dest); err == nil {
		return os.ErrExist
	} else if !os.IsNotExist(err) {
		return err
	}
	var src *volume
	if oldID != nil {
		st, err := os.Lstat(source)
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return errors.New("expected regular migration source")
		}
		lock, err := lockContainer(source)
		if err != nil {
			return err
		}
		defer lock.Close()
		src, err = load(source, oldID)
		if err != nil {
			return err
		}
		if src.tree.Version > 3 {
			return errors.New("expected separate-key source")
		}
	}
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		return err
	}
	identity, err := wrapIdentity(id, prompt)
	if err != nil {
		return err
	}
	return publishV5(dest, id, func(f *os.File) (err error) {
		db, err := sqlitev5.Create(f, id, identity)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, db.Close()) }()
		if src == nil {
			return nil
		}
		return importV5(db, src, src.tree.Root, 1, make([]byte, chunkSize))
	})
}

func importV5(db *sqlitev5.Session, src *volume, dir *entry, parent int64, buf []byte) error {
	for name, e := range dir.Children {
		id, err := db.Add(parent, name, e.Children != nil)
		if err != nil {
			return err
		}
		if e.Children != nil {
			if err = importV5(db, src, e, id, buf); err != nil {
				return err
			}
			continue
		}
		node := fileNode{src, e}
		for off := int64(0); off < e.size(); {
			n, errno := node.readLocked(buf, off)
			if errno != 0 {
				return errno
			}
			if n == 0 {
				return io.ErrUnexpectedEOF
			}
			if err = db.Write(id, buf[:n], off); err != nil {
				return err
			}
			off += int64(n)
		}
	}
	return nil
}

// Verify the completed destination before publishing its name.
func publishV5(path string, id *age.HybridIdentity, write func(*os.File) error) error {
	return atomicContainer(path, true, func(f *os.File) error {
		if err := write(f); err != nil {
			return err
		}
		db, err := sqlitev5.Open(f, id, true)
		if err != nil {
			return fmt.Errorf("verify new v5 container: %w", err)
		}
		return db.Close()
	})
}

func compactV5(f *os.File, dest string, id *age.HybridIdentity) error {
	identity, _, err := sqlitev5.Header(f)
	if err != nil {
		return err
	}
	db, err := sqlitev5.Open(f, id, true)
	if err != nil {
		return err
	}
	defer db.Close()
	return publishV5(dest, id, func(dst *os.File) error { return db.Compact(dst, id, identity) })
}

// Mirror the verified namespace for the existing mount adapters. Data
// stays in SQLite. Mutations change this cache only after commit.
func loadV5(path string, f *os.File, id *age.HybridIdentity, ro bool) (*volume, error) {
	db, err := sqlitev5.Open(f, id, ro)
	if err != nil {
		return nil, fmt.Errorf("open v5: %w", err)
	}
	nodes, err := db.Nodes()
	if err != nil {
		db.Close()
		return nil, err
	}
	root := &entry{ino: 1, Children: make(map[string]*entry)}
	v := &volume{path: path, id: id, tree: snapshot{Root: root, Version: 5}, last: uint64(len(nodes)) + 1, readOnly: ro, v5: db, dbBytes: db.DatabaseBytes()}
	entries := map[int64]*entry{1: root}
	for _, n := range nodes {
		e := &entry{ino: uint64(n.ID), Size: n.Size}
		if n.Dir {
			e.Children = make(map[string]*entry)
		}
		entries[n.ID] = e
	}
	for _, n := range nodes {
		p := entries[n.Parent]
		if p == nil || p.Children == nil || p.Children[n.Name] != nil {
			db.Close()
			return nil, errFormat
		}
		p.Children[n.Name] = entries[n.ID]
	}
	return v, nil
}

func loadMount(path string, id *age.HybridIdentity, ro bool) (*volume, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	var prefix [len(magic)]byte
	_, err = f.ReadAt(prefix[:], 0)
	if err != nil {
		f.Close()
		return nil, err
	}
	if string(prefix[:]) != sqlitev5.Magic {
		defer f.Close()
		return loadFile(path, f, id)
	}
	if !ro {
		f.Close()
		f, err = os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			return nil, err
		}
	}
	v, err := loadV5(path, f, id, ro)
	if err != nil {
		f.Close()
		return nil, err
	}
	v.backing = f
	return v, nil
}

func (v *volume) closeMount() error {
	if v.v5 == nil {
		return nil
	}
	return errors.Join(v.v5.Close(), v.backing.Close())
}

func (v *volume) v5Error(err error) syscall.Errno {
	if v.v5.Failed() {
		v.uncertain = true
		return syscall.EIO
	}
	return sqlitev5.Errno(err)
}

func (v *volume) release(e *entry) {
	e.opens--
	if e.opens == 0 {
		if v.v5 != nil {
			v.v5Error(v.v5.Release(int64(e.ino)))
		} else {
			e.unpin()
		}
	}
}

// Keep a replaced file reachable through existing handles until release.
func (v *volume) detachV5(e *entry, change func() error) syscall.Errno {
	pinned := e != nil && e.Children == nil && e.opens > 0
	if pinned {
		v.v5.Pin(int64(e.ino))
	}
	err := change()
	if err != nil && pinned {
		v.v5.CancelPin(int64(e.ino))
	}
	return v.v5Error(err)
}
