package sqlitev5

import (
	"crypto/cipher"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
)

// Every physical record includes its random nonce and authentication tag.
const sector = 4096
const record = 4 * sector
const payload = record - 28 // random nonce and GCM tag
const limit = 2 * ((maxBytes + payload - 1) / payload)

type ref struct {
	slot    uint32
	version uint64
	hash    [32]byte
}

var uncertain = errors.New("checkpoint uncertain, reopen required")

type medium interface {
	io.ReaderAt
	io.WriterAt
	Sync() error
}
type store struct {
	disk          medium
	key           cipher.AEAD
	generation    uint64
	failed        bool
	pages         [2][]ref
	leaves        [2][]ref
	sizes         [2]int
	dirty         [2]map[int]bool
	cache         []entry
	free, retired []uint32
	high          uint32
	hashed        int
}

func (v *volume) writable() error {
	if v.store != nil && v.store.failed {
		return uncertain
	}
	return nil
}

var order = binary.LittleEndian
var names = [2]string{mainFile, journal}

// Bind each record to its physical address and logical owner. The key
// belongs to one container. Slots 0 and 1 hold alternating roots.
func aad(slot uint32, file, index int, version uint64) []byte {
	b := order.AppendUint32(nil, slot)
	b = order.AppendUint32(b, uint32(file))
	b = order.AppendUint32(b, uint32(index))
	return order.AppendUint64(b, version)
}

func (s *store) write(slot uint32, plain, context []byte) error {
	sealed := s.key.Seal(nil, nil, plain, context)
	if len(sealed) != record {
		return fs.ErrInvalid
	}
	n, err := s.disk.WriteAt(sealed, int64(slot)*record)
	if err != nil {
		return err
	}
	if n != record {
		return io.ErrShortWrite
	}
	return nil
}

const inline = 128
const fanout = 352
const cacheLimit = 8
const maxSlots = 2 + 2*(limit+2*((limit/2+fanout-1)/fanout))

type entry struct {
	file, index int
	data        []byte
	dirty       bool
}

func (s *store) release(r ref) {
	if r.slot == 0 {
		return
	}
	// Unpublished spills may be reused immediately.
	if r.version > s.generation {
		s.free = append(s.free, r.slot)
	} else {
		s.retired = append(s.retired, r.slot)
	}
}

func (s *store) put(file, index int, data []byte, hash [32]byte) (ref, error) {
	var slot uint32
	if n := len(s.free); n > 0 {
		slot = s.free[n-1]
		s.free = s.free[:n-1]
	} else {
		slot = max(s.high, 2)
		if slot >= maxSlots {
			return ref{}, fs.ErrInvalid
		}
		s.high = slot + 1
	}
	r := ref{slot, s.generation + 1, hash}
	return r, s.write(slot, data, aad(slot, file, index, r.version))
}

func (s *store) load(r ref, file, index int) ([]byte, error) {
	if r.slot == 0 {
		return make([]byte, payload), nil
	}
	buf := make([]byte, record)
	if _, err := s.disk.ReadAt(buf, int64(r.slot)*record); err != nil {
		return nil, err
	}
	data, err := s.key.Open(nil, nil, buf, aad(r.slot, file, index, r.version))
	if err != nil {
		return nil, err
	}
	if sha256.Sum256(data) != r.hash {
		return nil, fs.ErrInvalid
	}
	return data, nil
}

func (s *store) mark(f, i int) {
	if s.dirty[f] == nil {
		s.dirty[f] = make(map[int]bool)
	}
	if i >= inline {
		s.dirty[f][(i-inline)/fanout] = true
	}
}

func (s *store) flush(e *entry) error {
	if !e.dirty {
		return nil
	}
	f, i := e.file, e.index
	old := s.pages[f][i]
	hash := sha256.Sum256(e.data)
	s.hashed++
	if old.hash != hash {
		r, err := s.put(f, i, e.data, hash)
		if err != nil {
			s.failed = true
			return err
		}
		s.release(old)
		s.pages[f][i] = r
		s.mark(f, i)
	}
	e.dirty = false
	return nil
}

func (s *store) page(f, i int) (*entry, error) {
	if s.failed {
		return nil, uncertain
	}
	for j := range s.cache {
		e := &s.cache[j]
		if e.file == f && e.index == i {
			return e, nil
		}
	}
	if len(s.cache) == cacheLimit {
		if err := s.flush(&s.cache[0]); err != nil {
			return nil, err
		}
		copy(s.cache, s.cache[1:])
		s.cache = s.cache[:cacheLimit-1]
	}
	data, err := s.load(s.pages[f][i], f, i)
	if err != nil {
		s.failed = true
		return nil, err
	}
	s.cache = append(s.cache, entry{f, i, data, false})
	return &s.cache[len(s.cache)-1], nil
}

func (s *store) resize(f, size int) error {
	n := (size + payload - 1) / payload
	if size < s.sizes[f] && size%payload != 0 {
		e, err := s.page(f, n-1)
		if err != nil {
			return err
		}
		clear(e.data[size%payload:])
		e.dirty = true
	}
	for i := len(s.cache) - 1; i >= 0; i-- {
		if e := s.cache[i]; e.file == f && e.index >= n {
			s.cache = append(s.cache[:i], s.cache[i+1:]...)
		}
	}
	for len(s.pages[f]) > n {
		i := len(s.pages[f]) - 1
		s.release(s.pages[f][i])
		s.pages[f] = s.pages[f][:i]
		s.mark(f, i)
	}
	for len(s.pages[f]) < n {
		s.mark(f, len(s.pages[f]))
		s.pages[f] = append(s.pages[f], ref{})
	}
	s.sizes[f] = size
	return nil
}

func (s *store) transfer(f int, p []byte, off int, write bool) (int, error) {
	n := 0
	for n < len(p) {
		if off >= s.sizes[f] {
			return n, io.EOF
		}
		e, err := s.page(f, off/payload)
		if err != nil {
			return n, err
		}
		b := e.data[off%payload:]
		k := min(len(b), len(p)-n, s.sizes[f]-off)
		if write {
			copy(b, p[n:n+k])
			e.dirty = true
		} else {
			copy(p[n:], b[:k])
		}
		off += k
		n += k
	}
	return n, nil
}

const refSize = 44

// Both logical files must fit in a single authenticated root even at capacity.
const maxLeaves = (limit/2 - inline + fanout - 1) / fanout
const _ uint = payload - 17 - 2*(inline+maxLeaves)*refSize
const _ uint = payload - fanout*refSize

func encode(buf []byte, r ref) []byte {
	buf = order.AppendUint32(buf, r.slot)
	buf = order.AppendUint64(buf, r.version)
	return append(buf, r.hash[:]...)
}

// Keep the first 128 references of each file inline. Later groups use
// independently replaceable leaves.
func (s *store) index(f int) error {
	n := (max(0, len(s.pages[f])-inline) + fanout - 1) / fanout
	for len(s.leaves[f]) > n {
		i := len(s.leaves[f]) - 1
		s.release(s.leaves[f][i])
		s.leaves[f] = s.leaves[f][:i]
	}
	for len(s.leaves[f]) < n {
		s.leaves[f] = append(s.leaves[f], ref{})
	}
	for i := 0; i < n; i++ {
		if !s.dirty[f][i] {
			continue
		}
		buf := make([]byte, 0, payload)
		for _, r := range s.pages[f][inline+i*fanout : min(inline+(i+1)*fanout, len(s.pages[f]))] {
			buf = encode(buf, r)
		}
		buf = buf[:payload]
		r, err := s.put(f+3, i+1, buf, sha256.Sum256(buf))
		if err != nil {
			return err
		}
		s.release(s.leaves[f][i])
		s.leaves[f][i] = r
	}
	clear(s.dirty[f])
	return nil
}

func (v *volume) checkpoint() error {
	s := v.store
	if s == nil {
		return nil
	}
	if s.failed {
		return uncertain
	}
	s.failed = true
	gen := s.generation + 1
	if gen == 0 || v.files[mainFile] == nil {
		return fs.ErrInvalid
	}
	for i := range s.cache {
		if err := s.flush(&s.cache[i]); err != nil {
			return err
		}
	}
	root := make([]byte, 17, payload)
	order.PutUint64(root, gen)
	if v.files[journal] != nil {
		root[16] = 1
	}
	for f := range names {
		order.PutUint32(root[8+4*f:], uint32(s.sizes[f]))
		if err := s.index(f); err != nil {
			return err
		}
		for _, r := range s.pages[f][:min(inline, len(s.pages[f]))] {
			root = encode(root, r)
		}
		for _, r := range s.leaves[f] {
			root = encode(root, r)
		}
	}
	if err := s.disk.Sync(); err != nil {
		return err
	}
	slot := uint32((gen - 1) % 2)
	if err := s.write(slot, root[:payload], aad(slot, 2, 0, 0)); err != nil {
		return err
	}
	if err := s.disk.Sync(); err != nil {
		return err
	}
	s.generation = gen
	s.free = append(s.free, s.retired...)
	s.retired = nil
	s.failed = false
	return nil
}

func reopen(d medium, key cipher.AEAD) (*volume, error) {
	s := &store{disk: d, key: key, high: 2}
	var root []byte
	for slot := uint32(0); slot < 2; slot++ {
		buf := make([]byte, record)
		if _, err := d.ReadAt(buf, int64(slot)*record); err != nil {
			if err == io.EOF {
				continue
			}
			return nil, err
		}
		p, err := key.Open(nil, nil, buf, aad(slot, 2, 0, 0))
		if err != nil {
			continue
		}
		gen := order.Uint64(p)
		if gen == 0 || uint32((gen-1)%2) != slot {
			return nil, fs.ErrInvalid
		}
		if gen > s.generation {
			root = p
			s.generation = gen
		}
	}
	if root == nil || root[16] > 1 {
		return nil, fs.ErrInvalid
	}
	v := newVolume()
	v.store = s
	var used [maxSlots]bool
	decode := func(buf []byte) (ref, error) {
		r := ref{order.Uint32(buf), order.Uint64(buf[4:]), [32]byte(buf[12:refSize])}
		if r == (ref{}) {
			return r, nil
		}
		if r.slot < 2 || r.slot >= maxSlots || used[r.slot] || r.version == 0 || r.version > s.generation {
			return ref{}, fs.ErrInvalid
		}
		used[r.slot] = true
		s.high = max(s.high, r.slot+1)
		return r, nil
	}
	refs := root[17:]
	for f, name := range names {
		size := int(order.Uint32(root[8+4*f:]))
		if size < 0 || size > maxBytes {
			return nil, fs.ErrInvalid
		}
		if f == 1 && root[16] == 0 {
			if size != 0 {
				return nil, fs.ErrInvalid
			}
			continue
		}
		s.sizes[f] = size
		v.files[name] = &blob{}
		n := (size + payload - 1) / payload
		for i, start := 0, 0; start < n; i++ {
			end := min(n, start+fanout)
			buf := refs
			if i == 0 {
				end = min(n, inline)
				refs = refs[end*refSize:]
			} else {
				leaf, err := decode(refs)
				if err != nil || leaf.slot == 0 {
					return nil, fs.ErrInvalid
				}
				refs = refs[refSize:]
				s.leaves[f] = append(s.leaves[f], leaf)
				buf, err = s.load(leaf, f+3, i)
				if err != nil {
					return nil, err
				}
			}
			for j := start; j < end; j++ {
				r, err := decode(buf)
				if err != nil {
					return nil, err
				}
				buf = buf[refSize:]
				// Verify live pages on open, retaining only their references.
				if r.slot != 0 {
					if _, err = s.load(r, f, j); err != nil {
						return nil, err
					}
				}
				s.pages[f] = append(s.pages[f], r)
			}
			start = end
		}
	}
	for i := uint32(2); i < s.high; i++ {
		if !used[i] {
			s.free = append(s.free, i)
		}
	}
	return v, nil
}
