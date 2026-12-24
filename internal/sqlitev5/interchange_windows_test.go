//go:build windows

package sqlitev5

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Run only against an explicitly selected WSL Ubuntu installation.
// One process owns the scratch file at a time.
func TestWSLInterchange(t *testing.T) {
	if os.Getenv("PQFS_TEST_SQLITE_WSL") != "1" {
		t.Skip("opt-in Windows/WSL interchange")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	wsl := func(args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "wsl.exe", append([]string{"-d", "Ubuntu", "--"}, args...)...)
	}
	f, pass, v := fixture(t)
	run(t, v, "rwc", func(db *sql.DB) {
		tr := session(t, db, true, false)
		addNode(t, tr, rootID, "source", false)
		h := openNode(t, tr, rootID, "source")
		must(t, h.write([]byte{1, 2}, chunkSize-1))
		must(t, h.close())
	})
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(f.Name())
	path, err := wsl("wslpath", "-u", filepath.ToSlash(dir)).Output()
	if err != nil {
		t.Fatal(err)
	}
	bin := strings.TrimSpace(string(path)) + "/linux.test"
	if out, err := wsl("env", "CGO_ENABLED=0", "go", "test", "-c", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	cmd := wsl("env", "PQFS_SQLITE_TEST_CHILD=exchange", bin, "-test.run=^TestScratchWorker$")
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(pass)
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	disk, err := os.Open(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()
	v, err = openScratch(disk, pass)
	if err != nil {
		t.Fatal(err)
	}
	run(t, v, "ro", func(db *sql.DB) {
		h := openNode(t, session(t, db, false, true), rootID, "updated")
		expectRead(t, h, chunkSize-1, []byte{1, 2, 3})
		must(t, h.close())
		check(t, db, "PRAGMA integrity_check", "ok")
	})
}

func TestBlockedPasswordReplacement(t *testing.T) {
	f, pass, v := fixture(t)
	withTreeFile(t, v, chunkSize, func(h treeFile) { must(t, h.write([]byte{1}, 0)) })
	// This ordinary open handle denies delete sharing on Windows.
	before, err := os.ReadFile(f.Name())
	must(t, err)
	if changeScratchPassword(f.Name(), pass, pass[:16], pass[:16]) == nil {
		t.Fatal("unexpected replacement")
	}
	after, err := os.ReadFile(f.Name())
	must(t, err)
	if !bytes.Equal(before, after) {
		t.Fatal("blocked publication damaged original")
	}
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(f.Name()), ".pqfs-*"))
	must(t, err)
	if len(matches) > 0 {
		t.Fatal("staging file remained")
	}
	must(t, f.Close())
	must(t, changeScratchPassword(f.Name(), pass, pass[:16], pass[:16]))
}
