package sqlitev5

import (
	"io"
	"io/fs"
	"sync"

	"modernc.org/sqlite/vfs"
)

const (
	mainFile    = "volume"
	journal     = mainFile + "-journal"
	legacyBytes = 256 << 20
	maxBytes    = 64 << 30 // per logical file, database and rollback journal
)

type blob struct{ data []byte }

// One registration at a time. Without a store, all state stays in RAM.
type volume struct {
	sync.Mutex
	store   *store
	files   map[string]*blob
	trace   []string
	full    bool
	capture bool
	crash   *volume
}

func (v *volume) note(event string) {
	if v.store == nil && len(v.trace) < 4096 {
		v.trace = append(v.trace, event)
	}
}

func newVolume() *volume { return &volume{files: make(map[string]*blob)} }

func (v *volume) FullPathname(name string) (string, error) {
	if name != mainFile {
		return "", fs.ErrPermission
	}
	return name, nil
}

func (v *volume) Access(name string, flag vfs.AccessFlag) (bool, error) {
	v.Lock()
	defer v.Unlock()
	switch name {
	case mainFile, journal:
		return v.files[name] != nil, nil
	case mainFile + "-wal":
		return false, nil
	}
	return false, fs.ErrPermission
}

func (v *volume) Delete(name string, syncDir bool) error {
	v.Lock()
	defer v.Unlock()
	if name != journal {
		return fs.ErrPermission
	}
	if v.files[name] == nil {
		return fs.ErrNotExist
	}
	if err := v.writable(); err != nil {
		return err
	}
	if v.store != nil {
		if err := v.store.resize(1, 0); err != nil {
			return err
		}
	}
	delete(v.files, name)
	v.note("delete " + name)
	return v.checkpoint()
}

func (v *volume) Open(name string, flags vfs.OpenFlag) (vfs.File, vfs.OpenFlag, error) {
	v.Lock()
	defer v.Unlock()
	if !(name == mainFile && flags&vfs.OpenMainDB != 0 || name == journal && flags&vfs.OpenMainJournal != 0) {
		return nil, 0, fs.ErrPermission
	}
	if flags&vfs.OpenReadWrite != 0 && v.writable() != nil {
		return nil, 0, uncertain
	}
	b := v.files[name]
	if b == nil {
		if flags&vfs.OpenCreate == 0 {
			return nil, 0, fs.ErrNotExist
		}
		b = &blob{}
		v.files[name] = b
	} else if flags&vfs.OpenExclusive != 0 {
		return nil, 0, fs.ErrExist
	}
	v.note("open " + name)
	return &handle{v, b, name, flags&vfs.OpenReadWrite == 0}, flags, nil
}

type handle struct {
	*volume
	b    *blob
	name string
	ro   bool
}

func (h *handle) Close() error { return nil }

func (h *handle) file() int {
	if h.name == journal {
		return 1
	}
	return 0
}

func (h *handle) length() int64 {
	if h.store != nil {
		return int64(h.store.sizes[h.file()])
	}
	return int64(len(h.b.data))
}

func (h *handle) Size() (int64, error) {
	h.Lock()
	defer h.Unlock()
	return h.length(), nil
}

func (h *handle) ReadAt(p []byte, off int64) (int, error) {
	h.Lock()
	defer h.Unlock()
	if off < 0 {
		return 0, fs.ErrInvalid
	}
	if h.store != nil {
		if off > maxBytes {
			return 0, io.EOF
		}
		return h.store.transfer(h.file(), p, int(off), false)
	}
	n := 0
	if off < int64(len(h.b.data)) {
		n = copy(p, h.b.data[off:])
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (h *handle) resize(size int64) error {
	if h.writable() != nil {
		return uncertain
	}
	if h.ro {
		return fs.ErrPermission
	}
	if size < 0 {
		return fs.ErrInvalid
	}
	if size > maxBytes || h.store == nil && size > legacyBytes {
		return vfs.ErrFull
	}
	if h.store != nil {
		return h.store.resize(h.file(), int(size))
	}
	d := h.b.data
	if size > int64(len(d)) {
		d = append(d, make([]byte, int(size)-len(d))...)
	}
	h.b.data = d[:size]
	return nil
}

func (h *handle) Truncate(size int64) error {
	h.Lock()
	defer h.Unlock()
	return h.resize(size)
}

func (h *handle) WriteAt(p []byte, off int64) (int, error) {
	h.Lock()
	defer h.Unlock()
	if h.writable() != nil {
		return 0, uncertain
	}
	if h.ro {
		return 0, fs.ErrPermission
	}
	if off < 0 {
		return 0, fs.ErrInvalid
	}
	if off > maxBytes-int64(len(p)) || h.full && h.name == journal {
		return 0, vfs.ErrFull
	}
	if end := off + int64(len(p)); end > h.length() {
		if err := h.resize(end); err != nil {
			return 0, err
		}
	}
	h.note("write " + h.name)
	if h.store != nil {
		return h.store.transfer(h.file(), p, int(off), true)
	}
	return copy(h.b.data[off:], p), nil
}

func (h *handle) Sync(flags vfs.SyncFlag) error {
	h.Lock()
	defer h.Unlock()
	h.note("sync " + h.name)
	if err := h.checkpoint(); err != nil {
		return err
	}
	// Copy before SQLite removes the rollback journal.
	if h.capture && h.name == mainFile && h.crash == nil {
		h.crash = newVolume()
		for name, b := range h.files {
			h.crash.files[name] = &blob{append([]byte(nil), b.data...)}
		}
	}
	return nil
}
