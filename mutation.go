package main

import (
	"errors"
	"log"
	"syscall"
	"time"
)

type fileNode struct {
	v *volume
	e *entry
}

// The caller holds the volume lock through both mutation and publication.
func (v *volume) commit(undo func()) syscall.Errno {
	if v.uncertain {
		undo()
		return syscall.EIO
	}
	generation := v.tree.Generation
	if err := v.save(false); err != nil {
		if v.uncertain {
			if generation == v.tree.Generation {
				undo()
			}
			log.Printf("metadata publication uncertain, remount required: %v", err)
			return syscall.EIO
		}
		undo()
		if errors.Is(err, syscall.ENOSPC) {
			return syscall.ENOSPC
		}
		log.Printf("save failed: %v", err)
		return syscall.EIO
	}
	return 0
}

func (n *fileNode) replace(data []byte) syscall.Errno {
	old := n.e.Data
	n.e.Data = data
	return n.v.commit(func() { n.e.Data = old })
}

func (n *fileNode) write(data []byte, off int64) (uint32, syscall.Errno) {
	n.v.Lock()
	defer n.v.finishRequest()
	return n.writeLocked(data, off)
}

func (n *fileNode) writeLocked(data []byte, off int64) (uint32, syscall.Errno) {
	if n.v.readOnly {
		return 0, syscall.EROFS
	}
	if n.e.Children != nil {
		return 0, syscall.EISDIR
	}
	if n.v.tree.Version >= 2 {
		if off < 0 || off > maxFileSize-int64(len(data)) {
			return 0, syscall.EFBIG
		}
		if len(data) == 0 {
			return 0, 0
		}
		if n.v.v5 != nil {
			if err := n.v.v5Error(n.v.v5.Write(int64(n.e.ino), data, off)); err != 0 {
				return 0, err
			}
			n.e.Size = max(n.e.Size, off+int64(len(data)))
			return uint32(len(data)), 0
		}
		if err := n.update(max(n.e.Size, off+int64(len(data))), off, data); err != 0 {
			return 0, err
		}
		return uint32(len(data)), 0
	}
	if off < 0 || off > int64(maxSnapshot-len(data)) {
		return 0, syscall.EFBIG
	}
	b := make([]byte, max(len(n.e.Data), int(off)+len(data)))
	copy(b, n.e.Data)
	copy(b[off:], data)
	if err := n.replace(b); err != 0 {
		return 0, err
	}
	return uint32(len(data)), 0
}

// Called under the volume lock so long operations count as activity through
// completion. The idle timer checks this timestamp only when it wakes.
func (v *volume) finishRequest() {
	if !v.lastActivity.IsZero() {
		v.lastActivity = time.Now()
	}
	v.Unlock()
}

// The caller holds the volume lock until it has registered any open handle.
func (n *fileNode) addLocked(name string, dir bool) (*entry, syscall.Errno) {
	if n.v.readOnly {
		return nil, syscall.EROFS
	}
	if !validName(name) {
		return nil, syscall.EINVAL
	}
	if n.e.Children == nil {
		return nil, syscall.ENOTDIR
	}
	if n.e.Children[name] != nil {
		return nil, syscall.EEXIST
	}
	var ino uint64
	if n.v.v5 != nil {
		id, err := n.v.v5.Add(int64(n.e.ino), name, dir)
		if errno := n.v.v5Error(err); errno != 0 {
			return nil, errno
		}
		ino = uint64(id)
	} else {
		n.v.last++
		ino = n.v.last
	}
	e := &entry{ino: ino}
	if dir {
		e.Children = make(map[string]*entry)
	}
	n.e.Children[name] = e
	if n.v.v5 != nil {
		return e, 0
	}
	if err := n.v.commit(func() { delete(n.e.Children, name) }); err != 0 {
		return nil, err
	}
	return e, 0
}

func (n *fileNode) remove(name string, dir bool) syscall.Errno {
	n.v.Lock()
	defer n.v.finishRequest()
	return n.removeLocked(name, dir)
}

func (n *fileNode) removeLocked(name string, dir bool) syscall.Errno {
	if n.v.readOnly {
		return syscall.EROFS
	}
	e := n.e.Children[name]
	if e == nil {
		return syscall.ENOENT
	}
	if dir && e.Children == nil {
		return syscall.ENOTDIR
	}
	if !dir && e.Children != nil {
		return syscall.EISDIR
	}
	if len(e.Children) > 0 {
		return syscall.ENOTEMPTY
	}
	if n.v.v5 != nil {
		err := n.v.detachV5(e, func() error { return n.v.v5.Remove(int64(n.e.ino), name, dir) })
		if err == 0 {
			delete(n.e.Children, name)
		}
		return err
	}
	if n.detach(e) != nil {
		return syscall.EIO
	}
	delete(n.e.Children, name)
	return n.v.commit(func() { e.unpin(); n.e.Children[name] = e })
}

// A driverless caller has no kernel to reject a move into a descendant.
func (e *entry) containsDir(target *entry) bool {
	if e == target {
		return true
	}
	for _, child := range e.Children {
		if child.Children != nil && child.containsDir(target) {
			return true
		}
	}
	return false
}

func (n *fileNode) rename(name string, p *fileNode, dest string, noReplace bool) syscall.Errno {
	n.v.Lock()
	defer n.v.finishRequest()
	return n.renameLocked(name, p, dest, noReplace)
}

func (n *fileNode) renameLocked(name string, p *fileNode, dest string, noReplace bool) syscall.Errno {
	if n.v.readOnly {
		return syscall.EROFS
	}
	if n.v != p.v {
		return syscall.EXDEV
	}
	if !validName(dest) {
		return syscall.EINVAL
	}
	src, old := n.e.Children[name], p.e.Children[dest]
	if src == nil {
		return syscall.ENOENT
	}
	if p.e.Children == nil {
		return syscall.ENOTDIR
	}
	if src.Children != nil && src.containsDir(p.e) {
		return syscall.EINVAL
	}
	if old != nil {
		if noReplace {
			return syscall.EEXIST
		}
		if src == old {
			return 0
		}
		if old.Children != nil && src.Children == nil {
			return syscall.EISDIR
		}
		if old.Children == nil && src.Children != nil {
			return syscall.ENOTDIR
		}
		if len(old.Children) > 0 {
			return syscall.ENOTEMPTY
		}
	}
	if n.v.v5 != nil {
		err := n.v.detachV5(old, func() error { return n.v.v5.Rename(int64(n.e.ino), name, int64(p.e.ino), dest, noReplace) })
		if err == 0 {
			delete(n.e.Children, name)
			p.e.Children[dest] = src
		}
		return err
	}
	if n.detach(old) != nil {
		return syscall.EIO
	}
	delete(n.e.Children, name)
	p.e.Children[dest] = src
	return n.v.commit(func() {
		old.unpin()
		n.e.Children[name] = src
		if old == nil {
			delete(p.e.Children, dest)
		} else {
			p.e.Children[dest] = old
		}
	})
}

func (n *fileNode) read(buf []byte, off int64) (int, syscall.Errno) {
	n.v.Lock()
	defer n.v.finishRequest()
	return n.readLocked(buf, off)
}

func (n *fileNode) readLocked(buf []byte, off int64) (int, syscall.Errno) {
	if n.e.Children != nil {
		return 0, syscall.EISDIR
	}
	if off < 0 {
		return 0, syscall.EINVAL
	}
	if n.v.v5 != nil {
		count, err := n.v.v5.Read(int64(n.e.ino), buf, off)
		return count, n.v.v5Error(err)
	}
	if n.v.tree.Version >= 2 {
		count, err := n.readChunks(buf, off)
		if err != nil {
			return 0, syscall.EIO
		}
		return count, 0
	}
	off = min(off, int64(len(n.e.Data)))
	size := copy(buf, n.e.Data[off:])
	return size, 0
}

func (n *fileNode) truncateLocked(size uint64) syscall.Errno {
	if n.v.readOnly {
		return syscall.EROFS
	}
	if n.e.Children != nil {
		return syscall.EISDIR
	}
	if n.v.tree.Version >= 2 {
		if size > maxFileSize {
			return syscall.EFBIG
		}
		if n.v.v5 != nil {
			err := n.v.v5Error(n.v.v5.Truncate(int64(n.e.ino), int64(size)))
			if err == 0 {
				n.e.Size = int64(size)
			}
			return err
		}
		if err := n.update(int64(size), 0, nil); err != 0 {
			return err
		}
	} else {
		if size > maxSnapshot {
			return syscall.EFBIG
		}
		b := make([]byte, size)
		copy(b, n.e.Data)
		if err := n.replace(b); err != 0 {
			return err
		}
	}
	return 0
}
