//go:build pqfsgui && windows && amd64 && !cgo

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"github.com/lxn/win"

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
	trayMessage     = win.WM_APP + 1
	dispatchMessage = win.WM_APP + 2
)
const tab = win.WS_TABSTOP
const combo = tab | win.CBS_DROPDOWNLIST | win.WS_VSCROLL

var panelItems = []dialogItem{
	{"Button", 0, "Passphrase container", 10, 6, 338, 112, win.BS_GROUPBOX},
	{"Static", pathID, "Select a v4 container or create a new one.", 20, 22, 202, 15, win.SS_PATHELLIPSIS | win.SS_NOPREFIX},
	{"Button", openID, "&Open...", 226, 18, 52, 20, tab},
	{"Button", createID, "&New...", 284, 18, 54, 20, tab},
	{"Static", 0, "Drive", 20, 43, 75, 12, 0},
	{"ComboBox", letterID, "", 20, 56, 83, 130, combo},
	{"Static", 0, "Unmount after inactivity", 114, 43, 123, 12, 0},
	{"ComboBox", idleID, "", 114, 56, 108, 100, combo},
	{"Button", readOnlyID, "&Read-only", 238, 56, 98, 16, tab | win.BS_AUTOCHECKBOX},
	{"Button", mountID, "&Mount", 20, 86, 83, 21, tab | win.BS_DEFPUSHBUTTON},
	{"Button", verifyID, "&Verify", 114, 86, 65, 21, tab},
	{"Button", passwordID, "Change &passphrase...", 186, 86, 104, 21, tab},
	{"Button", 0, "Mounted drives", 10, 125, 338, 114, win.BS_GROUPBOX},
	{"ListBox", listID, "", 20, 142, 318, 58, tab | win.WS_BORDER | win.WS_VSCROLL | win.LBS_NOINTEGRALHEIGHT | win.LBS_NOTIFY},
	{"Button", refreshID, "Re&fresh", 20, 208, 62, 20, tab},
	{"Button", unmountID, "&Unmount selected", 232, 208, 106, 20, tab},
	{"Static", resultID, "", 13, 246, 332, 19, win.SS_NOPREFIX},
	{"Button", aboutID, "&About", 12, 268, 53, 20, tab},
	{"Button", hideID, "&Hide to tray", 190, 268, 78, 20, tab},
	{"Button", exitID, "E&xit", 276, 268, 70, 20, tab},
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
	return showDialog(0, "pqfs - Encrypted drives", 358, 298, panelItems, syscall.NewCallback(panelProc))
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
				if line != "" {
					p.selectPath(line)
				}
				p.show()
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
	for _, id := range []int32{openID, createID, letterID, idleID, readOnlyID, mountID, verifyID, passwordID, unmountID, refreshID, exitID} {
		enabled := !p.busy
		if id == mountID || id == verifyID || id == passwordID {
			enabled = enabled && p.path != ""
		}
		if id == unmountID {
			enabled = enabled && len(p.drives) > 0
		}
		win.EnableWindow(win.GetDlgItem(p.window, id), enabled)
	}
}

func (p *panel) show() {
	win.ShowWindow(p.window, win.SW_RESTORE)
	win.SetForegroundWindow(p.window)
	p.refresh()
}

func (p *panel) refresh() {
	if p.busy {
		return
	}
	list := win.GetDlgItem(p.window, listID)
	selected := int(win.SendMessage(list, win.LB_GETCURSEL, 0, 0))
	var previous int
	if selected >= 0 && selected < len(p.drives) {
		previous = p.drives[selected].PID
	}
	drives, err := windowsDrives()
	if err != nil {
		label(p.window, resultID, err.Error())
		return
	}
	p.drives = drives
	win.SendMessage(list, win.LB_RESETCONTENT, 0, 0)
	for i, d := range drives {
		text := fmt.Sprintf("%s    %s    %s    Idle %s", d.Drive, filepath.Base(d.Container), d.Mode, d.Idle)
		sendText(list, win.LB_ADDSTRING, text)
		if previous == d.PID || len(drives) == 1 {
			win.SendMessage(list, win.LB_SETCURSEL, uintptr(i), 0)
		}
	}
	p.enable()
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
	if p.path != "" {
		p.selectPath(p.path)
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
		app.listenerStart(app.listener)
	case dispatchMessage:
		select {
		case fn := <-app.callbacks:
			fn()
		default:
		}
	case trayMessage:
		if l == win.WM_LBUTTONUP || l == win.WM_RBUTTONUP {
			app.show()
		}
	case win.WM_CLOSE:
		app.command(hideID)
	case win.WM_COMMAND:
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
		p.start(path, "Creating container", func(prompt promptFunc) error { return createPortable(path, "", nil, prompt) })
	case verifyID:
		path := p.path
		p.start(path, "Verifying container", func(prompt promptFunc) error {
			id, err := unlockContainer(path, prompt)
			if err != nil {
				return err
			}
			_, err = load(path, id)
			return err
		})
	case passwordID:
		path := p.path
		p.start(path, "Changing passphrase", func(prompt promptFunc) error { return changePassword(path, prompt) })
	case mountID:
		args := []string{}
		if win.SendMessage(win.GetDlgItem(h, readOnlyID), win.BM_GETCHECK, 0, 0) != 0 {
			args = append(args, "--read-only")
		}
		idle := win.SendMessage(win.GetDlgItem(h, idleID), win.CB_GETCURSEL, 0, 0)
		if idle > 0 && idle < uintptr(len(p.idle)) {
			args = append(args, "--idle-timeout", p.idle[idle])
		}
		letter := win.SendMessage(win.GetDlgItem(h, letterID), win.CB_GETCURSEL, 0, 0)
		if letter >= uintptr(len(p.letters)) {
			return
		}
		args = append(args, p.path, p.letters[letter])
		p.start(p.path, "Mounting drive", func(prompt promptFunc) error { return mountWindows(args, prompt) })
	case unmountID:
		i := win.SendMessage(win.GetDlgItem(h, listID), win.LB_GETCURSEL, 0, 0)
		if i >= uintptr(len(p.drives)) {
			label(h, resultID, "Select a drive first.")
			return
		}
		selected := p.drives[i]
		p.start("", "Unmounting "+selected.Drive, func(promptFunc) error {
			return unmountSelected(selected)
		})
	}
}

// Scrypt and container I/O run off the UI thread. Only the GUI thread
// opens a dialog, and the password is returned via a private Go channel.
func (p *panel) start(path, action string, job func(promptFunc) error) {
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
				label(p.window, resultID, action+" completed.")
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
