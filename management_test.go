package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMountInfo(t *testing.T) {
	list := parseMounts("123 1 0:3 / /test\\040dir\\134path rw shared:1 - fuse.pqfs pqfs:v3:42:8 rw\n124 1 0:4 / /other rw - fuse.other pqfs rw\n")
	if len(list) != 2 || !list[0].pqfs || list[0].path != `/test dir\path` || list[1].pqfs {
		t.Fatalf("unexpected mounts %v", list)
	}
	if err := unmount(t.TempDir()); err == nil {
		t.Fatal("accepted ordinary directory")
	}
}

func TestInfo(t *testing.T) {
	for _, version := range []string{"v1", "v2", "v3"} {
		t.Run(version, func(t *testing.T) {
			n, id := testFile(t)
			switch version {
			case "v2":
				n, id = chunkFile(t)
			case "v3":
				n, id = logNode(t)
			}
			var out bytes.Buffer
			if err := showInfo(&out, n.v.path, id); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"Format: " + version, "Files: 1", "Logical bytes: 8", "Container bytes:"} {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("missing %s", want)
				}
			}
			if strings.Contains(out.String(), "note") || strings.Contains(out.String(), "original") {
				t.Fatal("leaked contents")
			}
			if version == "v3" && !strings.Contains(out.String(), "Estimated reclaimable bytes: 0 ") {
				t.Fatal("unexpected waste")
			}
		})
	}
}

func TestAutomaticCompaction(t *testing.T) {
	n, id := logNode(t)
	path := n.v.path
	for range 8 {
		if _, errno := n.Write(t.Context(), nil, []byte("modified"), 0); errno != 0 {
			t.Fatal(errno)
		}
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	old := readBox(t, path)
	generation := n.v.tree.Generation
	if err = n.v.maybeCompact(f, 64<<20); err != nil || n.v.tree.Generation != generation {
		t.Fatal("ignored minimum", err)
	}
	// Fail before publication. Existing handles and the committed file survive.
	n.v.path = filepath.Join(t.TempDir(), "missing", "box")
	if err = n.v.maybeCompact(f, 1); err == nil {
		t.Fatal("expected failure")
	}
	n.v.path = path
	if !bytes.Equal(old, readBox(t, path)) {
		t.Fatal("changed original")
	}
	checkChunks(t, n, []byte("modified"))
	checkChunks(t, openLogNode(t, path, id), []byte("modified"))
	if err = n.v.maybeCompact(f, 1); err != nil {
		t.Fatal(err)
	}
	if len(readBox(t, path)) >= len(old) || n.v.tree.Generation != generation+1 {
		t.Fatal("did not compact")
	}
	checkChunks(t, n, []byte("modified"))
	if _, errno := n.Write(t.Context(), nil, []byte("after123"), 0); errno != 0 {
		t.Fatal(errno)
	}
	checkChunks(t, openLogNode(t, path, id), []byte("after123"))
}
