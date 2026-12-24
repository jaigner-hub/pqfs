package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"sort"
	"syscall"

	"filippo.io/age"
	"pqfs/internal/sqlitev5"
)

// The magic and both commit records occupy separate 4 KiB regions.
// Never overwrite the currently selected record or any committed payload.
const (
	logMagic = "PQFS\x03\r\n"
	page     = 4096
	logStart = 3 * page
)

type head struct {
	generation    uint64
	index, length int64
}

func (h head) slot() int64 { return page * (1 + int64(h.generation%2)) }
func (h head) record() []byte {
	data := make([]byte, 24)
	binary.LittleEndian.PutUint64(data, h.generation)
	binary.LittleEndian.PutUint64(data[8:], uint64(h.index))
	binary.LittleEndian.PutUint64(data[16:], uint64(h.length))
	sum := sha256.Sum256(data)
	return append(data, sum[:]...)
}

// A torn record can be ignored. Once a record passes its checksum, damage
// to the selected generation must fail closed, not silently expose older data.
func latest(f io.ReaderAt) (head, error) {
	var best head
	for slot := int64(page); slot < logStart; slot += page {
		var buf [56]byte
		if _, err := f.ReadAt(buf[:], slot); err != nil {
			return head{}, err
		}
		sum := sha256.Sum256(buf[:24])
		if !bytes.Equal(sum[:], buf[24:]) {
			if buf != [56]byte{} {
				log.Print("warning: ignoring damaged commit record, possible rollback")
			}
			continue
		}
		h := head{binary.LittleEndian.Uint64(buf[:]), int64(binary.LittleEndian.Uint64(buf[8:])), int64(binary.LittleEndian.Uint64(buf[16:]))}
		if h.slot() != slot || h.generation == 0 {
			return head{}, errFormat
		}
		if h.generation > best.generation {
			best = h
		}
	}
	if best.generation == 0 || best.index < logStart || best.length <= 0 || best.length > maxSnapshot+ageOverhead || best.index > 1<<62 {
		return head{}, errFormat
	}
	return best, nil
}

func loadLog(path string, f *os.File, id *age.HybridIdentity) (*volume, error) {
	h, err := latest(f)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if h.index+h.length > info.Size() {
		return nil, errFormat
	}
	data, err := decrypt(io.NewSectionReader(f, h.index, h.length), id, maxSnapshot)
	if err != nil {
		return nil, err
	}
	v := &volume{path: path, id: id, to: id.Recipient()}
	version, wrapped, err := readLogHeader(f)
	if err != nil {
		return nil, err
	}
	v.envelope = wrapped
	if json.Unmarshal(data, &v.tree) != nil || v.tree.Version != version || v.tree.Generation != h.generation || v.tree.Index != h.index || v.tree.Root == nil || v.tree.Root.Children == nil {
		return nil, errFormat
	}
	if err = v.validate(v.tree.Root, 0); err != nil {
		return nil, err
	}
	var blocks []*block
	err = v.tree.Root.walk(func(e *entry) error {
		for i := range e.Blocks {
			b := &e.Blocks[i]
			if !b.valid() || b.Position < logStart || b.Position > h.index-int64(b.Length) {
				return errFormat
			}
			b.offset = b.Position
			blocks = append(blocks, b)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(blocks, func(i, j int) bool { return blocks[i].offset < blocks[j].offset })
	end := int64(logStart)
	for _, b := range blocks {
		if b.offset < end {
			return nil, errFormat
		}
		end = b.offset + int64(b.Length)
	}
	err = v.tree.Root.walk(func(e *entry) error {
		for i := range e.Blocks {
			if _, err := v.decode(f, e, i); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return v, nil
}

func (v *volume) saveLog(create bool, source *os.File) error {
	if create {
		return atomicContainer(v.path, true, func(f *os.File) error {
			if err := v.writeLogHeader(f); err != nil {
				return err
			}
			return v.appendLog(f, source, logStart)
		})
	}
	f, err := openForReplacement(v.path, true)
	if err != nil {
		return err
	}
	defer f.Close()
	h, err := latest(f)
	if err != nil {
		return err
	}
	if h.generation != v.tree.Generation || h.index != v.tree.Index {
		return errFormat
	}
	end := h.index + h.length
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() < end {
		return errFormat
	}
	// Reclaim a tail left by a process killed before publishing its record.
	if info.Size() > end {
		if err = f.Truncate(end); err != nil {
			return err
		}
	}
	if err := v.appendLog(f, nil, end); err != nil {
		return err
	}
	// The user mutation is already committed. Maintenance must never undo it.
	if v.autoCompact {
		if err := v.maybeCompact(f, 64<<20); err != nil {
			v.autoCompact = false
			log.Printf("warning: automatic compaction disabled until remount: %v", err)
		}
	}
	return nil
}

type logFile interface {
	io.ReaderAt
	io.WriterAt
	Sync() error
	Truncate(int64) error
}

func (v *volume) appendLog(f logFile, source *os.File, end int64) (err error) {
	// Start on a fresh page even if the previous index ends mid-page.
	pos := (end + page - 1) &^ (page - 1)
	if v.tree.Generation == ^uint64(0) {
		return syscall.EOVERFLOW
	}
	next := v.tree
	next.Generation++
	defer func() {
		if err != nil && !v.uncertain {
			if cleanup := f.Truncate(end); cleanup != nil {
				log.Printf("warning: abandoned log tail: %v", cleanup)
			}
		}
	}()
	var encoded bytes.Buffer
	var scratch, zero []byte
	rekey := source != nil && v.id != nil && v.id.Recipient().String() != v.to.String()
	err = next.Root.walk(func(e *entry) error {
		for i := range e.Blocks {
			b := &e.Blocks[i]
			var data []byte
			if rekey {
				// Import into a fresh identity one bounded chunk at a time.
				plain, readErr := v.decode(source, e, i)
				if readErr != nil {
					return readErr
				}
				b.dirty = plain
				err := v.encodeBlock(b, len(plain), &encoded, &zero)
				clear(plain)
				b.dirty = nil
				if err != nil {
					return err
				}
				data = encoded.Bytes()
			} else if source != nil {
				if scratch == nil {
					scratch = make([]byte, chunkSize+ageOverhead)
				}
				data, err = b.ciphertext(source, scratch)
				if err != nil {
					return err
				}
			} else {
				if b.Length != 0 && b.dirty == nil {
					continue
				}
				if err := v.encodeBlock(b, blockSize(e.Size, i), &encoded, &zero); err != nil {
					return err
				}
				data = encoded.Bytes()
			}
			b.Position = pos
			if _, err := f.WriteAt(data, pos); err != nil {
				return err
			}
			pos += int64(len(data))
		}
		return nil
	})
	if err != nil {
		return err
	}
	next.Index = pos
	index, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if len(index) > maxSnapshot {
		return syscall.ENOSPC
	}
	encoded.Reset()
	if err = encrypt(&encoded, v.to, index); err != nil {
		return err
	}
	if _, err = f.WriteAt(encoded.Bytes(), pos); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}

	// After attempting publication an I/O error can leave either record
	// visible. Preserve both payloads and stop accepting writes until remount.
	h := head{next.Generation, pos, int64(encoded.Len())}
	if _, err = f.WriteAt(h.record(), h.slot()); err != nil {
		v.uncertain = true
		visible, readErr := latest(f)
		if readErr != nil || visible != h {
			return err
		}
	}
	v.tree = next
	v.tree.Root.walk(func(e *entry) error {
		for i := range e.Blocks {
			b := &e.Blocks[i]
			b.offset = b.Position
			b.dirty = nil
		}
		return nil
	})
	if err == nil {
		err = f.Sync()
	}
	if err != nil {
		v.uncertain = true
	}
	return err
}

// Compact into a new exclusive file. Reading through the same descriptor
// keeps the source snapshot stable across a concurrent v2 replacement.
func compact(path, dest string, id *age.HybridIdentity) error {
	return compactSource(path, dest, id, false)
}

func compactSource(path, dest string, id *age.HybridIdentity, locked bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var prefix [len(magic)]byte
	if _, err = f.ReadAt(prefix[:], 0); err != nil {
		return err
	}
	var v *volume
	switch string(prefix[:]) {
	case sqlitev5.Magic:
		if !locked {
			lock, err := lockContainer(path)
			if err != nil {
				return err
			}
			defer lock.Close()
		}
		return compactV5(f, dest, id)
	case magic:
		v, err = loadV2(path, f, id)
	case logMagic, portableMagic:
		v, err = loadLog(path, f, id)
	default:
		return errors.New("compact requires a v2 through v5 source")
	}
	if err != nil {
		return err
	}
	if v.tree.Version == 2 {
		v.tree.Version = 3
	}
	v.tree.Generation = 0
	v.path = dest
	return v.saveLog(true, f)
}

// Called under the volume mutex, with the mount's sidecar lock still held.
func (v *volume) maybeCompact(source *os.File, minimum int64) error {
	if v.tree.Index-logStart < minimum {
		return nil
	}
	var s storageStats
	s.count(v.tree.Root)
	waste := s.obsolete(v.tree.Index)
	if waste < minimum {
		return nil
	}
	info, err := source.Stat()
	if err != nil {
		return err
	}
	if waste*2 < info.Size() {
		return nil
	}

	// Build the replacement using independent metadata. appendLog updates
	// positions before the temporary file is synced, closed and renamed.
	packed, err := loadLog(v.path, source, v.id)
	if err != nil {
		return err
	}
	if packed.tree.Generation != v.tree.Generation || packed.tree.Index != v.tree.Index {
		return errFormat
	}
	err = atomicContainer(v.path, false, func(dst *os.File) error {
		if err := packed.writeLogHeader(dst); err != nil {
			return err
		}
		return packed.appendLog(dst, source, logStart)
	})
	if err != nil {
		return err
	}

	// Preserve entry identity, inode numbers and open handles. Detached files
	// still read from their pinned descriptor on the previous inode.
	installPositions(v.tree.Root, packed.tree.Root)
	v.tree.Generation = packed.tree.Generation
	v.tree.Index = packed.tree.Index
	return nil
}

func installPositions(live, packed *entry) {
	live.Blocks = packed.Blocks
	for name, child := range live.Children {
		installPositions(child, packed.Children[name])
	}
}
