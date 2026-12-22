//go:build linux

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"filippo.io/age"
	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

const mountUsage = "pqfs mount [--foreground] [--read-only] [--idle-timeout DURATION] [--no-auto-compact] [KEY] CONTAINER MOUNTPOINT"

type mountOptions struct {
	foreground, readOnly, compact, noCompact bool
	idle                                     time.Duration
}

func parseMount(args []string) (mountOptions, []string, error) {
	var opts mountOptions
	flags := flag.NewFlagSet("mount", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(&opts.foreground, "foreground", false, "")
	flags.BoolVar(&opts.readOnly, "read-only", false, "")
	flags.BoolVar(&opts.compact, "auto-compact", false, "")
	flags.BoolVar(&opts.noCompact, "no-auto-compact", false, "")
	flags.Func("idle-timeout", "", func(value string) error {
		duration, err := time.ParseDuration(value)
		if err != nil || duration <= 0 {
			return errors.New("expected a positive duration such as 15m")
		}
		opts.idle = duration
		return nil
	})
	if err := flags.Parse(args); err != nil {
		return opts, nil, err
	}
	if flags.NArg() != 2 && flags.NArg() != 3 {
		return opts, nil, errors.New("usage: " + mountUsage)
	}
	if opts.compact && (opts.noCompact || opts.readOnly) {
		return opts, nil, errors.New("conflicting compaction options")
	}
	return opts, flags.Args(), nil
}

func startMount(args []string) error {
	opts, paths, err := parseMount(args)
	if err != nil {
		return err
	}
	var id *age.HybridIdentity
	if len(paths) == 2 {
		id, err = unlockContainer(paths[0], promptPassword)
	} else {
		id, err = readKey(paths[0])
	}
	if err != nil {
		return err
	}
	if !opts.foreground {
		return backgroundMount(args, paths[len(paths)-1], id)
	}
	return serveMount(paths, id, opts, nil)
}

func serveMount(paths []string, id *age.HybridIdentity, opts mountOptions, status *os.File) error {
	path, err := filepath.Abs(paths[len(paths)-2])
	if err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("container must be a regular file")
	}
	mount, err := filepath.EvalSymlinks(paths[len(paths)-1])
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
	lock, err := lockContainer(real)
	if err != nil {
		return err
	}
	defer lock.Close()
	v, err := load(real, id)
	if err != nil {
		return err
	}
	if opts.compact && v.tree.Version < 3 {
		return errors.New("--auto-compact requires a v3 or v4 container")
	}
	v.autoCompact = v.tree.Version >= 3 && !opts.noCompact && !opts.readOnly
	if status != nil {
		// All paths used after startup are absolute. Release the caller's cwd.
		if err = os.Chdir("/"); err != nil {
			return err
		}
	}
	v.readOnly = opts.readOnly
	options := []string{"default_permissions", "noexec", "nodev", "nosuid"}
	if opts.readOnly {
		options = append(options, "ro")
	}
	if opts.idle > 0 {
		v.lastActivity = time.Now()
	}
	server, err := fs.Mount(mount, &node{fileNode: fileNode{v: v, e: v.tree.Root}}, &fs.Options{
		UID: uint32(os.Getuid()), GID: uint32(os.Getgid()),
		MountOptions: fuse.MountOptions{Name: "pqfs", FsName: fmt.Sprintf("pqfs:v%d:%d:%d", v.tree.Version, os.Getpid(), lock.Fd()), Options: options},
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
	var timer *time.Timer
	var idle <-chan time.Time
	if opts.idle > 0 {
		timer = time.NewTimer(opts.idle)
		defer timer.Stop()
		idle = timer.C
	}
	log.Printf("mounted %s", mount)
	for {
		select {
		case <-done:
			return nil
		case <-idle:
			v.Lock()
			remaining := opts.idle - time.Since(v.lastActivity)
			v.Unlock()
			if remaining > 0 {
				timer.Reset(remaining)
				continue
			}
			// Never hold the volume lock across Unmount. The kernel may
			// need another callback to finish before it can detach.
			if err := server.Unmount(); err != nil {
				log.Printf("idle unmount failed, will retry: %v", err)
				timer.Reset(max(opts.idle, time.Second))
			}
		case <-signals:
			if err := server.Unmount(); err != nil {
				log.Print(err)
			}
		}
	}
}

const mountCommands = " | pqfs status | pqfs unmount MOUNTPOINT | " + mountUsage

func mountCommand(a []string) error {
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
	return usage
}
