//go:build windows && amd64 && !cgo

package main

import (
	"errors"
	"path/filepath"
	"sort"
	"strings"

	"github.com/winfsp/cgofuse/fuse"
	"golang.org/x/sys/windows"
)

// The verified tree is immutable for this entire mount. Resolve paths
// without converting encrypted names into host filesystem paths.
type windowsView struct {
	fuse.FileSystemBase
	v       *volume
	options []string
}

func newWindowsView(v *volume) (*windowsView, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	if err = validateWindowsNames(v.tree.Root); err != nil {
		return nil, err
	}
	v.readOnly = true
	v.autoCompact = false
	// WinFsp's FUSE layer does not set ReadOnlyVolume. Restrict kernel
	// access through a per-file DACL as well as denying mutations below.
	acl := "D:P(A;;FR;;;" + user.User.Sid.String() + ")"
	return &windowsView{v: v, options: []string{"-o", "uid=-1,gid=-1,volname=pqfs,FileSystemName=pqfs,FileSecurity=" + acl}}, nil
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

func winStat(e *entry) fuse.Stat_t {
	st := fuse.Stat_t{Ino: e.ino, Nlink: 1, Mode: fuse.S_IFREG | 0400, Size: e.size()}
	if e.Children != nil {
		st.Mode = fuse.S_IFDIR | 0500
	}
	return st
}

func (fs *windowsView) Getattr(path string, st *fuse.Stat_t, fh uint64) int {
	e := fs.lookup(path)
	if e == nil {
		return -fuse.ENOENT
	}
	*st = winStat(e)
	return 0
}

func (fs *windowsView) Open(path string, flags int) (int, uint64) {
	if flags&(fuse.O_ACCMODE|fuse.O_TRUNC|fuse.O_CREAT) != 0 {
		return -fuse.EROFS, 0
	}
	e := fs.lookup(path)
	if e == nil {
		return -fuse.ENOENT, 0
	}
	if e.Children != nil {
		return -fuse.EISDIR, 0
	}
	return 0, e.ino
}

func (fs *windowsView) Read(path string, b []byte, off int64, fh uint64) int {
	e := fs.lookup(path)
	if e == nil {
		return -fuse.ENOENT
	}
	count, errno := (&fileNode{v: fs.v, e: e}).read(b, off)
	if errno != 0 {
		return -fuse.EIO
	}
	return count
}

func (fs *windowsView) Opendir(path string) (int, uint64) {
	e := fs.lookup(path)
	if e == nil {
		return -fuse.ENOENT, 0
	}
	if e.Children == nil {
		return -fuse.ENOTDIR, 0
	}
	return 0, e.ino
}

func (fs *windowsView) Readdir(path string, fill func(string, *fuse.Stat_t, int64) bool, off int64, fh uint64) int {
	e := fs.lookup(path)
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
			attr := winStat(child)
			st = &attr
		}
		if !fill(name, st, 0) {
			break
		}
	}
	return 0
}

func (*windowsView) Release(string, uint64) int { return 0 }

func (*windowsView) Releasedir(string, uint64) int { return 0 }

func (*windowsView) Write(string, []byte, int64, uint64) int { return -fuse.EROFS }

func (*windowsView) Create(string, int, uint32) (int, uint64) { return -fuse.EROFS, 0 }

func (*windowsView) Truncate(string, int64, uint64) int { return -fuse.EROFS }

func (*windowsView) Rename(string, string) int { return -fuse.EROFS }

func (*windowsView) Unlink(string) int { return -fuse.EROFS }

func (*windowsView) Mkdir(string, uint32) int { return -fuse.EROFS }

func (*windowsView) Rmdir(string) int { return -fuse.EROFS }

func validateWindowsNames(e *entry) error {
	seen := make(map[string]bool)
	for name, child := range e.Children {
		folded := strings.ToUpper(name)
		if !filepath.IsLocal(name) || strings.ContainsAny(name, "\\:*?\"<>|") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") || strings.IndexFunc(name, func(r rune) bool { return r < 32 }) >= 0 || seen[folded] {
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
