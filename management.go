package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"

	"filippo.io/age"
)

type mountRecord struct {
	path, source string
	pqfs         bool
}

// mountinfo quotes whitespace and backslashes with octal escapes.
var unescapeMount = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

func parseMounts(data string) []mountRecord {
	var mounts []mountRecord
	for line := range strings.Lines(data) {
		left, right, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		fields := strings.Split(left, " ")
		fs := strings.Split(right, " ")
		if len(fields) < 6 || len(fs) < 3 {
			continue
		}
		mounts = append(mounts, mountRecord{unescapeMount.Replace(fields[4]), fs[1], fs[0] == "fuse.pqfs"})
	}
	return mounts
}

func mounts() ([]mountRecord, error) {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	return parseMounts(string(data)), nil
}

// The source identifies a daemon and its open lock descriptor. Keep paths
// out of mount metadata and avoid maintaining a separate PID registry.
func (m mountRecord) details() (string, string, string) {
	var version, pid, fd int
	if n, _ := fmt.Sscanf(m.source, "pqfs:v%d:%d:%d", &version, &pid, &fd); n != 3 || pid <= 0 || fd < 0 {
		return "-", "-", "-"
	}
	path, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%d", pid, fd))
	if err != nil || !strings.HasSuffix(path, ".lock") {
		return "-", fmt.Sprintf("v%d", version), "-"
	}
	return strings.TrimSuffix(path, ".lock"), fmt.Sprintf("v%d", version), strconv.Itoa(pid)
}

func displayPath(path string) string {
	quoted := strconv.Quote(path)
	return quoted[1 : len(quoted)-1]
}

func status(w io.Writer) error {
	list, err := mounts()
	if err != nil {
		return err
	}
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	found := false
	for _, m := range list {
		if !m.pqfs {
			continue
		}
		if !found {
			fmt.Fprintln(table, "CONTAINER\tMOUNTPOINT\tVERSION\tPID\tSTATUS")
			found = true
		}
		path, version, pid := m.details()
		state := "mounted"
		if _, err := os.Lstat(m.path); errors.Is(err, syscall.ENOTCONN) {
			state = "disconnected"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\n", displayPath(path), displayPath(m.path), version, pid, state)
	}
	if !found {
		fmt.Fprintln(table, "No pqfs mounts.")
	}
	return table.Flush()
}

func unmount(path string) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		path = resolved
	} else if !errors.Is(err, syscall.ENOTCONN) {
		return err
	}
	list, err := mounts()
	if err != nil {
		return err
	}
	found := false
	for _, m := range list {
		if m.path != path {
			continue
		}
		if !m.pqfs || found {
			return errors.New("refusing to unmount unrelated or stacked mount")
		}
		found = true
	}
	if !found {
		return errors.New("not a pqfs mountpoint")
	}
	cmd := exec.Command("fusermount3", "-u", path)
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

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
