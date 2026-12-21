package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"

	"filippo.io/age"
)

var usage = errors.New("usage: pqfs init [KEY] CONTAINER | pqfs init-log KEY CONTAINER | pqfs keygen [--passphrase] KEY | pqfs passwd KEY_OR_CONTAINER | pqfs check [KEY] CONTAINER | pqfs info [KEY] CONTAINER | pqfs compact [KEY] SOURCE DEST | pqfs migrate [--embed] KEY SOURCE DEST | pqfs status | pqfs unmount MOUNTPOINT | " + mountUsage)

func main() {
	log.SetFlags(0)
	if err := run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(a []string) error {
	if len(a) == 1 && a[0] == "status" {
		return status(os.Stdout)
	}
	if len(a) == 2 && a[0] == "unmount" {
		return unmount(a[1])
	}
	if len(a) > 0 && a[0] == "--mount-worker" {
		return mountWorker(a[1:])
	}
	if len(a) > 0 && a[0] == "mount" {
		return startMount(a[1:])
	}
	if len(a) == 2 && a[0] == "passwd" {
		return changePassword(a[1], promptPassword)
	}
	if len(a) > 0 && a[0] == "keygen" {
		protected := len(a) == 3 && a[1] == "--passphrase"
		if !protected && (len(a) != 2 || a[1] == "--passphrase") {
			return errors.New("usage: pqfs keygen [--passphrase] KEY")
		}
		id, err := age.GenerateHybridIdentity()
		if err != nil {
			return err
		}
		if protected {
			return protectKey(a[2], id, true, promptPassword)
		}
		return atomicFile(a[1], true, func(w io.Writer) error { _, err := fmt.Fprintln(w, id.String()); return err })
	}
	if len(a) == 2 && a[0] == "init" {
		return createPortable(a[1], "", nil, promptPassword)
	}
	if len(a) == 5 && a[0] == "migrate" && a[1] == "--embed" {
		id, err := readKey(a[2])
		if err != nil {
			return err
		}
		return createPortable(a[4], a[3], id, promptPassword)
	}
	if len(a) < 2 {
		return usage
	}
	var id *age.HybridIdentity
	var err error
	var path string
	var dest string
	switch {
	case len(a) == 2 && (a[0] == "check" || a[0] == "info"), len(a) == 3 && a[0] == "compact":
		path = a[1]
		id, err = unlockContainer(path, promptPassword)
		if len(a) == 3 {
			dest = a[2]
		}
	case len(a) == 3 && (a[0] == "init" || a[0] == "init-log" || a[0] == "check" || a[0] == "info"), len(a) == 4 && (a[0] == "compact" || a[0] == "migrate"):
		path = a[2]
		id, err = readKey(a[1])
		if len(a) == 4 {
			dest = a[3]
		}
	default:
		return usage
	}
	if err != nil {
		return err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return err
	}
	if a[0] == "init" || a[0] == "init-log" {
		v := volume{path: path, to: id.Recipient(), tree: snapshot{Version: 2, Root: &entry{Children: make(map[string]*entry)}}}
		if a[0] == "init-log" {
			v.tree.Version = 3
		}
		return v.save(true)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("container must be a regular file")
	}
	if a[0] == "compact" {
		return compact(path, dest, id)
	}
	if a[0] == "migrate" {
		return migrate(path, dest, id)
	}
	if a[0] == "info" {
		return showInfo(os.Stdout, path, id)
	}
	if a[0] == "check" {
		v, err := load(path, id)
		if err == nil {
			fmt.Printf("pqfs v%d verified, %d entries\n", v.tree.Version, v.last-1)
		}
		return err
	}
	return errors.New("unknown command")
}
