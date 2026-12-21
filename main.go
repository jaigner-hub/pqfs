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
	if len(a) == 1 && a[0] == "status" {
		return status(os.Stdout)
	}
	if len(a) == 2 && a[0] == "unmount" {
		return unmount(a[1])
	}
	if len(a) >= 1 && a[0] == "--mount-worker" && (len(a) == 4 || len(a) == 5 && (a[1] == "--auto-compact" || a[1] == "--no-auto-compact")) {
		return mountWorker(a[1:])
	}
	var compaction string
	if len(a) > 0 && a[0] == "mount" {
		foreground := false
		args := a[1:]
		for len(args) > 0 && strings.HasPrefix(args[0], "--") {
			switch args[0] {
			case "--foreground":
				foreground = true
			case "--auto-compact", "--no-auto-compact":
				if compaction != "" && compaction != args[0] {
					return errors.New("conflicting compaction options")
				}
				compaction = args[0]
			default:
				return fmt.Errorf("unknown mount option %q", args[0])
			}
			args = args[1:]
		}
		if len(args) != 3 {
			return errors.New("usage: pqfs mount [--foreground] [--no-auto-compact] KEY CONTAINER MOUNTPOINT")
		}
		if !foreground {
			return backgroundMount(args, compaction)
		}
		a = append([]string{"mount"}, args...)
	}
	return runWithStatus(a, nil, compaction)
}

func runWithStatus(a []string, status *os.File, compaction string) error {
	if len(a) == 2 && a[0] == "keygen" {
		id, err := age.GenerateHybridIdentity()
		if err != nil {
			return err
		}
		return atomicFile(a[1], true, func(w io.Writer) error { _, err := fmt.Fprintln(w, id.String()); return err })
	}
	if !(len(a) == 3 && (a[0] == "init" || a[0] == "init-log" || a[0] == "check" || a[0] == "info") || len(a) == 4 && (a[0] == "mount" || a[0] == "compact" || a[0] == "migrate")) {
		return errors.New("usage: pqfs status | pqfs unmount MOUNTPOINT | pqfs info KEY CONTAINER | pqfs keygen KEY | pqfs init KEY CONTAINER | pqfs init-log KEY CONTAINER | pqfs compact KEY SOURCE DEST | pqfs check KEY CONTAINER | pqfs migrate KEY SOURCE DEST | pqfs mount [--foreground] [--no-auto-compact] KEY CONTAINER MOUNTPOINT")
	}
	id, err := readKey(a[1])
	if err != nil {
		return err
	}
	path, err := filepath.Abs(a[2])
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
		return compact(path, a[3], id)
	}
	if a[0] == "migrate" {
		return migrate(path, a[3], id)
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
	if compaction == "--auto-compact" && v.tree.Version != 3 {
		return errors.New("--auto-compact requires a v3 container")
	}
	v.autoCompact = v.tree.Version == 3 && compaction != "--no-auto-compact"
	if status != nil {
		// All paths used after startup are absolute. Release the caller's cwd.
		if err = os.Chdir("/"); err != nil {
			return err
		}
	}
	server, err := fs.Mount(mount, &node{v: v, e: v.tree.Root}, &fs.Options{
		UID: uint32(os.Getuid()), GID: uint32(os.Getgid()),
		MountOptions: fuse.MountOptions{Name: "pqfs", FsName: fmt.Sprintf("pqfs:v%d:%d:%d", v.tree.Version, os.Getpid(), lock.Fd()), Options: []string{"default_permissions", "noexec", "nodev", "nosuid"}},
	})
	if err != nil {
		return err
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	done := make(chan struct{})
	go func() { server.Wait(); close(done) }()
	// fs.Mount waits for the kernel mount handshake and starts serving.
	if status != nil {
		if _, err = status.WriteString("ready"); err != nil {
			if unmountErr := server.Unmount(); unmountErr != nil {
				log.Print(unmountErr)
			} else {
				return err
			}
		}
		status.Close()
	}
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
