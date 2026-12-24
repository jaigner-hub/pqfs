package main

import (
	"encoding/binary"
	"errors"
	"io"
	"os"

	"pqfs/internal/hostfile"
	"pqfs/internal/sqlitev5"

	"filippo.io/age"
)

// V4 uses the otherwise reserved first page of the journal. Only the
// passphrase-encrypted age message is stored alongside the ciphertext.
const portableMagic = "PQFS\x04\r\n"
const envelopeStart = len(portableMagic) + 4

func readLogHeader(f io.ReaderAt) (int, []byte, error) {
	var header [page]byte
	if _, err := f.ReadAt(header[:], 0); err != nil {
		return 0, nil, err
	}
	switch string(header[:len(portableMagic)]) {
	case logMagic:
		return 3, nil, nil
	case portableMagic:
		length := binary.LittleEndian.Uint32(header[len(portableMagic):])
		if length == 0 || length > uint32(page-envelopeStart) {
			return 0, nil, errFormat
		}
		return 4, header[envelopeStart : envelopeStart+int(length)], nil
	default:
		return 0, nil, errFormat
	}
}

func (v *volume) writeLogHeader(w io.Writer) error {
	if v.tree.Version == 3 {
		_, err := io.WriteString(w, logMagic)
		return err
	}
	if v.tree.Version != 4 || len(v.envelope) == 0 || len(v.envelope) > page-envelopeStart {
		return errFormat
	}
	var header [page]byte
	copy(header[:], portableMagic)
	binary.LittleEndian.PutUint32(header[len(portableMagic):], uint32(len(v.envelope)))
	copy(header[envelopeStart:], v.envelope)
	_, err := w.Write(header[:])
	return err
}

func unlockContainer(path string, prompt promptFunc) (*age.HybridIdentity, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("container must be a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var prefix [len(portableMagic)]byte
	if _, err = f.ReadAt(prefix[:], 0); err != nil {
		return nil, err
	}
	if string(prefix[:]) == sqlitev5.Magic {
		identity, _, err := sqlitev5.Header(f)
		if err != nil {
			return nil, err
		}
		return unlockEnvelope(identity, prompt)
	}
	if string(prefix[:]) != portableMagic {
		return nil, errors.New("expected a v4 or v5 container, supply KEY before CONTAINER for separate-key volumes")
	}
	_, wrapped, err := readLogHeader(f)
	if err != nil {
		return nil, err
	}
	return unlockEnvelope(wrapped, prompt)
}

func lockContainer(path string) (*os.File, error) { return hostfile.LockContainer(path) }

// Publish a complete new inode. Never overwrite a live key slot in place
// or leave the old passphrase wrapper in a fallback slot.
func changeContainerPassword(path string, f *os.File, prompt promptFunc) error {
	lock, err := lockContainer(path)
	if err != nil {
		return err
	}
	defer lock.Close()
	old, err := f.Stat()
	if err != nil {
		return err
	}
	current, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(old, current) {
		return errors.New("container changed, retry")
	}
	var prefix [len(portableMagic)]byte
	if _, err = f.ReadAt(prefix[:], 0); err != nil {
		return err
	}
	if string(prefix[:]) == sqlitev5.Magic {
		identity, _, err := sqlitev5.Header(f)
		if err != nil {
			return err
		}
		id, err := unlockEnvelope(identity, prompt)
		if err != nil {
			return err
		}
		db, err := sqlitev5.Open(f, id, true)
		if err != nil {
			return err
		}
		if err = db.Close(); err != nil {
			return err
		}
		identity, err = wrapIdentity(id, prompt)
		if err != nil {
			return err
		}
		return atomicContainer(path, false, func(dst *os.File) error { return sqlitev5.Rewrap(f, dst, identity) })
	}
	_, wrapped, err := readLogHeader(f)
	if err != nil {
		return err
	}
	id, err := unlockEnvelope(wrapped, prompt)
	if err != nil {
		return err
	}
	v, err := loadLog(path, f, id)
	if err != nil {
		return err
	}
	v.envelope, err = wrapIdentity(id, prompt)
	if err != nil {
		return err
	}
	return atomicContainer(path, false, func(dst *os.File) error {
		if err := v.writeLogHeader(dst); err != nil {
			return err
		}
		_, err := io.CopyN(dst, io.NewSectionReader(f, page, old.Size()-page), old.Size()-page)
		return err
	})
}

// An optional separate-key source is verified and copied to a fresh
// identity, so possession of the source key grants no access to the copy.
func createPortable(dest, source string, oldID *age.HybridIdentity, prompt promptFunc) error {
	if _, err := os.Lstat(dest); err == nil {
		return os.ErrExist
	} else if !os.IsNotExist(err) {
		return err
	}
	v := &volume{tree: snapshot{Root: &entry{Children: make(map[string]*entry)}}}
	var src *os.File
	if oldID != nil {
		info, err := os.Lstat(source)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("migration requires a regular source file")
		}
		lock, err := lockContainer(source)
		if err != nil {
			return err
		}
		defer lock.Close()
		f, err := os.Open(source)
		if err != nil {
			return err
		}
		defer f.Close()
		v, err = loadFile(source, f, oldID)
		if err != nil {
			return err
		}
		switch v.tree.Version {
		case 1:
			if err = v.splitInline(); err != nil {
				return err
			}
		case 2, 3:
			src = f
		default:
			return errors.New("expected a separate-key source")
		}
	}
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		return err
	}
	v.envelope, err = wrapIdentity(id, prompt)
	if err != nil {
		return err
	}
	v.path = dest
	v.to = id.Recipient()
	v.tree.Version = 4
	v.tree.Generation = 0
	if err = v.validate(v.tree.Root, 0); err != nil {
		return err
	}
	return v.saveLog(true, src)
}
