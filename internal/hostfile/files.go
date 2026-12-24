// Package hostfile provides the platform-specific file and publication
// operations shared by the storage engines.
package hostfile

import (
	"fmt"
	"os"
	"path/filepath"
)

// LockContainer acquires the persistent sidecar. Close it after all
// container handles are released, including after file replacement.
func LockContainer(path string) (*os.File, error) {
	lock, err := openSidecar(path + ".lock")
	if err != nil {
		return nil, err
	}
	if err = LockFile(lock); err != nil {
		lock.Close()
		return nil, fmt.Errorf("cannot lock container: %w", err)
	}
	return lock, nil
}

// AtomicContainer syncs and closes private ciphertext before publication.
func AtomicContainer(path string, create bool, write func(*os.File) error) error {
	dir := filepath.Dir(path)
	f, err := privateTemp(dir)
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
	return publish(f.Name(), path, create)
}
