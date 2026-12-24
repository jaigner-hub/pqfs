package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"pqfs/internal/hostfile"

	"golang.org/x/sys/windows"
)

func privateFile(path string, info os.FileInfo) bool {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	want, err := hostfile.PrivateDescriptor()
	return err == nil && sd.String() == want.String()
}

func killSelf() error                  { return windows.TerminateProcess(windows.CurrentProcess(), 42) }
func killed(exit *exec.ExitError) bool { return exit.ExitCode() == 42 }

func TestBlockedReplacement(t *testing.T) {
	n, id := testFile(t)
	path := n.v.path
	before := readBox(t, path)
	// An external reader denying delete sharing must not trigger a copy fallback.
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, errno := n.write([]byte("modified"), 0); errno == 0 {
		t.Fatal("replaced busy file")
	}
	checkFile(t, n, id, []byte("original"))
	if !bytes.Equal(before, readBox(t, path)) {
		t.Fatal("changed original")
	}
	files, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(files) != 1 {
		t.Fatal("temporary file left behind", err)
	}
}

func TestPrivateBeforeWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "volume.pqfs")
	err := atomicContainer(path, true, func(f *os.File) error {
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if !privateFile(f.Name(), info) {
			t.Error("temporary file is not private")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = atomicFile(path+":stream", true, func(io.Writer) error { return nil }); err == nil {
		t.Fatal("published alternate stream")
	}
}

func TestInvalidWindowsMountCommands(t *testing.T) {
	for _, command := range []string{"mount", "--mount-worker", "unmount"} {
		if err := run([]string{command}); err == nil {
			t.Fatal("accepted", command)
		}
	}
}
