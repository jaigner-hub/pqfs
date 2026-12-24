//go:build pqfsgui && windows && amd64 && !cgo

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"

	_ "pqfs/internal/guiassets"
)

const (
	openID = 10 + iota
	createID
	pathID
	letterID
	idleID
	readOnlyID
	mountID
	verifyID
	passwordID
	listID
	refreshID
	unmountID
	resultID
	hideID
	exitID
	aboutID
	detailID
	infoID
	compactID
	openDriveID
	trayMessage     = win.WM_APP + 1
	dispatchMessage = win.WM_APP + 2
)
const tab = win.WS_TABSTOP
const combo = tab | win.CBS_DROPDOWNLIST | win.WS_VSCROLL

var panelItems = []dialogItem{
	{"Button", 0, "Container and mount options", 10, 6, 338, 139, win.BS_GROUPBOX},
	{"Static", pathID, "Select a v4 or v5 container or create one.", 20, 22, 202, 15, win.SS_PATHELLIPSIS | win.SS_NOPREFIX},
	{"Button", openID, "&Browse...", 226, 18, 52, 20, tab},
	{"Button", createID, "&New...", 284, 18, 54, 20, tab},
	{"Static", 0, "Drive", 20, 43, 75, 12, 0},
	{"ComboBox", letterID, "", 20, 56, 83, 130, combo},
	{"Static", 0, "Unmount after inactivity", 114, 43, 123, 12, 0},
	{"ComboBox", idleID, "", 114, 56, 108, 100, combo},
	{"Button", readOnlyID, "&Read-only", 238, 56, 98, 16, tab | win.BS_AUTOCHECKBOX},
	{"Button", mountID, "&Mount", 20, 86, 83, 21, tab | win.BS_DEFPUSHBUTTON},
	{"Button", verifyID, "&Verify", 114, 86, 65, 21, tab},
	{"Button", passwordID, "Change &passphrase...", 186, 86, 104, 21, tab},
	{"Button", infoID, "&Information", 20, 111, 83, 21, tab},
	{"Button", compactID, "&Compact to new file...", 114, 111, 125, 21, tab},
	{"Button", 0, "Mounted drives", 10, 152, 338, 131, win.BS_GROUPBOX},
	{"ListBox", listID, "", 20, 169, 318, 58, tab | win.WS_BORDER | win.WS_VSCROLL | win.LBS_NOINTEGRALHEIGHT | win.LBS_NOTIFY},
	{"Static", detailID, "", 20, 232, 318, 14, win.SS_PATHELLIPSIS | win.SS_NOPREFIX},
	{"Button", refreshID, "Re&fresh", 20, 252, 62, 20, tab},
	{"Button", openDriveID, "&Open", 164, 252, 62, 20, tab},
	{"Button", unmountID, "&Unmount selected", 232, 252, 106, 20, tab},
	{"Static", resultID, "", 13, 290, 332, 19, win.SS_NOPREFIX},
	{"Button", aboutID, "&About", 12, 312, 53, 20, tab},
	{"Button", hideID, "&Hide to tray", 190, 312, 78, 20, tab},
	{"Button", exitID, "E&xit", 276, 312, 70, 20, tab},
}

type panel struct {
	window        win.HWND
	tray          win.NOTIFYICONDATA
	trayRestart   uint32
	path          string
	drives        []driveStatus
	idle, letters []string
	busy          bool
	listener      net.Listener
	callbacks     chan func()
}

var app = panel{callbacks: make(chan func(), 16)}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--mount-worker" {
		cliMain()
		return
	}
	runtime.LockOSThread()
	if err := runPanel(); err != nil {
		win.MessageBox(0, wide(err.Error()), wide("pqfs"), win.MB_ICONERROR)
	}
}

func runPanel() error {
	if len(os.Args) == 2 && (os.Args[1] == "--register" || os.Args[1] == "--unregister") {
		remove := os.Args[1] == "--unregister"
		if err := registerExplorer(remove); err != nil {
			return err
		}
		message := "Registered .pqfs for this user. If prompted, choose pqfs in Open with."
		if remove {
			message = "Removed this copy's .pqfs registration."
		}
		win.MessageBox(0, wide(message), wide("pqfs"), win.MB_ICONINFORMATION)
		return nil
	}
	if len(os.Args) > 2 {
		return errors.New("expected at most one .pqfs path")
	}
	if len(os.Args) == 2 {
		path, err := filepath.Abs(os.Args[1])
		if err != nil {
			return err
		}
		if !validSelection(path) {
			return errors.New("select a .pqfs file")
		}
		app.path = path
	}
	// One UI per Windows session. Only paths cross this local user-only
	// pipe. Selecting a file never authorizes an automatic unlock.
	name, sid, err := controlPipe("G")
	if err != nil {
		return err
	}
	name += "-panel"
	listener, err := winio.ListenPipe(name, &winio.PipeConfig{SecurityDescriptor: "D:P(A;;GA;;;" + sid + ")"})
	if err != nil {
		timeout := time.Second
		conn, connectErr := winio.DialPipe(name, &timeout)
		if connectErr != nil {
			return err
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(3 * time.Second))
		if _, err = io.WriteString(conn, app.path+"\n"); err != nil {
			return err
		}
		var ack [1]byte
		if _, err = io.ReadFull(conn, ack[:]); err != nil || ack[0] != 1 {
			return errors.New("pqfs is busy. Try again when the current operation finishes.")
		}
		return nil
	}
	defer listener.Close()
	app.trayRestart = win.RegisterWindowMessage(wide("TaskbarCreated"))
	app.listener = listener
	return showDialog(0, "pqfs - Encrypted drives", 358, 342, panelItems, syscall.NewCallback(panelProc))
}

func validSelection(path string) bool {
	return filepath.IsAbs(path) && len(filepath.VolumeName(path)) == 2 &&
		strings.EqualFold(filepath.Ext(path), ".pqfs") && !strings.ContainsAny(path[2:], ":\r\n\x00")
}

func readSelection(r io.Reader) (string, error) {
	s, err := bufio.NewReader(io.LimitReader(r, 128<<10)).ReadString('\n')
	if err != nil {
		return "", err
	}
	path := strings.TrimSuffix(s, "\n")
	if path != "" && !validSelection(path) {
		return "", errors.New("expected a local .pqfs path")
	}
	return path, nil
}

func (p *panel) listenerStart(listener net.Listener) {
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			conn.SetDeadline(time.Now().Add(3 * time.Second))
			line, err := readSelection(conn)
			if err != nil {
				conn.Close()
				continue
			}
			p.post(func() {
				defer conn.Close()
				if p.busy || !win.IsWindowEnabled(p.window) {
					return
				}
				p.show()
				if line != "" {
					p.activateContainer(line)
				}
				conn.Write([]byte{1})
			})
		}
	}()
}

func (p *panel) post(fn func()) {
	p.callbacks <- fn
	win.PostMessage(p.window, dispatchMessage, 0, 0)
}

func (p *panel) selectPath(path string) {
	p.path = path
	label(p.window, pathID, path)
	p.enable()
}

func (p *panel) enable() {
	for _, id := range []int32{openID, createID, letterID, idleID, readOnlyID, mountID, verifyID, passwordID, infoID, compactID, openDriveID, unmountID, refreshID, exitID} {
		enabled := !p.busy
		if id == mountID || id == verifyID || id == passwordID || id == infoID || id == compactID {
			enabled = enabled && p.path != ""
		}
		if id == unmountID || id == openDriveID {
			_, ok := p.selectedDrive()
			enabled = enabled && ok
		}
		win.EnableWindow(win.GetDlgItem(p.window, id), enabled)
	}
}

func (p *panel) show() {
	win.ShowWindow(p.window, win.SW_RESTORE)
	win.SetForegroundWindow(p.window)
	p.refresh()
}

func (p *panel) selectedDrive() (driveStatus, bool) {
	i := int(win.SendMessage(win.GetDlgItem(p.window, listID), win.LB_GETCURSEL, 0, 0))
	if i < 0 || i >= len(p.drives) {
		return driveStatus{}, false
	}
	return p.drives[i], true
}

func (p *panel) updateSelection() {
	text := "No pqfs drives are mounted."
	if d, ok := p.selectedDrive(); ok {
		text = d.Container
	} else if len(p.drives) > 0 {
		text = "Select a drive to see its container path."
	}
	label(p.window, detailID, text)
	p.enable()
}

func (p *panel) refresh() {
	if p.busy {
		return
	}
	list := win.GetDlgItem(p.window, listID)
	previous, _ := p.selectedDrive()
	drives, err := windowsDrives()
	if err != nil {
		p.drives = nil
		win.SendMessage(list, win.LB_RESETCONTENT, 0, 0)
		p.updateSelection()
		label(p.window, detailID, "Drive list unavailable.")
		label(p.window, resultID, err.Error())
		return
	}
	p.drives = drives
	win.SendMessage(list, win.LB_RESETCONTENT, 0, 0)
	for i, d := range drives {
		text := fmt.Sprintf("%s    %s    Idle %s    %s", d.Drive, d.Mode, d.Idle, filepath.Base(d.Container))
		sendText(list, win.LB_ADDSTRING, text)
		if previous.Device == d.Device && previous.PID == d.PID || len(drives) == 1 {
			win.SendMessage(list, win.LB_SETCURSEL, uintptr(i), 0)
		}
	}
	p.updateSelection()
}

func (p *panel) init() {
	p.letters = []string{"auto"}
	for c := 'D'; c <= 'Z'; c++ {
		p.letters = append(p.letters, string(c)+":")
	}
	p.idle = []string{"Off", "1m", "5m", "15m", "30m", "1h"}
	for id, options := range map[int32][]string{letterID: p.letters, idleID: p.idle} {
		box := win.GetDlgItem(p.window, id)
		for _, s := range options {
			sendText(box, win.CB_ADDSTRING, s)
		}
		win.SendMessage(box, win.CB_SETCURSEL, 0, 0)
	}
	exe, _ := os.Executable()
	icon := win.ExtractIcon(win.GetModuleHandle(nil), wide(exe), 0)
	if icon <= 1 {
		icon = win.LoadIcon(0, win.MAKEINTRESOURCE(win.IDI_APPLICATION))
	}
	win.SendMessage(p.window, win.WM_SETICON, 0, uintptr(icon))
	p.tray = win.NOTIFYICONDATA{HWnd: p.window, UID: 1, UFlags: win.NIF_ICON | win.NIF_MESSAGE | win.NIF_TIP, UCallbackMessage: trayMessage, HIcon: icon}
	p.tray.CbSize = uint32(unsafe.Sizeof(p.tray))
	copy(p.tray.SzTip[:], utf16.Encode([]rune("pqfs - Manage encrypted drives")))
	p.addTray()
	p.refresh()
	if win.IsWindowEnabled(win.GetDlgItem(p.window, hideID)) {
		label(p.window, resultID, "Close hides this window. Mounted drives stay available.")
	} else {
		label(p.window, resultID, "Tray unavailable. Exit leaves drives mounted.")
	}
}

func (p *panel) addTray() {
	ok := win.Shell_NotifyIcon(win.NIM_ADD, &p.tray)
	win.EnableWindow(win.GetDlgItem(p.window, hideID), ok)
	if !ok {
		win.ShowWindow(p.window, win.SW_SHOW)
	}
}

func panelProc(hwnd win.HWND, msg uint32, w, l uintptr) uintptr {
	switch msg {
	case win.WM_INITDIALOG:
		app.window = hwnd
		app.init()
		if path := app.path; path != "" {
			app.post(func() { app.activateContainer(path) })
		}
		app.listenerStart(app.listener)
	case dispatchMessage:
		select {
		case fn := <-app.callbacks:
			fn()
		default:
		}
	case trayMessage:
		if !win.IsWindowEnabled(hwnd) {
			return 1
		}
		if l == win.WM_RBUTTONUP && !app.busy {
			app.trayMenu()
		} else if l == win.WM_LBUTTONUP {
			app.show()
		}
	case win.WM_CLOSE:
		app.command(hideID)
	case win.WM_COMMAND:
		if uint16(w) == listID && w>>16 == win.LBN_SELCHANGE {
			app.updateSelection()
			return 1
		}
		if w>>16 != 0 {
			return 0
		}
		app.command(uint16(w))
	case win.WM_DESTROY:
		win.Shell_NotifyIcon(win.NIM_DELETE, &app.tray)
	default:
		if msg != 0 && msg == app.trayRestart {
			app.addTray()
		} else {
			return 0
		}
	}
	return 1
}

func (p *panel) command(cmd uint16) {
	if p.busy {
		return
	}
	h := p.window
	switch cmd {
	case win.IDCANCEL, hideID:
		if win.IsWindowEnabled(win.GetDlgItem(h, hideID)) {
			win.ShowWindow(h, win.SW_HIDE)
			return
		}
		p.command(exitID)
	case exitID:
		if len(p.drives) > 0 && win.MessageBox(h, wide("Mounted drives will stay unlocked. Exit the manager?"), wide("pqfs"), win.MB_YESNO|win.MB_DEFBUTTON2) != win.IDYES {
			return
		}
		win.EndDialog(h, 1)
	case aboutID:
		win.MessageBox(h, wide("pqfs - The Post-Quantum File System\nGPL-3.0-only\n\n"+winfspNotice), wide("About pqfs"), 0)
	case refreshID:
		p.refresh()
	case openID, createID:
		path := chooseContainer(h, cmd == createID)
		if path == "" {
			return
		}
		if !validSelection(path) {
			label(h, resultID, "Choose a .pqfs file on a drive letter.")
			return
		}
		if cmd == openID {
			p.selectPath(path)
			label(h, resultID, "Ready to mount or verify.")
			return
		}
		p.start(path, "Creating container", "Container created.", func(prompt promptFunc) error { return createV5(path, "", nil, prompt) })
	case infoID:
		path := p.path
		p.start(path, "Reading container information", "Container information verified.", func(prompt promptFunc) error {
			id, err := unlockContainer(path, prompt)
			if err != nil {
				return err
			}
			var report strings.Builder
			if err = showInfo(&report, path, id); err != nil {
				return err
			}
			text := path + "\r\n\r\n" + strings.ReplaceAll(report.String(), "\n", "\r\n")
			p.post(func() {
				win.MessageBox(h, wide(text), wide("pqfs - Container information"), win.MB_OK|win.MB_ICONINFORMATION)
			})
			return nil
		})
	case compactID:
		path := p.path
		dest := chooseFile(h, true, "Save compacted copy as a new .pqfs file")
		if dest == "" {
			return
		}
		if !validSelection(dest) {
			label(h, resultID, "Choose a new .pqfs file on a drive letter.")
			return
		}
		p.start(path, "Compacting container", "Compacted copy saved. Original still selected.", func(prompt promptFunc) error {
			return compactPortableCopy(path, dest, prompt)
		})
	case verifyID:
		path := p.path
		p.start(path, "Verifying container", "Container verified.", func(prompt promptFunc) error {
			id, err := unlockContainer(path, prompt)
			if err != nil {
				return err
			}
			_, err = load(path, id)
			return err
		})
	case passwordID:
		path := p.path
		p.start(path, "Changing passphrase", "Passphrase changed.", func(prompt promptFunc) error { return changePassword(path, prompt) })
	case mountID:
		args := p.mountFlags()
		letter := win.SendMessage(win.GetDlgItem(h, letterID), win.CB_GETCURSEL, 0, 0)
		if letter >= uintptr(len(p.letters)) {
			return
		}
		args = append(args, p.path, p.letters[letter])
		p.start(p.path, "Mounting drive", "Drive mounted.", func(prompt promptFunc) error { return mountWindows(args, prompt) })
	case openDriveID:
		if d, ok := p.selectedDrive(); ok {
			p.start("", "Opening "+d.Drive, "Opened "+d.Drive+" in Explorer.", func(promptFunc) error {
				return openMountedDrive(d, launchExplorer)
			})
		}
	case unmountID:
		if d, ok := p.selectedDrive(); ok {
			p.detach(d)
		}
	}
}

func (p *panel) mountFlags() []string {
	var args []string
	if win.SendMessage(win.GetDlgItem(p.window, readOnlyID), win.BM_GETCHECK, 0, 0) != 0 {
		args = append(args, "--read-only")
	}
	idle := win.SendMessage(win.GetDlgItem(p.window, idleID), win.CB_GETCURSEL, 0, 0)
	if idle > 0 && idle < uintptr(len(p.idle)) {
		args = append(args, "--idle-timeout", p.idle[idle])
	}
	return args
}

// Both first launch and forwarded Explorer activations arrive on the UI thread.
// Browse only selects a path, leaving manual mounting under the user's control.
func (p *panel) activateContainer(path string) {
	p.selectPath(path)
	flags := p.mountFlags()
	win.SendMessage(win.GetDlgItem(p.window, letterID), win.CB_SETCURSEL, 0, 0)
	p.start(path, "Opening container", "Opened drive in Explorer.", func(prompt promptFunc) error {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
		drives, err := windowsDrives()
		if err != nil {
			return err
		}
		for _, d := range drives {
			if strings.EqualFold(d.Container, resolved) {
				return openMountedDrive(d, launchExplorer)
			}
		}
		mask, err := windows.GetLogicalDrives()
		if err != nil {
			return err
		}
		drive, err := selectDrive("auto", mask)
		if err != nil {
			return err
		}
		if err := mountWindows(append(flags, path, drive), prompt); err != nil {
			return err
		}
		d, err := queryDrive(drive, "status")
		if err != nil || !strings.EqualFold(d.Container, resolved) {
			return fmt.Errorf("mounted %s but could not confirm its container. Refresh the drive list", drive)
		}
		if err := openMountedDrive(d, launchExplorer); err != nil {
			return fmt.Errorf("mounted %s but could not open it: %w", drive, err)
		}
		return nil
	})
}

func openMountedDrive(d driveStatus, launch func(string) error) error {
	if d.Device == "" || len(d.Drive) != 2 || d.Drive[0] < 'A' || d.Drive[0] > 'Z' || d.Drive[1] != ':' {
		return errors.New("select a mounted drive")
	}
	current, err := queryExpectedDrive(d.Drive, "status", d.Device)
	if err != nil || current.PID != d.PID {
		return errors.New("the selected drive changed or is unavailable. Refresh and try again")
	}
	return launch(d.Drive + "\\")
}

func launchExplorer(root string) error {
	dir, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		return err
	}
	exe := filepath.Join(dir, "explorer.exe")
	cmd := exec.Command(exe, root)
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("cannot open Explorer: %w", err)
	}
	go cmd.Wait()
	return nil
}

// Scrypt and container I/O run off the UI thread. Only the GUI thread
// opens a dialog, and the password is returned via a private Go channel.
func (p *panel) start(path, action, success string, job func(promptFunc) error) {
	p.busy = true
	p.enable()
	label(p.window, resultID, action+"...")
	go func() {
		err := job(func(question string) ([]byte, error) {
			type answer struct {
				data []byte
				err  error
			}
			ch := make(chan answer, 1)
			p.post(func() { buf, e := askPassword(p.window, path, question); ch <- answer{buf, e} })
			a := <-ch
			return a.data, a.err
		})
		p.post(func() {
			p.busy = false
			if err == nil {
				if path != "" {
					p.selectPath(path)
				}
				label(p.window, resultID, success)
			} else if errors.Is(err, errCancelled) {
				label(p.window, resultID, "Cancelled.")
			} else {
				label(p.window, resultID, "Operation failed.")
				win.MessageBox(p.window, wide(err.Error()), wide("pqfs"), win.MB_ICONERROR)
			}
			p.refresh()
		})
	}()
}

// Keep the original drive identity across the menu's nested message loop.
// A drive letter may be reassigned while the menu is open.
func (p *panel) trayMenu() {
	p.refresh()
	drives := append([]driveStatus(nil), p.drives...)
	menu := newTrayMenu(drives)
	if menu == 0 {
		p.show()
		return
	}
	defer win.DestroyMenu(menu)
	var pos win.POINT
	if !win.GetCursorPos(&pos) {
		p.show()
		return
	}
	win.SetForegroundWindow(p.window)
	choice := win.TrackPopupMenu(menu, win.TPM_RETURNCMD|win.TPM_RIGHTBUTTON, pos.X, pos.Y, 0, p.window, nil)
	win.PostMessage(p.window, win.WM_NULL, 0, 0)
	if choice == 0 || p.busy {
		return
	}
	p.show()
	switch choice {
	case 2:
		p.command(openID)
	case 3:
		p.command(exitID)
	default:
		i := int(choice) - firstDriveItem
		if i >= 0 && i < len(drives) {
			d := drives[i]
			p.detach(d)
		}
	}
}

func (p *panel) detach(d driveStatus) {
	p.start("", "Unmounting "+d.Drive, d.Drive+" unmounted.", func(promptFunc) error { return unmountSelected(d) })
}

const firstDriveItem = 10

func newTrayMenu(drives []driveStatus) win.HMENU {
	menu := win.CreatePopupMenu()
	if menu == 0 {
		return 0
	}

	add := func(id uint32, title string) bool {
		item := win.MENUITEMINFO{FMask: win.MIIM_ID | win.MIIM_STRING, WID: id, DwTypeData: wide(title)}
		item.CbSize = uint32(unsafe.Sizeof(item))
		return win.InsertMenuItem(menu, ^uint32(0), true, &item)
	}
	if !add(1, "Show pqfs") || !add(2, "Open container...") {
		win.DestroyMenu(menu)
		return 0
	}

	for i, d := range drives {
		name := strings.ReplaceAll(filepath.Base(d.Container), "&", "&&")
		if !add(uint32(firstDriveItem+i), fmt.Sprintf("Unmount %s   %s (%s)", d.Drive, name, d.Mode)) {
			win.DestroyMenu(menu)
			return 0
		}
	}

	if !add(3, "Exit manager") {
		win.DestroyMenu(menu)
		return 0
	}
	return menu
}

func compactPortableCopy(path, dest string, prompt promptFunc) error {
	lock, err := lockContainer(path)
	if err != nil {
		return fmt.Errorf("unmount the source before compaction: %w", err)
	}
	defer lock.Close()
	id, err := unlockContainer(path, prompt)
	if err != nil {
		return err
	}
	return compactSource(path, dest, id, true)
}
