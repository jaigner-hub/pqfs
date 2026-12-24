package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"filippo.io/age"
)

type storageStats struct {
	files, dirs, chunks int
	logical, ciphertext int64
}

func (s *storageStats) count(e *entry) {
	if e.Children != nil {
		s.dirs++
		for _, child := range e.Children {
			s.count(child)
		}
		return
	}
	s.files++
	s.logical += e.size()
	s.chunks += len(e.Blocks)
	for _, b := range e.Blocks {
		s.ciphertext += int64(b.Length)
	}
}

// Index size can shift slightly when packed positions change digit counts.
func (s storageStats) obsolete(index int64) int64 { return index - logStart - s.ciphertext }

func showInfo(w io.Writer, path string, id *age.HybridIdentity) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	v, err := loadFile(path, f, id)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	var s storageStats
	s.count(v.tree.Root)
	var report strings.Builder
	fmt.Fprintf(&report, "Format: v%d\nFiles: %d\nDirectories (excluding root): %d\nLogical bytes: %d\nContainer bytes: %d\n", v.tree.Version, s.files, s.dirs-1, s.logical, info.Size())
	if v.tree.Version == 5 {
		fmt.Fprintf(&report, "SQLite database bytes: %d\nDatabase limit: 256 MiB\n", v.dbBytes)
		_, err = io.WriteString(w, report.String())
		return err
	}
	if v.tree.Version >= 2 {
		fmt.Fprintf(&report, "Live chunks: %d\nEncrypted chunk bytes: %d\n", s.chunks, s.ciphertext)
	}
	if v.tree.Version >= 3 {
		h, err := latest(f)
		if err != nil {
			return err
		}
		if h.generation != v.tree.Generation || h.index != v.tree.Index || info.Size() < h.index+h.length {
			return errors.New("container changed during inspection, retry")
		}
		tail := info.Size() - h.index - h.length
		waste := s.obsolete(h.index) + tail
		fmt.Fprintf(&report, "Generation: %d\nEncrypted index bytes: %d\nUnpublished tail bytes: %d\nEstimated reclaimable bytes: %d (%.1f%%)\n", h.generation, h.length, tail, waste, 100*float64(waste)/float64(info.Size()))
	}
	_, err = io.WriteString(w, report.String())
	return err
}
