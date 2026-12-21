package main

import (
	"context"
	"errors"
	"log"
	"time"

	"syscall"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

type node struct {
	fs.Inode
	v *volume
	e *entry
}

func (e *entry) mode() uint32 {
	if e.Children != nil {
		return syscall.S_IFDIR | 0700
	}
	return syscall.S_IFREG | 0600
}

func (n *node) Getattr(ctx context.Context, h fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	n.v.Lock()
	defer n.v.finishRequest()
	out.Mode = n.e.mode()
	out.Size = uint64(n.e.size())
	return 0
}

func (n *node) child(ctx context.Context, e *entry, out *fuse.EntryOut) *fs.Inode {
	out.Mode = e.mode()
	out.Size = uint64(e.size())
	return n.NewInode(ctx, &node{v: n.v, e: e}, fs.StableAttr{Mode: e.mode() & syscall.S_IFMT, Ino: e.ino})
}

func (n *node) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	n.v.Lock()
	defer n.v.finishRequest()
	e := n.e.Children[name]
	if e == nil {
		return nil, syscall.ENOENT
	}
	return n.child(ctx, e, out), 0
}

func (n *node) Readdir(ctx context.Context) (fs.DirStream, syscall.Errno) {
	n.v.Lock()
	defer n.v.finishRequest()
	var list []fuse.DirEntry
	for name, e := range n.e.Children {
		list = append(list, fuse.DirEntry{Name: name, Mode: e.mode(), Ino: e.ino})
	}
	return fs.NewListDirStream(list), 0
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

func (n *node) add(ctx context.Context, name string, dir bool, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	n.v.Lock()
	defer n.v.finishRequest()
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
	n.v.last++
	e := &entry{ino: n.v.last}
	if dir {
		e.Children = make(map[string]*entry)
	}
	n.e.Children[name] = e
	if err := n.v.commit(func() { delete(n.e.Children, name) }); err != 0 {
		return nil, err
	}
	if !dir {
		e.opens++
	}
	return n.child(ctx, e, out), 0
}

func (n *node) Create(ctx context.Context, name string, flags, mode uint32, out *fuse.EntryOut) (*fs.Inode, fs.FileHandle, uint32, syscall.Errno) {
	child, err := n.add(ctx, name, false, out)
	if err != 0 {
		return nil, nil, 0, err
	}
	return child, struct{}{}, fuse.FOPEN_DIRECT_IO, 0
}

func (n *node) Mkdir(ctx context.Context, name string, mode uint32, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	return n.add(ctx, name, true, out)
}

func (n *node) remove(name string, dir bool) syscall.Errno {
	n.v.Lock()
	defer n.v.finishRequest()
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
	if n.detach(e) != nil {
		return syscall.EIO
	}
	delete(n.e.Children, name)
	return n.v.commit(func() { e.unpin(); n.e.Children[name] = e })
}
func (n *node) Unlink(ctx context.Context, name string) syscall.Errno { return n.remove(name, false) }
func (n *node) Rmdir(ctx context.Context, name string) syscall.Errno  { return n.remove(name, true) }

func (n *node) Rename(ctx context.Context, name string, parent fs.InodeEmbedder, dest string, flags uint32) syscall.Errno {
	n.v.Lock()
	defer n.v.finishRequest()
	if n.v.readOnly {
		return syscall.EROFS
	}
	if flags > 1 {
		return syscall.ENOTSUP
	}
	if !validName(dest) {
		return syscall.EINVAL
	}
	p := parent.(*node)
	src, old := n.e.Children[name], p.e.Children[dest]
	if src == nil {
		return syscall.ENOENT
	}
	if p.e.Children == nil {
		return syscall.ENOTDIR
	}
	if old != nil {
		if flags == 1 {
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

func (n *node) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	n.v.Lock()
	defer n.v.finishRequest()
	if n.v.readOnly && flags&(syscall.O_ACCMODE|syscall.O_TRUNC) != 0 {
		return nil, 0, syscall.EROFS
	}
	n.e.opens++
	return struct{}{}, fuse.FOPEN_DIRECT_IO, 0
}

func (n *node) Release(ctx context.Context, h fs.FileHandle) syscall.Errno {
	n.v.Lock()
	defer n.v.finishRequest()
	n.e.opens--
	if n.e.opens == 0 {
		n.e.unpin()
	}
	return 0
}

func (n *node) Read(ctx context.Context, h fs.FileHandle, buf []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	n.v.Lock()
	defer n.v.finishRequest()
	if off < 0 {
		return nil, syscall.EINVAL
	}
	if n.v.tree.Version >= 2 {
		count, err := n.readChunks(buf, off)
		if err != nil {
			return nil, syscall.EIO
		}
		return fuse.ReadResultData(buf[:count]), 0
	}
	off = min(off, int64(len(n.e.Data)))
	size := copy(buf, n.e.Data[off:])
	return fuse.ReadResultData(buf[:size]), 0
}

func (n *node) replace(data []byte) syscall.Errno {
	old := n.e.Data
	n.e.Data = data
	return n.v.commit(func() { n.e.Data = old })
}

func (n *node) Write(ctx context.Context, h fs.FileHandle, data []byte, off int64) (uint32, syscall.Errno) {
	n.v.Lock()
	defer n.v.finishRequest()
	if n.v.readOnly {
		return 0, syscall.EROFS
	}
	if n.v.tree.Version >= 2 {
		if off < 0 || off > maxFileSize-int64(len(data)) {
			return 0, syscall.EFBIG
		}
		if len(data) == 0 {
			return 0, 0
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

func (n *node) Setattr(ctx context.Context, h fs.FileHandle, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	n.v.Lock()
	defer n.v.finishRequest()
	if n.v.readOnly {
		return syscall.EROFS
	}
	if size, ok := in.GetSize(); ok {
		if n.e.Children != nil {
			return syscall.EISDIR
		}
		if n.v.tree.Version >= 2 {
			if size > maxFileSize {
				return syscall.EFBIG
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
	}
	out.Mode = n.e.mode()
	out.Size = uint64(n.e.size())
	return 0
}
func (n *node) Fsync(ctx context.Context, h fs.FileHandle, flags uint32) syscall.Errno {
	n.v.Lock()
	defer n.v.finishRequest()
	if n.v.uncertain {
		return syscall.EIO
	}
	return 0
}

// Called under the volume lock so long operations count as activity through
// completion. The idle timer checks this timestamp only when it wakes.
func (v *volume) finishRequest() {
	if !v.lastActivity.IsZero() {
		v.lastActivity = time.Now()
	}
	v.Unlock()
}
