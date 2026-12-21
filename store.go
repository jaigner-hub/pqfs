package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"

	"filippo.io/age"
)

const maxSnapshot = 32 << 20

type entry struct {
	Size     int64   `json:"size,omitempty"`
	Blocks   []block `json:"blocks,omitempty"`
	opens    int
	pinned   *os.File
	Data     []byte            `json:"data,omitempty"`
	Children map[string]*entry `json:"children"` // null identifies a regular file
	ino      uint64
}

type snapshot struct {
	Generation uint64 `json:"generation,omitempty"`
	Index      int64  `json:"index,omitempty"`
	Version    int    `json:"version"`
	Root       *entry `json:"root"`
}

type volume struct {
	sync.Mutex
	id          *age.HybridIdentity
	path        string
	to          *age.HybridRecipient
	tree        snapshot
	last        uint64
	uncertain   bool
	autoCompact bool
}

func validName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= 255 && utf8.ValidString(name) && !strings.ContainsAny(name, "/\x00")
}

func (v *volume) validate(e *entry, depth int) error {
	if e == nil || depth > 128 || (e.Children != nil && len(e.Data) > 0) {
		return errors.New("invalid directory tree")
	}
	if v.tree.Version == 1 {
		if e.Size != 0 || len(e.Blocks) > 0 {
			return errFormat
		}
	} else if (v.tree.Version != 2 && v.tree.Version != 3) || len(e.Data) > 0 || e.Size < 0 || e.Size > maxFileSize || (e.Children != nil && e.Size != 0) || len(e.Blocks) != blockCount(e.Size) {
		return errFormat
	}
	if e.ino == 0 {
		v.last++
		e.ino = v.last
	}
	for name, child := range e.Children {
		if !validName(name) {
			return errors.New("invalid filename")
		}
		if err := v.validate(child, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func load(path string, id *age.HybridIdentity) (*volume, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return loadFile(path, f, id)
}

func loadFile(path string, f *os.File, id *age.HybridIdentity) (*volume, error) {
	var prefix [len(magic)]byte
	if _, err := f.ReadAt(prefix[:], 0); err != nil {
		return nil, err
	}
	if string(prefix[:]) == logMagic {
		return loadLog(path, f, id)
	}
	if string(prefix[:]) == magic {
		return loadV2(path, f, id)
	}
	b, err := decrypt(f, id, maxSnapshot)
	if err != nil {
		return nil, err
	}
	v := &volume{path: path, to: id.Recipient()}
	if err = json.Unmarshal(b, &v.tree); err != nil {
		return nil, err
	}
	if v.tree.Version != 1 || v.tree.Root == nil || v.tree.Root.Children == nil {
		return nil, errors.New("invalid pqfs v1 snapshot")
	}
	if err = v.validate(v.tree.Root, 0); err != nil {
		return nil, err
	}
	return v, nil
}

// Write in the same directory so publishing the new ciphertext is atomic.
// Before publication any failure leaves the previous snapshot intact.
func atomicFile(path string, create bool, write func(io.Writer) error) error {
	return atomicContainer(path, create, func(f *os.File) error { return write(f) })
}

func atomicContainer(path string, create bool, write func(*os.File) error) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".pqfs-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = write(f)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if create {
		err = os.Link(f.Name(), path)
	} else {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return err
	}
	// Publication has committed. Rolling back memory now would diverge from disk.
	d, err := os.Open(dir)
	if err == nil {
		err = d.Sync()
		d.Close()
	}
	if err != nil {
		log.Printf("warning: directory sync failed, crash durability uncertain: %v", err)
	}
	return nil
}

func (v *volume) save(create bool) error {
	if err := v.validate(v.tree.Root, 0); err != nil {
		return err
	}
	if v.tree.Version == 3 {
		return v.saveLog(create, nil)
	}
	if v.tree.Version == 2 {
		return v.saveV2(create)
	}
	b, err := json.Marshal(v.tree)
	if err != nil {
		return err
	}
	if len(b) > maxSnapshot {
		return syscall.ENOSPC
	}
	return atomicFile(v.path, create, func(f io.Writer) error {
		return encrypt(f, v.to, b)
	})
}

func readKey(path string) (*age.HybridIdentity, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	id, err := age.ParseHybridIdentity(strings.TrimSpace(string(b)))
	if err != nil {
		return nil, fmt.Errorf("expected a single hybrid age secret key in %q", path)
	}
	return id, nil
}
