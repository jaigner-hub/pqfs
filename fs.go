//go:build linux

package main

import (
	"context"
	"syscall"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

type node struct {
	fs.Inode
	fileNode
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
	return n.NewInode(ctx, &node{fileNode: fileNode{v: n.v, e: e}}, fs.StableAttr{Mode: e.mode() & syscall.S_IFMT, Ino: e.ino})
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

func (n *node) add(ctx context.Context, name string, dir bool, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	n.v.Lock()
	defer n.v.finishRequest()
	e, err := n.addLocked(name, dir)
	if err != 0 {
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

func (n *node) Unlink(ctx context.Context, name string) syscall.Errno { return n.remove(name, false) }

func (n *node) Rmdir(ctx context.Context, name string) syscall.Errno { return n.remove(name, true) }

func (n *node) Rename(ctx context.Context, name string, parent fs.InodeEmbedder, dest string, flags uint32) syscall.Errno {
	if flags > 1 {
		return syscall.ENOTSUP
	}
	return n.rename(name, &parent.(*node).fileNode, dest, flags == 1)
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
	count, err := n.read(buf, off)
	if err != 0 {
		return nil, err
	}
	return fuse.ReadResultData(buf[:count]), 0
}

func (n *node) Write(ctx context.Context, h fs.FileHandle, data []byte, off int64) (uint32, syscall.Errno) {
	return n.write(data, off)
}

func (n *node) Setattr(ctx context.Context, h fs.FileHandle, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	n.v.Lock()
	defer n.v.finishRequest()
	if n.v.readOnly {
		return syscall.EROFS
	}
	if size, ok := in.GetSize(); ok {
		if err := n.truncateLocked(size); err != 0 {
			return err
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
