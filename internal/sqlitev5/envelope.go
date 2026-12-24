package sqlitev5

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"io"
	"io/fs"
	"os"

	"filippo.io/age"
)

// Magic identifies the fixed header containing both age messages.
// All offsets passed by the store start after it.
const Magic = "PQFS\x05\r\n"
const bucket = 1 << 20

type paddedFile struct {
	f    *os.File
	size int64
}

func (p *paddedFile) ReadAt(b []byte, off int64) (int, error) {
	return p.f.ReadAt(b, record+off)
}
func (p *paddedFile) Sync() error { return p.f.Sync() }

func (p *paddedFile) WriteAt(b []byte, off int64) (int, error) {
	if len(b) != record || off < 0 || off%record != 0 || off >= maxSlots*record {
		return 0, fs.ErrInvalid
	}
	if end := off + 2*record; end > p.size {
		if err := p.grow(end); err != nil {
			return 0, err
		}
	}
	return p.f.WriteAt(b, record+off)
}

// Fill slack including unused root slots. Resume partial growth from
// the actual EOF so existing records are never overwritten by padding.
func (p *paddedFile) grow(end int64) error {
	target := (end + bucket - 1) / bucket * bucket
	buf := make([]byte, 64<<10)
	for p.size < target {
		b := buf[:min(int64(len(buf)), target-p.size)]
		rand.Read(b)
		n, err := p.f.WriteAt(b, p.size)
		p.size += int64(n)
		if err != nil {
			return err
		}
		if n != len(b) {
			return io.ErrShortWrite
		}
	}
	return nil
}

func wrap(to age.Recipient, plain []byte) ([]byte, error) {
	var out bytes.Buffer
	w, err := age.Encrypt(&out, to)
	if err != nil {
		return nil, err
	}
	if _, err = w.Write(plain); err != nil {
		return nil, err
	}
	if err = w.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func unwrap(id age.Identity, msg []byte) ([]byte, error) {
	r, err := age.Decrypt(bytes.NewReader(msg), id)
	if err != nil {
		return nil, err
	}
	// Input is confined to one record. Read the authenticated stream to EOF.
	b, err := io.ReadAll(r)
	if err != nil {
		clear(b)
		return nil, err
	}
	return b, nil
}

func volumeKey(raw []byte) (cipher.AEAD, error) {
	if len(raw) != 32 {
		return nil, fs.ErrInvalid
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func initialize(f *os.File, id *age.HybridIdentity, identity []byte) (*volume, error) {
	raw := make([]byte, 32)
	defer clear(raw)
	rand.Read(raw)
	wrapped, err := wrap(id.Recipient(), raw)
	if err != nil {
		return nil, err
	}
	key, err := volumeKey(raw)
	if err != nil {
		return nil, err
	}
	header, err := makeHeader(identity, wrapped)
	if err != nil {
		return nil, err
	}
	if _, err = f.WriteAt(header, 0); err != nil {
		return nil, err
	}
	disk := &paddedFile{f, record}
	if err = disk.grow(bucket); err != nil {
		return nil, err
	}
	if err = f.Sync(); err != nil {
		return nil, err
	}
	v := newVolume()
	v.store = &store{disk: disk, key: key}
	return v, nil
}

func makeHeader(identity, wrapped []byte) ([]byte, error) {
	header := []byte(Magic)
	for _, msg := range [][]byte{identity, wrapped} {
		header = order.AppendUint32(header, uint32(len(msg)))
		header = append(header, msg...)
	}
	if len(header) > record {
		return nil, fs.ErrInvalid
	}
	header = append(header, make([]byte, record-len(header))...)
	rand.Read(header[len(Magic)+8+len(identity)+len(wrapped):])
	return header, nil
}

func Header(f *os.File) ([]byte, []byte, error) {
	header := make([]byte, record)
	if _, err := f.ReadAt(header, 0); err != nil {
		return nil, nil, err
	}
	if !bytes.HasPrefix(header, []byte(Magic)) {
		return nil, nil, fs.ErrInvalid
	}
	rest := header[len(Magic):]
	var msgs [2][]byte
	for i := range msgs {
		if len(rest) < 4 {
			return nil, nil, fs.ErrInvalid
		}
		n := order.Uint32(rest)
		rest = rest[4:]
		if n == 0 || n > uint32(len(rest)) {
			return nil, nil, fs.ErrInvalid
		}
		msgs[i], rest = rest[:n], rest[n:]
	}
	return msgs[0], msgs[1], nil
}
func openWithIdentity(f *os.File, id *age.HybridIdentity, wrapped []byte) (*volume, error) {
	raw, err := unwrap(id, wrapped)
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	key, err := volumeKey(raw)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return reopen(&paddedFile{f, st.Size()}, key)
}
