//go:build pqfsgui && windows && amd64 && !cgo

package main

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func registerExplorer(remove bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	root, err := registry.OpenKey(registry.CURRENT_USER, `Software\Classes`, registry.READ|registry.WRITE)
	if err != nil {
		return err
	}
	defer root.Close()
	defer windows.NewLazySystemDLL("shell32.dll").NewProc("SHChangeNotify").Call(0x08000000, 0, 0, 0) // SHCNE_ASSOCCHANGED
	return updateAssociation(root, exe, remove)
}

// Publish the extension last. Never edit Explorer's UserChoice or delete
// unrelated values, including verbs added by other applications.
func updateAssociation(root registry.Key, exe string, remove bool) error {
	const id = "pqfs.EncryptedContainer"
	entries := []struct{ key, value string }{
		{id + `\shell\open\command`, `"` + exe + `" "%1"`},
		{id + `\DefaultIcon`, `"` + exe + `",0`},
		{id, "pqfs encrypted container"},
		{".pqfs", id},
	}
	owned := false
	for _, e := range entries {
		k, err := registry.OpenKey(root, e.key, registry.QUERY_VALUE)
		if errors.Is(err, registry.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		value, _, err := k.GetStringValue("")
		k.Close()
		if errors.Is(err, registry.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if e.key == entries[0].key && value == e.value {
			owned = true
		}
		if value != e.value && !(remove && e.key == ".pqfs") {
			return fmt.Errorf("%s is registered to another application or copy of pqfs", e.key)
		}
	}
	if remove && !owned {
		return nil
	}
	if !remove {
		for _, e := range entries {
			k, _, err := registry.CreateKey(root, e.key, registry.SET_VALUE)
			if err != nil {
				return err
			}
			err = k.SetStringValue("", e.value)
			k.Close()
			if err != nil {
				return err
			}
		}
		return nil
	}
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		k, err := registry.OpenKey(root, e.key, registry.QUERY_VALUE|registry.SET_VALUE)
		if errors.Is(err, registry.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		value, _, err := k.GetStringValue("")
		if err == nil && value == e.value {
			err = k.DeleteValue("")
		}
		k.Close()
		if err != nil && !errors.Is(err, registry.ErrNotExist) {
			return err
		}
	}
	for _, key := range []string{entries[0].key, id + `\shell\open`, id + `\shell`, entries[1].key, id, ".pqfs"} {
		k, err := registry.OpenKey(root, key, registry.READ)
		if errors.Is(err, registry.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		info, err := k.Stat()
		k.Close()
		if err != nil {
			return err
		}
		if info.ValueCount == 0 && info.SubKeyCount == 0 {
			if err = registry.DeleteKey(root, key); err != nil {
				return err
			}
		}
	}
	return nil
}
