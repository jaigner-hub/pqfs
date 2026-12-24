package sqlitev5

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"filippo.io/age"
	"io/fs"
	"os"
)

const testWorkFactor = 12

// Caller supplies a newly created exclusive file.
func createScratch(f *os.File, pass []byte) (*volume, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() != 0 || len(pass) == 0 {
		return nil, fs.ErrInvalid
	}
	pw, err := age.NewScryptRecipient(string(pass))
	if err != nil {
		return nil, err
	}
	pw.SetWorkFactor(testWorkFactor)
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		return nil, err
	}
	secret := []byte(id.String())
	defer clear(secret)
	identity, err := wrap(pw, secret)
	if err != nil {
		return nil, err
	}
	return initialize(f, id, identity)
}
func unlockHeader(f *os.File, pass []byte) (*age.HybridIdentity, []byte, error) {
	identity, wrapped, err := Header(f)
	if err != nil {
		return nil, nil, err
	}
	pw, err := age.NewScryptIdentity(string(pass))
	if err != nil {
		return nil, nil, err
	}
	pw.SetMaxWorkFactor(testWorkFactor)
	secret, err := unwrap(pw, identity)
	if err != nil {
		return nil, nil, err
	}
	defer clear(secret)
	id, err := age.ParseHybridIdentity(string(secret))
	if err != nil {
		return nil, nil, err
	}
	return id, wrapped, nil
}

func openScratch(f *os.File, pass []byte) (*volume, error) {
	id, wrapped, err := unlockHeader(f, pass)
	if err != nil {
		return nil, err
	}
	return openWithIdentity(f, id, wrapped)
}
func scratchKey() cipher.AEAD {
	var key [32]byte
	rand.Read(key[:])
	block, err := aes.NewCipher(key[:])
	if err != nil {
		panic(err)
	}
	a, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		panic(err)
	}
	return a
}
