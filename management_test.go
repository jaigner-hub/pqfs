package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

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
		if _, errno := n.write([]byte("modified"), 0); errno != 0 {
			t.Fatal(errno)
		}
	}
	f, err := openForReplacement(path, false)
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
	if _, errno := n.write([]byte("after123"), 0); errno != 0 {
		t.Fatal(errno)
	}
	checkChunks(t, openLogNode(t, path, id), []byte("after123"))
}
