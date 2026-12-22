package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"slices"
	"syscall"

	"filippo.io/age"
)

// V2 packs age messages in sorted depth-first order, followed by the age
// encrypted JSON index and its little-endian uint64 ciphertext length.
// The authenticated index binds each position to its exact ciphertext.
const (
	magic       = "PQFS\x02\r\n"
	chunkSize   = 256 << 10
	maxFileSize = 4 << 30
	ageOverhead = 16 << 10
)

var errFormat = errors.New("invalid pqfs chunk or index")

type block struct {
	Length   int    `json:"n"`
	Digest   []byte `json:"sha256"`
	Position int64  `json:"position,omitempty"`
	offset   int64
	dirty    []byte
}

func (e *entry) size() int64          { return e.Size + int64(len(e.Data)) }
func blockCount(size int64) int       { return int((size + chunkSize - 1) / chunkSize) }
func blockSize(size int64, i int) int { return int(min(chunkSize, size-int64(i)*chunkSize)) }

func (e *entry) walk(fn func(*entry) error) error {
	if e.Children == nil {
		return fn(e)
	}
	for _, name := range slices.Sorted(maps.Keys(e.Children)) {
		if err := e.Children[name].walk(fn); err != nil {
			return err
		}
	}
	return nil
}

func (b block) valid() bool {
	return b.Length > 0 && b.Length <= chunkSize+ageOverhead && len(b.Digest) == sha256.Size
}

// Derive offsets from authenticated lengths. Run only on load or after
// publication so failed saves never redirect reads into a discarded file.
func (e *entry) layout() (int64, error) {
	pos := int64(len(magic))
	err := e.walk(func(file *entry) error {
		for i := range file.Blocks {
			b := &file.Blocks[i]
			if !b.valid() {
				return errFormat
			}
			b.offset = pos
			b.dirty = nil
			pos += int64(b.Length)
		}
		return nil
	})
	return pos, err
}

func decrypt(r io.Reader, id age.Identity, limit int) ([]byte, error) {
	stream, err := age.Decrypt(r, id)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	buf.Grow(min(limit, chunkSize) + bytes.MinRead)
	_, err = buf.ReadFrom(io.LimitReader(stream, int64(limit)+1))
	data := buf.Bytes()
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, syscall.EFBIG
	}
	return data, nil
}

func encrypt(w io.Writer, to age.Recipient, data []byte) error {
	stream, err := age.Encrypt(w, to)
	if err != nil {
		return err
	}
	if _, err = stream.Write(data); err != nil {
		return err
	}
	return stream.Close()
}

func (b block) ciphertext(f *os.File, buf []byte) ([]byte, error) {
	data := buf[:b.Length]
	if _, err := f.ReadAt(data, b.offset); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	if !bytes.Equal(sum[:], b.Digest) {
		return nil, errFormat
	}
	return data, nil
}

func (v *volume) decode(f *os.File, e *entry, i int) ([]byte, error) {
	b := e.Blocks[i]
	if b.dirty != nil {
		return b.dirty, nil
	}
	size := blockSize(e.Size, i)
	if b.Length == 0 {
		return make([]byte, size), nil
	}
	data, err := b.ciphertext(f, make([]byte, b.Length))
	if err != nil {
		return nil, err
	}
	plain, err := decrypt(bytes.NewReader(data), v.id, size)
	if err != nil {
		return nil, err
	}
	if len(plain) != size {
		return nil, errFormat
	}
	return plain, nil
}

func loadV2(path string, f *os.File, id *age.HybridIdentity) (*volume, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	end := info.Size() - 8
	var trailer [8]byte
	if _, err = f.ReadAt(trailer[:], end); err != nil {
		return nil, err
	}
	length := int64(binary.LittleEndian.Uint64(trailer[:]))
	if length <= 0 || length > maxSnapshot+ageOverhead || end-length < int64(len(magic)) {
		return nil, errFormat
	}
	data, err := decrypt(io.NewSectionReader(f, end-length, length), id, maxSnapshot)
	if err != nil {
		return nil, err
	}
	v := &volume{path: path, id: id, to: id.Recipient()}
	if err = json.Unmarshal(data, &v.tree); err != nil {
		return nil, errFormat
	}
	if v.tree.Version != 2 || v.tree.Root == nil || v.tree.Root.Children == nil {
		return nil, errFormat
	}
	if err = v.validate(v.tree.Root, 0); err != nil {
		return nil, err
	}
	pos, err := v.tree.Root.layout()
	if err != nil || pos != end-length {
		return nil, errFormat
	}
	// Authenticate each stream through EOF without retaining file contents.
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

func (v *volume) saveV2(create bool) error {
	var src *os.File
	if !create {
		f, err := openForReplacement(v.path, false)
		if err != nil {
			return err
		}
		defer f.Close()
		src = f
	}
	err := atomicFile(v.path, create, func(w io.Writer) error {
		if _, err := io.WriteString(w, magic); err != nil {
			return err
		}
		var scratch []byte
		var encoded bytes.Buffer
		var zero []byte
		err := v.tree.Root.walk(func(e *entry) error {
			for i := range e.Blocks {
				b := &e.Blocks[i]
				var data []byte
				if b.dirty == nil && b.Length != 0 {
					if src == nil || !b.valid() {
						return errFormat
					}
					if cap(scratch) < b.Length {
						scratch = make([]byte, chunkSize+ageOverhead)
					}
					var err error
					data, err = b.ciphertext(src, scratch)
					if err != nil {
						return err
					}
				} else {
					if err := v.encodeBlock(b, blockSize(e.Size, i), &encoded, &zero); err != nil {
						return err
					}
					data = encoded.Bytes()
				}
				if _, err := w.Write(data); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		index, err := json.Marshal(v.tree)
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
		length := encoded.Len()
		if _, err = w.Write(encoded.Bytes()); err != nil {
			return err
		}
		return binary.Write(w, binary.LittleEndian, uint64(length))
	})
	if err == nil {
		// The writer validated all descriptors before publishing.
		v.tree.Root.layout()
	}
	return err
}

// Open files can outlive unlink or replacement. Pin the old encrypted inode
// while handles exist, since the next packed container omits their data.
func (n *fileNode) detach(e *entry) error {
	if e == nil || e.opens == 0 || n.v.tree.Version == 1 {
		return nil
	}
	f, err := openForReplacement(n.v.path, false)
	if err == nil {
		e.pinned = f
	}
	return err
}

func (e *entry) unpin() {
	if e != nil && e.pinned != nil {
		e.pinned.Close()
		e.pinned = nil
	}
}

func (n *fileNode) chunk(i int) ([]byte, error) {
	if n.e.pinned != nil {
		return n.v.decode(n.e.pinned, n.e, i)
	}
	f, err := openForReplacement(n.v.path, false)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return n.v.decode(f, n.e, i)
}

func (n *fileNode) readChunks(buf []byte, off int64) (int, error) {
	total := 0
	for len(buf) > 0 && off < n.e.Size {
		data, err := n.chunk(int(off / chunkSize))
		if err != nil {
			return 0, err
		}
		count := copy(buf, data[off%chunkSize:])
		buf = buf[count:]
		total += count
		off += int64(count)
	}
	return total, nil
}

// Build a new block list before exposing the mutation. A zero descriptor
// denotes a newly allocated zero-filled chunk until publication.
func (n *fileNode) update(size, off int64, data []byte) syscall.Errno {
	e := n.e
	next := make([]block, blockCount(size))
	copy(next, e.Blocks)
	end := off + int64(len(data))
	for i := range next {
		start := int64(i) * chunkSize
		length := blockSize(size, i)
		stop := start + int64(length)
		lo, hi := max(start, off), min(stop, end)
		exists := i < len(e.Blocks)
		if lo >= hi && (!exists || blockSize(e.Size, i) == length) {
			continue
		}
		plain := make([]byte, length)
		if exists && (lo > start || hi < stop) {
			old, err := n.chunk(i)
			if err != nil {
				return syscall.EIO
			}
			copy(plain, old)
		}
		if lo < hi {
			copy(plain[lo-start:], data[lo-off:hi-off])
		}
		next[i] = block{dirty: plain}
	}
	old, oldSize := e.Blocks, e.Size
	e.Blocks, e.Size = next, size
	if e.pinned != nil {
		return 0
	}
	return n.v.commit(func() { e.Blocks, e.Size = old, oldSize })
}

func migrate(path, dest string, id *age.HybridIdentity) error {
	v, err := load(path, id)
	if err != nil {
		return err
	}
	if v.tree.Version != 1 {
		return errors.New("migration requires a v1 source")
	}
	v.tree.Version = 2
	v.path = dest
	if err := v.splitInline(); err != nil {
		return err
	}
	return v.save(true)
}

func (v *volume) splitInline() error {
	return v.tree.Root.walk(func(e *entry) error {
		e.Size = int64(len(e.Data))
		for part := range slices.Chunk(e.Data, chunkSize) {
			e.Blocks = append(e.Blocks, block{dirty: part})
		}
		e.Data = nil
		return nil
	})
}

func (v *volume) encodeBlock(b *block, size int, encoded *bytes.Buffer, zero *[]byte) error {
	plain := b.dirty
	if plain == nil {
		if *zero == nil {
			*zero = make([]byte, chunkSize)
		}
		plain = (*zero)[:size]
	}
	if len(plain) != size {
		return errFormat
	}
	encoded.Reset()
	if err := encrypt(encoded, v.to, plain); err != nil {
		return err
	}
	data := encoded.Bytes()
	sum := sha256.Sum256(data)
	b.Length = len(data)
	b.Digest = sum[:]
	if !b.valid() {
		return errFormat
	}
	return nil
}
