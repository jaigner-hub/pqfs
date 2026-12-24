//go:build windows && amd64 && !cgo

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Microsoft/go-winio"
	"github.com/winfsp/cgofuse/fuse"
	"golang.org/x/sys/windows"
)

type driveStatus struct {
	Drive, Device, Container, Mode, Idle, Error string
	Version, PID                                int
	ExplorerOnly                                bool
}

func controlPipe(drive string) (name, sid string, err error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", "", err
	}
	var session uint32
	if err = windows.ProcessIdToSessionId(uint32(os.Getpid()), &session); err != nil {
		return "", "", err
	}
	sid = user.User.Sid.String()
	return fmt.Sprintf(`\\.\pipe\pqfs-v1-%s-%d-%c`, sid, session, drive[0]), sid, nil
}

// Query the drive mapping without opening the volume. Status polling must
// not keep a mount awake. Reject aliases stacked over a live mapping.
func driveDevice(drive string) (string, error) {
	name, err := windows.UTF16PtrFromString(drive)
	if err != nil {
		return "", err
	}
	buf := make([]uint16, 4096)
	n, err := windows.QueryDosDevice(name, &buf[0], uint32(len(buf)))
	if err != nil {
		return "", err
	}
	return singleDevice(buf[:n])
}

func singleDevice(buf []uint16) (string, error) {
	end := 0
	for end < len(buf) && buf[end] != 0 {
		end++
	}
	for _, c := range buf[end:] {
		if c != 0 {
			return "", errors.New("stacked drive mappings")
		}
	}
	if end == 0 {
		return "", errors.New("missing drive mapping")
	}
	return windows.UTF16ToString(buf[:end]), nil
}

func queryDrive(drive, command string) (driveStatus, error) {
	return queryExpectedDrive(drive, command, "")
}

func unmountSelected(selected driveStatus) error {
	if selected.Device == "" {
		return errors.New("select a mounted drive")
	}
	return retryBusyUnmount(func() error {
		_, err := queryExpectedDrive(selected.Drive, "unmount", selected.Device)
		return err
	}, time.Sleep)
}

type busyDrive struct {
	message      string
	explorerOnly bool
}

func (e busyDrive) Error() string { return e.message }

// A release callback may trail the Explorer window closing. Retry only
// explicit busy replies, never ambiguous transport or mapping failures.
func retryBusyUnmount(attempt func() error, pause func(time.Duration)) error {
	for i := 0; ; i++ {
		err := attempt()
		var busy busyDrive
		if !errors.As(err, &busy) || i >= 24 || (i >= 4 && !busy.explorerOnly) {
			return err
		}
		pause(time.Second / 4)
	}
}

func queryExpectedDrive(drive, command, expected string) (driveStatus, error) {
	var result driveStatus
	name, _, err := controlPipe(drive)
	if err != nil {
		return result, err
	}
	device, err := driveDevice(drive)
	if err != nil {
		return result, err
	}
	if expected != "" && device != expected {
		return result, errors.New("drive was replaced; refresh the list")
	}
	timeout := 500 * time.Millisecond
	conn, err := winio.DialPipe(name, &timeout)
	if err != nil {
		return result, err
	}
	defer conn.Close()
	deadline := 2 * time.Second
	if command == "unmount" {
		deadline = 30 * time.Second
	}
	conn.SetDeadline(time.Now().Add(deadline))
	if err = json.NewEncoder(conn).Encode([2]string{command, device}); err != nil {
		return result, err
	}
	if err = json.NewDecoder(io.LimitReader(conn, 256<<10)).Decode(&result); err != nil {
		return result, err
	}
	if result.Drive != drive || result.Device != device {
		return result, errors.New("drive mapping changed")
	}
	if command == "unmount" && strings.HasPrefix(result.Error, "drive is busy") {
		return result, busyDrive{result.Error, result.ExplorerOnly}
	}
	if result.Error != "" {
		return result, errors.New(result.Error)
	}
	return result, nil
}

func windowsDrives() ([]driveStatus, error) {
	var drives []driveStatus
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil, err
	}
	for i := 0; i < 26; i++ {
		if mask&(1<<i) == 0 {
			continue
		}
		s, err := queryDrive(string(rune('A'+i))+":", "status")
		if err != nil {
			continue
		}
		drives = append(drives, s)
	}
	return drives, nil
}

func windowsStatus(w io.Writer) error {
	drives, err := windowsDrives()
	if err != nil {
		return err
	}
	out := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(out, "DRIVE\tFORMAT\tMODE\tPID\tIDLE\tCONTAINER")
	for _, s := range drives {
		fmt.Fprintf(out, "%s\tv%d\t%s\t%d\t%s\t%s\n", s.Drive, s.Version, s.Mode, s.PID, s.Idle, s.Container)
	}
	return out.Flush()
}

func windowsUnmount(drive string) error {
	if strings.EqualFold(drive, "auto") {
		return errors.New("specify a mounted drive letter")
	}
	drive, err := selectDrive(drive, 0)
	if err != nil {
		return err
	}
	device, err := driveDevice(drive)
	if err != nil {
		return err
	}
	if err = unmountSelected(driveStatus{Drive: drive, Device: device}); err != nil {
		return fmt.Errorf("cannot unmount %s (%w)", drive, err)
	}
	return nil
}

type controlRequest struct {
	conn            net.Conn
	command, device string
}

func acceptControls(listener net.Listener, requests chan<- controlRequest, stop <-chan struct{}) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		conn.SetDeadline(time.Now().Add(2 * time.Second))
		var msg [2]string
		if json.NewDecoder(io.LimitReader(conn, 16<<10)).Decode(&msg) != nil {
			conn.Close()
			continue
		}
		conn.SetDeadline(time.Now().Add(30 * time.Second))
		select {
		case requests <- controlRequest{conn, msg[0], msg[1]}:
		case <-stop:
			conn.Close()
			return
		}
	}
}

func sendStatus(conn net.Conn, s driveStatus, err error) {
	if err != nil {
		s.Error = err.Error()
		var busy busyDrive
		s.ExplorerOnly = errors.As(err, &busy) && busy.explorerOnly
	}
	json.NewEncoder(conn).Encode(s)
	conn.Close()
}

func (fs *windowsView) beginDetach(idle time.Duration, device string) (time.Duration, error) {
	var desktopPID uint32
	if shell := windows.GetShellWindow(); shell != 0 {
		windows.GetWindowThreadProcessId(shell, &desktopPID)
	}
	wait, err := fs.reserveDetach(idle, int(desktopPID))
	if idle == 0 && err != nil && desktopPID != 0 {
		fs.retryCleanup(device, int(desktopPID))
	}
	return wait, err
}

// After a mapped preview goes away, Windows can retain the file object
// past cleanup. A fresh open/close gives WinFsp another last-handle
// cleanup. Only Release clears a blocker; the next control request must
// still revalidate the device and pass the normal detach gate.
func (fs *windowsView) retryCleanup(device string, desktopPID int) {
	if desktopPID <= 0 || !strings.HasPrefix(device, `\Device\Volume{`) || !strings.HasSuffix(device, "}") {
		return
	}
	paths := make(map[string]bool)
	fs.v.Lock()
	for _, h := range fs.handles {
		if h.pid != desktopPID || (h.e != fs.v.tree.Root && !h.cleaned) {
			fs.v.Unlock()
			return
		}
		if len(paths) < 8 && h.cleaned && h.e.Children == nil && fs.lookup(h.cleanupPath) == h.e {
			paths[h.cleanupPath] = true
		}
	}
	fs.v.Unlock()
	// Reentering the mount needs the volume mutex. Address the original
	// device directly so a reassigned letter cannot redirect the probe.
	for path := range paths {
		name, err := windows.UTF16PtrFromString(`\\?\GLOBALROOT` + device + strings.ReplaceAll(path, "/", `\`))
		if err != nil {
			continue
		}
		h, err := windows.CreateFile(name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err == nil {
			windows.CloseHandle(h)
		}
	}
}

func (fs *windowsView) reserveDetach(idle time.Duration, desktopPID int) (time.Duration, error) {
	fs.v.Lock()
	defer fs.v.Unlock()
	if idle > 0 {
		if remaining := idle - time.Since(fs.v.lastActivity); remaining > 0 {
			return remaining, nil
		}
	}
	// Explorer can retain root directory watches for the lifetime of a
	// drive. Only ignore the desktop shell's root handles. A real file,
	// subdirectory, unknown process or other application still blocks detach.
	// Prefer a non-shell blocker so map iteration order cannot give an
	// unrelated application the longer Explorer retry interval.
	var blocker winHandle
	for _, h := range fs.handles {
		if desktopPID <= 0 || h.pid != desktopPID {
			blocker = h
			break
		}
		if h.e != fs.v.tree.Root && (blocker.e == nil || blocker.cleaned) {
			blocker = h
		}
	}
	if h := blocker; h.e != nil {
		kind := "file"
		if h.e == fs.v.tree.Root {
			kind = "drive root"
		} else if h.e.Children != nil {
			kind = "subdirectory"
		}
		hint := ""
		if h.pid > 0 {
			hint = fmt.Sprintf(" (opening PID %d)", h.pid)
		}
		explorer := desktopPID > 0 && h.pid == desktopPID
		if explorer {
			hint = fmt.Sprintf(" (Windows Explorer, opening PID %d)", h.pid)
		}
		if h.cleaned {
			return max(idle, time.Second), busyDrive{"drive is busy: file handle closed" + hint + ", but final release is pending. Close apps or previews using files on this drive, then retry.", explorer}
		}
		if explorer {
			return max(idle, time.Second), busyDrive{"drive is busy: " + kind + " still open" + hint + ". Close previews and Explorer windows on this drive, then retry.", true}
		}
		return max(idle, time.Second), busyDrive{fmt.Sprintf("drive is busy: %s still open%s. Close open files and directories, then retry.", kind, hint), false}
	}
	fs.stopping = true
	return 0, nil
}

func manageWindowsMount(fs *windowsView, drive string, idle time.Duration, lock, ready *os.File) error {
	name, sid, err := controlPipe(drive)
	if err != nil {
		return err
	}
	listener, err := winio.ListenPipe(name, &winio.PipeConfig{SecurityDescriptor: "D:P(A;;GA;;;" + sid + ")"})
	if err != nil {
		return fmt.Errorf("cannot reserve mount control pipe: %w", err)
	}
	defer listener.Close()
	fs.initialized = make(chan struct{})
	host := fuse.NewFileSystemHost(fs)
	done := make(chan bool, 1)
	go func() { done <- host.Mount(drive, fs.options) }()
	select {
	case <-done:
		return errors.New("WinFsp failed to start")
	case <-fs.initialized:
	}
	// Init can precede drive visibility. Wait for the kernel to serve a
	// filesystem request before reporting readiness to the launcher.
	root := drive + string(os.PathSeparator)
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err = os.Stat(root); err == nil {
			break
		}
		if time.Now().After(deadline) {
			host.Unmount()
			<-done
			return fmt.Errorf("drive unavailable: %w", err)
		}
		select {
		case ok := <-done:
			if ok && ready == nil {
				return nil
			}
			return errors.New("mount stopped during startup")
		case <-time.After(30 * time.Millisecond):
		}
	}
	device, err := driveDevice(drive)
	if err != nil {
		host.Unmount()
		<-done
		return err
	}
	status := driveStatus{Drive: drive, Device: device, Container: fs.v.path, Mode: "writable", Version: fs.v.tree.Version, PID: os.Getpid(), Idle: "off"}
	if fs.v.readOnly {
		status.Mode = "read-only"
	}
	var timer *time.Timer
	var tick <-chan time.Time
	if idle > 0 {
		status.Idle = idle.String()
		fs.v.Lock()
		fs.v.lastActivity = time.Now()
		fs.v.Unlock()
		timer = time.NewTimer(idle)
		defer timer.Stop()
		tick = timer.C
	}
	requests := make(chan controlRequest)
	stop := make(chan struct{})
	defer close(stop)
	go acceptControls(listener, requests, stop)
	if ready != nil {
		_, err = ready.WriteString("ready")
		ready.Close()
		if err != nil {
			host.Unmount()
			<-done
			return err
		}
	} else {
		fmt.Fprintf(os.Stderr, "Mounted %s on %s (Ctrl+C to detach)\n", status.Mode, drive)
	}
	for {
		var reply net.Conn
		var timeout time.Duration
		select {
		case ok := <-done:
			if !ok {
				return errors.New("WinFsp mount failed")
			}
			return nil
		case req := <-requests:
			current, err := driveDevice(drive)
			if err != nil || current != device || req.device != device {
				sendStatus(req.conn, status, errors.New("refusing changed or stacked mapping"))
				continue
			}
			switch req.command {
			case "status":
				sendStatus(req.conn, status, nil)
				continue
			case "unmount":
				reply = req.conn
			default:
				sendStatus(req.conn, status, errors.New("invalid control command"))
				continue
			}
		case <-tick:
			timeout = idle
		}
		remaining, err := fs.beginDetach(timeout, device)
		if remaining > 0 {
			if reply != nil {
				sendStatus(reply, status, err)
			} else {
				timer.Reset(remaining)
			}
			continue
		}
		// Never hold the volume lock while WinFsp drains outstanding requests.
		if !host.Unmount() {
			fs.v.Lock()
			fs.stopping = false
			fs.v.Unlock()
			if reply != nil {
				sendStatus(reply, status, errors.New("WinFsp refused unmount"))
			} else {
				timer.Reset(max(idle, time.Second))
			}
			continue
		}
		if !<-done {
			err = errors.New("WinFsp shutdown failed")
		}
		listener.Close()
		lock.Close()
		if reply != nil {
			sendStatus(reply, status, err)
		}
		return err
	}
}
