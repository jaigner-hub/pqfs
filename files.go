package main

import (
	"os"

	"pqfs/internal/hostfile"
)

func openForReplacement(path string, writable bool) (*os.File, error) {
	return hostfile.OpenForReplacement(path, writable)
}

func lockFile(f *os.File) error { return hostfile.LockFile(f) }
