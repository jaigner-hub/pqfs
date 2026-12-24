//go:build windows && amd64 && !cgo

package main

import (
	"errors"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/winfsp/cgofuse/fuse"
	"golang.org/x/sys/windows"
)

// The volume mutex protects both the namespace and open handles. A rename
// can change the path while an existing handle still refers to the old entry.
type winHandle struct {
	e           *entry
	flags       int
	pid         int
	cleaned     bool
	cleanupPath string
}

type windowsView struct {
	fuse.FileSystemBase
	v           *volume
	options     []string
	handles     map[uint64]winHandle
	next        uint64
	stopping    bool
	initialized chan struct{}
}

func newWindowsView(v *volume, readOnly, noCompact bool) (*windowsView, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	if err = validateWindowsNames(v.tree.Root); err != nil {
		return nil, err
	}
	v.readOnly = readOnly
	v.autoCompact = !readOnly && !noCompact && v.tree.Version >= 3
	// WinFsp's FUSE layer does not set ReadOnlyVolume. Restrict kernel
	// access through a per-file DACL as well as denying mutations below.
	rights := "FRFWSD"
	if readOnly {
		rights = "FR"
	}
	acl := "D:P(A;;" + rights + ";;;" + user.User.Sid.String() + ")"
	return &windowsView{v: v, handles: make(map[uint64]winHandle), options: []string{"-o", "uid=-1,gid=-1,FileInfoTimeout=0,FlushOnCleanup=1,volname=pqfs,FileSystemName=pqfs,FileSecurity=" + acl}}, nil
}

func (fs *windowsView) Init() {
	if fs.initialized != nil {
		close(fs.initialized)
	}
}

func (fs *windowsView) lookup(path string) *entry {
	e := fs.v.tree.Root
	if path == "/" {
		return e
	}
	if !strings.HasPrefix(path, "/") {
		return nil
	}
	for _, name := range strings.Split(path[1:], "/") {
		e = e.Children[name]
		if e == nil {
			return nil
		}
	}
	return e
}

func (fs *windowsView) winStat(e *entry) fuse.Stat_t {
	st := fuse.Stat_t{Ino: e.ino, Nlink: 1, Mode: fuse.S_IFREG | 0400, Size: e.size()}
	if e.Children != nil {
		st.Mode = fuse.S_IFDIR | 0500
	}
	if !fs.v.readOnly {
		st.Mode |= 0200
	}
	return st
}

func (fs *windowsView) Readdir(path string, fill func(string, *fuse.Stat_t, int64) bool, off int64, fh uint64) int {
	fs.v.Lock()
	defer fs.v.finishRequest()
	e := fs.resolve(path, fh)
	if e == nil {
		return -fuse.ENOENT
	}
	if e.Children == nil {
		return -fuse.ENOTDIR
	}
	names := []string{".", ".."}
	for name := range e.Children {
		names = append(names, name)
	}
	sort.Strings(names[2:])
	for _, name := range names {
		var st *fuse.Stat_t
		if child := e.Children[name]; child != nil {
			attr := fs.winStat(child)
			st = &attr
		}
		if !fill(name, st, 0) {
			break
		}
	}
	return 0
}

func validWindowsName(name string) bool {
	return validName(name) && filepath.IsLocal(name) && !strings.ContainsAny(name, "\\:*?\"<>|") && !strings.HasSuffix(name, ".") && !strings.HasSuffix(name, " ") && strings.IndexFunc(name, func(r rune) bool { return r < 32 || r >= 0xf000 && r <= 0xf0ff }) < 0
}

func validateWindowsNames(e *entry) error {
	seen := make(map[string]bool)
	for name, child := range e.Children {
		folded := strings.ToUpper(name)
		if !validWindowsName(name) || seen[folded] {
			return errors.New("container has Windows-incompatible or case-conflicting names")
		}
		seen[folded] = true
		if child.Children != nil {
			if err := validateWindowsNames(child); err != nil {
				return err
			}
		}
	}
	return nil
}

// Windows syscall.Errno values are not cgofuse errno values.
func fuseError(err syscall.Errno) int {
	switch err {
	case 0:
		return 0
	case syscall.ENOENT:
		return -fuse.ENOENT
	case syscall.EINVAL:
		return -fuse.EINVAL
	case syscall.EISDIR:
		return -fuse.EISDIR
	case syscall.ENOTDIR:
		return -fuse.ENOTDIR
	case syscall.EEXIST:
		return -fuse.EEXIST
	case syscall.ENOTEMPTY:
		return -fuse.ENOTEMPTY
	case syscall.EFBIG:
		return -fuse.EFBIG
	case syscall.ENOSPC:
		return -fuse.ENOSPC
	case syscall.EROFS:
		return -fuse.EROFS
	default:
		return -fuse.EIO
	}
}

func (fs *windowsView) resolve(path string, fh uint64) *entry {
	if fh == ^uint64(0) || fh == 0 {
		return fs.lookup(path)
	}
	return fs.handles[fh].e
}

func (fs *windowsView) register(e *entry, flags int) uint64 {
	fs.next++
	// Only a running cgofuse callback has a valid request context.
	pid := 0
	if fs.initialized != nil {
		_, _, pid = fuse.Getcontext()
	}
	fs.handles[fs.next] = winHandle{e: e, flags: flags, pid: pid}
	e.opens++
	return fs.next
}

func (fs *windowsView) Getattr(path string, st *fuse.Stat_t, fh uint64) int {
	fs.v.Lock()
	defer fs.v.finishRequest()
	e := fs.resolve(path, fh)
	if e == nil {
		return -fuse.ENOENT
	}
	*st = fs.winStat(e)
	return 0
}

func (fs *windowsView) Open(path string, flags int) (int, uint64) {
	fs.v.Lock()
	defer fs.v.finishRequest()
	if fs.stopping {
		return -fuse.EBUSY, 0
	}
	if fs.v.readOnly && flags&(fuse.O_ACCMODE|fuse.O_TRUNC|fuse.O_CREAT) != 0 {
		return -fuse.EROFS, 0
	}
	e := fs.lookup(path)
	if e == nil {
		return -fuse.ENOENT, 0
	}
	if e.Children != nil {
		return -fuse.EISDIR, 0
	}
	if flags&fuse.O_TRUNC != 0 {
		if err := (&fileNode{fs.v, e}).truncateLocked(0); err != 0 {
			return fuseError(err), 0
		}
	}
	return 0, fs.register(e, flags)
}

func (fs *windowsView) Opendir(path string) (int, uint64) {
	fs.v.Lock()
	defer fs.v.finishRequest()
	if fs.stopping {
		return -fuse.EBUSY, 0
	}
	e := fs.lookup(path)
	if e == nil {
		return -fuse.ENOENT, 0
	}
	if e.Children == nil {
		return -fuse.ENOTDIR, 0
	}
	return 0, fs.register(e, 0)
}

func (fs *windowsView) releaseLocked(fh uint64) {
	e := fs.handles[fh].e
	if e == nil {
		return
	}
	delete(fs.handles, fh)
	e.opens--
	if e.opens == 0 {
		e.unpin()
	}
}

func (fs *windowsView) Release(_ string, fh uint64) int {
	fs.v.Lock()
	defer fs.v.finishRequest()
	fs.releaseLocked(fh)
	return 0
}

func (fs *windowsView) Releasedir(path string, fh uint64) int { return fs.Release(path, fh) }

func (fs *windowsView) Destroy() {
	fs.v.Lock()
	defer fs.v.Unlock()
	for fh := range fs.handles {
		fs.releaseLocked(fh)
	}
}

func (fs *windowsView) Read(path string, b []byte, off int64, fh uint64) int {
	fs.v.Lock()
	defer fs.v.finishRequest()
	e := fs.resolve(path, fh)
	if e == nil {
		return -fuse.EBADF
	}
	n, err := (&fileNode{fs.v, e}).readLocked(b, off)
	if err != 0 {
		return fuseError(err)
	}
	return n
}

func (fs *windowsView) Write(path string, b []byte, off int64, fh uint64) int {
	fs.v.Lock()
	defer fs.v.finishRequest()
	if fs.stopping {
		return -fuse.EBUSY
	}
	if fs.v.readOnly {
		return -fuse.EROFS
	}
	if fs.v.uncertain {
		return -fuse.EIO
	}
	h, ok := fs.handles[fh]
	if !ok || h.flags&fuse.O_ACCMODE == fuse.O_RDONLY {
		return -fuse.EBADF
	}
	if h.flags&fuse.O_APPEND != 0 {
		off = h.e.size()
	}
	n, err := (&fileNode{fs.v, h.e}).writeLocked(b, off)
	if err != 0 {
		return fuseError(err)
	}
	return int(n)
}

func (fs *windowsView) Truncate(path string, size int64, fh uint64) int {
	fs.v.Lock()
	defer fs.v.finishRequest()
	if fs.stopping {
		return -fuse.EBUSY
	}
	if fs.v.readOnly {
		return -fuse.EROFS
	}
	if fs.v.uncertain {
		return -fuse.EIO
	}
	if size < 0 {
		return -fuse.EINVAL
	}
	e := fs.resolve(path, fh)
	if e == nil {
		return -fuse.ENOENT
	}
	return fuseError((&fileNode{fs.v, e}).truncateLocked(uint64(size)))
}

// Each write commits synchronously. After an uncertain journal publication
// no handle may acknowledge a successful flush until the next mount.
func (fs *windowsView) Fsync(_ string, _ bool, _ uint64) int {
	fs.v.Lock()
	defer fs.v.finishRequest()
	return fs.syncLocked()
}

func (fs *windowsView) syncLocked() int {
	if fs.v.uncertain {
		return -fuse.EIO
	}
	return 0
}

// With WinFsp FlushOnCleanup, Flush marks Windows cleanup. A mapped
// section may still issue I/O until Release. Never drop the pin here.
func (fs *windowsView) Flush(path string, fh uint64) int {
	fs.v.Lock()
	defer fs.v.finishRequest()
	if h, ok := fs.handles[fh]; ok {
		h.cleaned = true
		h.cleanupPath = path
		fs.handles[fh] = h
	}
	return fs.syncLocked()
}
func (fs *windowsView) Fsyncdir(path string, data bool, fh uint64) int {
	return fs.Fsync(path, data, fh)
}

// Split only on FUSE separators. Never clean or reinterpret an entry
// supplied by a client as an absolute Windows path.
func (fs *windowsView) parent(path string) (*fileNode, string, int) {
	i := strings.LastIndexByte(path, '/')
	if i < 0 || !validWindowsName(path[i+1:]) {
		return nil, "", -fuse.EINVAL
	}
	e := fs.lookup(path[:max(1, i)])
	if e == nil {
		return nil, "", -fuse.ENOENT
	}
	if e.Children == nil {
		return nil, "", -fuse.ENOTDIR
	}
	return &fileNode{fs.v, e}, path[i+1:], 0
}

func conflicts(dir *entry, name string, except *entry) bool {
	folded := strings.ToUpper(name)
	for existing, child := range dir.Children {
		if child != except && existing != name && strings.ToUpper(existing) == folded {
			return true
		}
	}
	return false
}

func (fs *windowsView) add(path string, dir bool, flags int) (int, uint64) {
	fs.v.Lock()
	defer fs.v.finishRequest()
	if fs.stopping {
		return -fuse.EBUSY, 0
	}
	if fs.v.readOnly {
		return -fuse.EROFS, 0
	}
	p, name, rc := fs.parent(path)
	if rc != 0 {
		return rc, 0
	}
	if conflicts(p.e, name, nil) {
		return -fuse.EEXIST, 0
	}
	e, err := p.addLocked(name, dir)
	if err != 0 || dir {
		return fuseError(err), 0
	}
	return 0, fs.register(e, flags)
}

func (fs *windowsView) Create(path string, flags int, _ uint32) (int, uint64) {
	return fs.add(path, false, flags)
}
func (fs *windowsView) Mkdir(path string, _ uint32) int { rc, _ := fs.add(path, true, 0); return rc }

func (fs *windowsView) remove(path string, dir bool) int {
	fs.v.Lock()
	defer fs.v.finishRequest()
	if fs.stopping {
		return -fuse.EBUSY
	}
	if fs.v.readOnly {
		return -fuse.EROFS
	}
	p, name, rc := fs.parent(path)
	if rc != 0 {
		return rc
	}
	return fuseError(p.removeLocked(name, dir))
}
func (fs *windowsView) Unlink(path string) int { return fs.remove(path, false) }
func (fs *windowsView) Rmdir(path string) int  { return fs.remove(path, true) }

func (fs *windowsView) Rename(src, dst string) int {
	fs.v.Lock()
	defer fs.v.finishRequest()
	if fs.stopping {
		return -fuse.EBUSY
	}
	if fs.v.readOnly {
		return -fuse.EROFS
	}
	p, name, rc := fs.parent(src)
	if rc != 0 {
		return rc
	}
	q, dest, rc := fs.parent(dst)
	if rc != 0 {
		return rc
	}
	if conflicts(q.e, dest, p.e.Children[name]) {
		return -fuse.EEXIST
	}
	return fuseError(p.renameLocked(name, q, dest, false))
}

func (fs *windowsView) Statfs(_ string, st *fuse.Statfs_t) int {
	fs.v.Lock()
	defer fs.v.finishRequest()
	dir, err := windows.UTF16PtrFromString(filepath.Dir(fs.v.path))
	if err != nil {
		return -fuse.EIO
	}
	var available, total, free uint64
	if windows.GetDiskFreeSpaceEx(dir, &available, &total, &free) != nil {
		return -fuse.EIO
	}
	const block = 4096
	*st = fuse.Statfs_t{Bsize: block, Frsize: block, Blocks: total / block, Bfree: free / block, Bavail: available / block, Namemax: 255}
	return 0
}
