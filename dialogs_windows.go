//go:build pqfsgui && windows && amd64 && !cgo

package main

import (
	"errors"
	"runtime"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

var user32 = windows.NewLazySystemDLL("user32.dll")
var dialogBox = user32.NewProc("DialogBoxIndirectParamW")

// Build a standard DLGTEMPLATE in memory. Dialog units follow the system
// font and DPI. This keeps the build independent of resource compilers.
type dialogItem struct {
	class      string
	id         uint16
	text       string
	x, y, w, h uint16
	style      uint32
}

func dialogTemplate(title string, width, height uint16, items []dialogItem) []uint16 {
	style := uint32(win.WS_POPUP | win.WS_CAPTION | win.WS_SYSMENU | win.DS_MODALFRAME | win.DS_CENTER | win.DS_SETFONT)
	data := []uint16{uint16(style), uint16(style >> 16), 0, 0, uint16(len(items)), 0, 0, width, height, 0, 0}
	str := func(s string) { data = append(data, utf16.Encode([]rune(s))...); data = append(data, 0) }
	str(title)
	data = append(data, 10)
	str("Segoe UI")
	for _, it := range items {
		if len(data)%2 != 0 {
			data = append(data, 0)
		}
		style = it.style | win.WS_CHILD | win.WS_VISIBLE
		data = append(data, uint16(style), uint16(style>>16), 0, 0, it.x, it.y, it.w, it.h, it.id)
		str(it.class)
		str(it.text)
		data = append(data, 0)
	}
	return data
}

func showDialog(parent win.HWND, title string, w, h uint16, items []dialogItem, callback uintptr) error {
	data := dialogTemplate(title, w, h, items)
	ret, _, err := dialogBox.Call(uintptr(win.GetModuleHandle(nil)), uintptr(unsafe.Pointer(&data[0])), uintptr(parent), callback, 0)
	runtime.KeepAlive(data)
	if int(ret) == -1 {
		return err
	}
	return nil
}

func wide(s string) *uint16 {
	ptr, _ := windows.UTF16PtrFromString(s)
	return ptr
}

func sendText(hwnd win.HWND, msg uint32, text string) {
	p := wide(text)
	win.SendMessage(hwnd, msg, 0, uintptr(unsafe.Pointer(p)))
	runtime.KeepAlive(p)
}

func label(hwnd win.HWND, id int32, text string) {
	sendText(win.GetDlgItem(hwnd, id), win.WM_SETTEXT, text)
}

const passwordEdit = 101

var errCancelled = errors.New("cancelled")
var passwordCallback = syscall.NewCallback(passwordProc)

// Only the locked GUI thread enters the modal dialog. The value travels
// back through Go memory, never through a custom window message.
var passwordResult []byte

func passwordProc(hwnd win.HWND, msg uint32, w, l uintptr) uintptr {
	switch msg {
	case win.WM_INITDIALOG:
		return 1
	case win.WM_COMMAND:
		switch uint16(w) {
		case win.IDOK:
			edit := win.GetDlgItem(hwnd, passwordEdit)
			n := win.SendMessage(edit, win.WM_GETTEXTLENGTH, 0, 0)
			buf := make([]uint16, n+1)
			defer clear(buf)
			got := win.SendMessage(edit, win.WM_GETTEXT, uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
			if got != n {
				return 1
			}
			chars := utf16.Decode(buf[:got])
			passwordResult = []byte(string(chars))
			clear(chars)
		case win.IDCANCEL:
		default:
			return 0
		}
	case win.WM_CLOSE:
	default:
		return 0
	}
	label(hwnd, passwordEdit, "")
	win.EndDialog(hwnd, 1)
	return 1
}

func askPassword(parent win.HWND, path, prompt string) ([]byte, error) {
	passwordResult = nil
	items := []dialogItem{
		{"Static", 0, path, 12, 10, 242, 14, win.SS_PATHELLIPSIS | win.SS_NOPREFIX},
		{"Static", 0, strings.TrimRight(prompt, ": "), 12, 31, 242, 12, 0},
		{"Edit", passwordEdit, "", 12, 46, 242, 18, win.WS_BORDER | win.WS_TABSTOP | win.ES_PASSWORD | win.ES_AUTOHSCROLL},
		{"Button", win.IDOK, "Continue", 124, 76, 62, 19, win.WS_TABSTOP | win.BS_DEFPUSHBUTTON},
		{"Button", win.IDCANCEL, "Cancel", 192, 76, 62, 19, win.WS_TABSTOP},
	}
	err := showDialog(parent, "pqfs - Passphrase", 266, 106, items, passwordCallback)
	p := passwordResult
	passwordResult = nil
	if err != nil {
		clear(p)
		return nil, err
	}
	if p == nil {
		return nil, errCancelled
	}
	return p, nil
}

func chooseContainer(parent win.HWND, create bool) string {
	return chooseFile(parent, create, "Create a new pqfs container")
}

func chooseFile(parent win.HWND, create bool, title string) string {
	buf := make([]uint16, 32768)
	filter := utf16.Encode([]rune("pqfs containers (*.pqfs)\x00*.pqfs\x00All files\x00*.*\x00\x00"))
	dlg := win.OPENFILENAME{HwndOwner: parent, LpstrFile: &buf[0], NMaxFile: uint32(len(buf)), LpstrFilter: &filter[0], LpstrDefExt: wide("pqfs"), Flags: win.OFN_EXPLORER | win.OFN_DONTADDTORECENT | win.OFN_NOCHANGEDIR | win.OFN_PATHMUSTEXIST}
	dlg.LStructSize = uint32(unsafe.Sizeof(dlg))
	if create {
		dlg.Flags |= 0x10000 // OFN_NOTESTFILECREATE
		dlg.LpstrTitle = wide(title)
		if !win.GetSaveFileName(&dlg) {
			return ""
		}
	} else {
		dlg.Flags |= win.OFN_FILEMUSTEXIST
		if !win.GetOpenFileName(&dlg) {
			return ""
		}
	}
	return windows.UTF16ToString(buf)
}
