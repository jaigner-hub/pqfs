package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"filippo.io/age"
	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

func main() {
	log.SetFlags(0)
	if err := run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}
func run(a []string) error {
	if len(a) == 2 && a[0] == "keygen" {
		id, err := age.GenerateHybridIdentity()
		if err != nil {
			return err
		}
		return atomicFile(a[1], true, func(w io.Writer) error { _, err := fmt.Fprintln(w, id.String()); return err })
	}
	if !(len(a) == 3 && (a[0] == "init" || a[0] == "check") || len(a) == 4 && (a[0] == "mount" || a[0] == "migrate")) {
		return errors.New("usage: pqfs keygen KEY | pqfs init KEY CONTAINER | pqfs check KEY CONTAINER | pqfs migrate KEY SOURCE DEST | pqfs mount KEY CONTAINER MOUNTPOINT")
	}
	id, err := readKey(a[1])
	if err != nil {
		return err
	}
	path, err := filepath.Abs(a[2])
	if err != nil {
		return err
	}
	if a[0] == "init" {
		v := volume{path: path, to: id.Recipient(), tree: snapshot{Version: 2, Root: &entry{Children: make(map[string]*entry)}}}
		return v.save(true)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("container must be a regular file")
	}
	if a[0] == "migrate" {
		return migrate(path, a[3], id)
	}
	if a[0] == "check" {
		v, err := load(path, id)
		if err == nil {
			fmt.Printf("pqfs v%d verified, %d entries\n", v.tree.Version, v.last-1)
		}
		return err
	}
	mount, err := filepath.EvalSymlinks(a[3])
	if err != nil {
		return err
	}
	mount, err = filepath.Abs(mount)
	if err != nil {
		return err
	}
	items, err := os.ReadDir(mount)
	if err != nil {
		return err
	}
	if len(items) > 0 {
		return errors.New("mountpoint must be empty")
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if strings.HasPrefix(real, mount+"/") {
		return errors.New("container must be outside mountpoint")
	}
	lock, err := os.OpenFile(real+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("cannot lock container: %w", err)
	}
	v, err := load(real, id)
	if err != nil {
		return err
	}
	server, err := fs.Mount(mount, &node{v: v, e: v.tree.Root}, &fs.Options{
		UID: uint32(os.Getuid()), GID: uint32(os.Getgid()),
		MountOptions: fuse.MountOptions{Name: "pqfs", FsName: "pqfs", Options: []string{"default_permissions", "noexec", "nodev", "nosuid"}},
	})
	if err != nil {
		return err
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	done := make(chan struct{})
	go func() { server.Wait(); close(done) }()
	log.Printf("mounted %s", mount)
	for {
		select {
		case <-done:
			return nil
		case <-signals:
			if err := server.Unmount(); err != nil {
				log.Print(err)
			}
		}
	}
}
