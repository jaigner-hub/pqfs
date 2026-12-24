package hostfile

import (
	"log"
	"os"
	"path/filepath"
	"syscall"
)

func LockFile(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) }

func openSidecar(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
}

func privateTemp(dir string) (*os.File, error) { return os.CreateTemp(dir, ".pqfs-*") }

// CreatePrivate creates a new file exclusively for the current user.
func CreatePrivate(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
}

func publish(temp, path string, create bool) error {
	dir := filepath.Dir(path)
	var err error
	if create {
		err = os.Link(temp, path)
	} else {
		err = os.Rename(temp, path)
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

func OpenForReplacement(path string, writable bool) (*os.File, error) {
	if writable {
		return os.OpenFile(path, os.O_RDWR, 0)
	}
	return os.Open(path)
}
