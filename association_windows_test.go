//go:build pqfsgui && windows && amd64 && !cgo

package main

import (
	"crypto/rand"
	"golang.org/x/sys/windows/registry"
	"testing"
)

func TestAssociation(t *testing.T) {
	path := `Software\pqfs-test-` + rand.Text()
	root, existing, err := registry.CreateKey(registry.CURRENT_USER, path, registry.ALL_ACCESS)
	if err != nil || existing {
		t.Fatal(err)
	}
	defer registry.DeleteKey(registry.CURRENT_USER, path)
	defer root.Close()
	const exe = `C:\Program Files\pqfs\pqfs-gui.exe`
	for _, remove := range []bool{false, true, true} {
		if err := updateAssociation(root, exe, remove); err != nil {
			t.Fatal(err)
		}
	}
	if s, err := root.Stat(); err != nil || s.SubKeyCount != 0 {
		t.Fatal(s, err)
	}
	for range 2 {
		if err := updateAssociation(root, exe, false); err != nil {
			t.Fatal(err)
		}
	}
	k, err := registry.OpenKey(root, `pqfs.EncryptedContainer\shell\open\command`, registry.READ)
	if err != nil {
		t.Fatal(err)
	}
	cmd, _, err := k.GetStringValue("")
	k.Close()
	if err != nil || cmd != `"C:\Program Files\pqfs\pqfs-gui.exe" "%1"` {
		t.Fatal(cmd, err)
	}
	if updateAssociation(root, exe+"2", true) == nil {
		t.Fatal("removed another installation")
	}
	ext, err := registry.OpenKey(root, ".pqfs", registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer ext.Close()
	if err = ext.SetStringValue("", "Other"); err != nil {
		t.Fatal(err)
	}
	if updateAssociation(root, exe, false) == nil {
		t.Fatal("replaced other application")
	}
	if err = updateAssociation(root, exe, true); err != nil {
		t.Fatal(err)
	}
	if v, _, err := ext.GetStringValue(""); err != nil || v != "Other" {
		t.Fatal(v, err)
	}
	if err = registry.DeleteKey(root, ".pqfs"); err != nil {
		t.Fatal(err)
	}
	if s, err := root.Stat(); err != nil || s.SubKeyCount != 0 {
		t.Fatal(s, err)
	}
}
