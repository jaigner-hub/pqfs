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
	wide          bool
	branches      [2][]ref
	current       [2]*leafCache
	changed       [2]map[int]bool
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
const maxBranches = (maxLeaves + fanout - 1) / fanout
const maxSlots = 2 + 2*(limit+2*(maxLeaves+maxBranches))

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

// Keep one decoded leaf per logical file. Eviction spills to a fresh
// slot, just like a data page. Only a synced root publishes the spill.
type leafCache struct {
	index int
	refs  [fanout]ref
	dirty bool
}

func unpack(b []byte) ref {
	return ref{order.Uint32(b), order.Uint64(b[4:]), [32]byte(b[12:refSize])}
}

func (s *store) replaceIndex(f, i int, dst *ref, refs []ref) error {
	buf := make([]byte, 0, payload)
	for _, r := range refs {
		buf = encode(buf, r)
	}
	buf = buf[:payload]
	r, err := s.put(f, i+1, buf, sha256.Sum256(buf))
	if err != nil {
		s.failed = true
		return err
	}
	s.release(*dst)
	*dst = r
	return nil
}

func (s *store) touch(f, i int) {
	if s.changed[f] == nil {
		s.changed[f] = make(map[int]bool)
	}
	s.changed[f][i/fanout] = true
}

func (s *store) spill(f int) error {
	l := s.current[f]
	if l == nil || !l.dirty {
		return nil
	}
	if err := s.replaceIndex(f+3, l.index, &s.leaves[f][l.index], l.refs[:]); err != nil {
		return err
	}
	s.touch(f, l.index)
	l.dirty = false
	return nil
}

func (s *store) leaf(f, i int) (*leafCache, error) {
	if l := s.current[f]; l != nil && l.index == i {
		return l, nil
	}
	if err := s.spill(f); err != nil {
		return nil, err
	}
	l := &leafCache{index: i}
	if r := s.leaves[f][i]; r.slot != 0 {
		b, err := s.load(r, f+3, i+1)
		if err != nil {
			s.failed = true
			return nil, err
		}
		for j := range l.refs {
			l.refs[j] = unpack(b[j*refSize:])
		}
	}
	s.current[f] = l
	return l, nil
}

func (s *store) reference(f, i int) (*ref, error) {
	if i < inline {
		return &s.pages[f][i], nil
	}
	l, err := s.leaf(f, (i-inline)/fanout)
	if err != nil {
		return nil, err
	}
	return &l.refs[(i-inline)%fanout], nil
}

func (s *store) flush(e *entry) error {
	if !e.dirty {
		return nil
	}
	f, i := e.file, e.index
	old, err := s.reference(f, i)
	if err != nil {
		return err
	}
	hash := sha256.Sum256(e.data)
	s.hashed++
	if old.hash != hash {
		r, err := s.put(f, i, e.data, hash)
		if err != nil {
			s.failed = true
			return err
		}
		s.release(*old)
		*old = r
		if i >= inline {
			s.current[f].dirty = true
		}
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
	r, err := s.reference(f, i)
	if err != nil {
		return nil, err
	}
	data, err := s.load(*r, f, i)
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
	if size < s.sizes[f] {
		for i := len(s.leaves[f]) - 1; i >= 0; i-- {
			start := max(0, n-inline-i*fanout)
			if start >= fanout {
				break
			}
			if s.leaves[f][i].slot != 0 || s.current[f] != nil && s.current[f].index == i {
				l, err := s.leaf(f, i)
				if err != nil {
					return err
				}
				for _, r := range l.refs[start:] {
					s.release(r)
				}
				clear(l.refs[start:])
				l.dirty = true
				if start == 0 {
					s.current[f] = nil
				}
			}
			if start == 0 {
				s.release(s.leaves[f][i])
				s.leaves[f] = s.leaves[f][:i]
				s.touch(f, i)
			}
		}
		for len(s.pages[f]) > n {
			i := len(s.pages[f]) - 1
			s.release(s.pages[f][i])
			s.pages[f] = s.pages[f][:i]
		}
	}
	for len(s.pages[f]) < min(n, inline) {
		s.pages[f] = append(s.pages[f], ref{})
	}
	for len(s.leaves[f]) < leafCount(n) {
		s.leaves[f] = append(s.leaves[f], ref{})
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
const _ uint = payload - 33 - 2*(inline+maxBranches)*refSize
const _ uint = payload - fanout*refSize

func encode(buf []byte, r ref) []byte {
	buf = order.AppendUint32(buf, r.slot)
	buf = order.AppendUint64(buf, r.version)
	return append(buf, r.hash[:]...)
}

func leafCount(n int) int { return (max(0, n-inline) + fanout - 1) / fanout }

func (s *store) index(f int) error {
	if err := s.spill(f); err != nil {
		return err
	}
	defer clear(s.changed[f])
	if !s.wide {
		// Original readers require an authenticated leaf even for holes.
		for i, r := range s.leaves[f] {
			if r.slot == 0 {
				if err := s.replaceIndex(f+3, i, &s.leaves[f][i], nil); err != nil {
					return err
				}
			}
		}
		return nil
	}
	n := (len(s.leaves[f]) + fanout - 1) / fanout
	for len(s.branches[f]) > n {
		i := len(s.branches[f]) - 1
		s.release(s.branches[f][i])
		s.branches[f] = s.branches[f][:i]
	}
	for len(s.branches[f]) < n {
		s.touch(f, len(s.branches[f])*fanout)
		s.branches[f] = append(s.branches[f], ref{})
	}
	for i := range s.changed[f] {
		if i >= n {
			continue
		}
		group := s.leaves[f][i*fanout : min((i+1)*fanout, len(s.leaves[f]))]
		if err := s.replaceIndex(f+5, i, &s.branches[f][i], group); err != nil {
			return err
		}
	}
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
	// Root revision 1 sets bit 1 so legacy readers reject the latest
	// generation. Keep this revision even after shrinking.
	if max(s.sizes[0], s.sizes[1]) > legacyBytes {
		s.wide = true
	}
	if s.wide {
		root[16] |= 2
		for _, size := range s.sizes {
			root = order.AppendUint64(root, uint64(size))
		}
	}
	for f := range names {
		if !s.wide {
			order.PutUint32(root[8+4*f:], uint32(s.sizes[f]))
		}
		if err := s.index(f); err != nil {
			return err
		}
		for _, r := range s.pages[f][:min(inline, len(s.pages[f]))] {
			root = encode(root, r)
		}
		top := s.leaves[f]
		if s.wide {
			top = s.branches[f]
		}
		for _, r := range top {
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
	if root == nil || root[16] > 3 {
		return nil, fs.ErrInvalid
	}
	v := newVolume()
	v.store = s
	used := make([]uint64, 1)
	decode := func(buf []byte) (ref, error) {
		r := unpack(buf)
		if r == (ref{}) {
			return r, nil
		}
		if r.slot < 2 || r.slot >= maxSlots || r.version == 0 || r.version > s.generation {
			return ref{}, fs.ErrInvalid
		}
		word, bit := r.slot/64, uint64(1)<<(r.slot%64)
		for len(used) <= int(word) {
			used = append(used, 0)
		}
		if used[word]&bit != 0 {
			return ref{}, fs.ErrInvalid
		}
		used[word] |= bit
		s.high = max(s.high, r.slot+1)
		return r, nil
	}
	s.wide = root[16]&2 != 0
	refs := root[17:]
	if s.wide {
		refs = root[33:]
	}
	for f, name := range names {
		size := uint64(order.Uint32(root[8+4*f:]))
		if s.wide {
			size = order.Uint64(root[17+8*f:])
		} else if size > legacyBytes {
			return nil, fs.ErrInvalid
		}
		if size > maxBytes {
			return nil, fs.ErrInvalid
		}
		if f == 1 && root[16]&1 == 0 {
			if size != 0 {
				return nil, fs.ErrInvalid
			}
			continue
		}
		s.sizes[f] = int(size)
		v.files[name] = &blob{}
		n := (int(size) + payload - 1) / payload
		verify := func(b []byte, i int) (ref, error) {
			r, err := decode(b)
			if err == nil && r.slot != 0 {
				_, err = s.load(r, f, i)
			}
			return r, err
		}
		for i := 0; i < min(n, inline); i++ {
			r, err := verify(refs, i)
			if err != nil {
				return nil, err
			}
			s.pages[f] = append(s.pages[f], r)
			refs = refs[refSize:]
		}
		var group []byte
		for i := 0; i < leafCount(n); i++ {
			if s.wide && i%fanout == 0 {
				branch, err := decode(refs)
				if err != nil || branch.slot == 0 {
					return nil, fs.ErrInvalid
				}
				refs = refs[refSize:]
				s.branches[f] = append(s.branches[f], branch)
				group, err = s.load(branch, f+5, i/fanout+1)
				if err != nil {
					return nil, err
				}
			}
			b := refs
			if s.wide {
				b = group
				group = group[refSize:]
			} else {
				refs = refs[refSize:]
			}
			leaf, err := decode(b)
			if err != nil || !s.wide && leaf.slot == 0 {
				return nil, fs.ErrInvalid
			}
			s.leaves[f] = append(s.leaves[f], leaf)
			if leaf.slot == 0 {
				continue
			}
			data, err := s.load(leaf, f+3, i+1)
			if err != nil {
				return nil, err
			}
			start := inline + i*fanout
			for j := 0; j < fanout; j++ {
				b := data[j*refSize:]
				if start+j >= n {
					if unpack(b) != (ref{}) {
						return nil, fs.ErrInvalid
					}
				} else if _, err := verify(b, start+j); err != nil {
					return nil, err
				}
			}
		}
	}
	for i := uint32(2); i < s.high; i++ {
		if used[i/64]&(1<<(i%64)) == 0 {
			s.free = append(s.free, i)
		}
	}
	return v, nil
}
