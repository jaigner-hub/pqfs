package main

import "testing"

func TestMountInfo(t *testing.T) {
	list := parseMounts("123 1 0:3 / /test\\040dir\\134path rw shared:1 - fuse.pqfs pqfs:v3:42:8 rw\n124 1 0:4 / /other rw - fuse.other pqfs rw\n")
	if len(list) != 2 || !list[0].pqfs || list[0].path != `/test dir\path` || list[1].pqfs {
		t.Fatalf("unexpected mounts %v", list)
	}
	if err := unmount(t.TempDir()); err == nil {
		t.Fatal("accepted ordinary directory")
	}
}
