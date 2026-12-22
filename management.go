//go:build linux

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
