//go:build pqfsgui && windows && amd64 && !cgo

package main

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

func TestGUISelection(t *testing.T) {
	for _, path := range []string{"", `C:\demo.pqfs`, `D:\path with spaces\vault.PQFS`} {
		if got, err := readSelection(strings.NewReader(path + "\n")); err != nil || got != path {
			t.Fatal("valid selection rejected", err)
		}
	}
	for _, line := range []string{"relative.pqfs\n", "C:\\test.key\n", "\\\\remote\\share\\file.pqfs\n", "C:\\invalid\x00.pqfs\n", "C:\\file:stream.pqfs\n", "truncated"} {
		if _, err := readSelection(strings.NewReader(line)); err == nil {
			t.Fatal("unsafe selection accepted")
		}
	}
}

// Use a private, noninteractive desktop. Target only windows owned by
// the child created below, and never type into the user's active desktop.
func TestNativePanel(t *testing.T) {
	if os.Getenv("PQFS_TEST_GUI") != "1" {
		t.Skip("requires build.ps1 -Gui and a desktop session")
	}
	name, _, err := controlPipe("G")
	if err != nil {
		t.Fatal(err)
	}
	timeout := 250 * time.Millisecond
	if c, err := winio.DialPipe(name+"-panel", &timeout); err == nil {
		c.Close()
		t.Fatal("exit the existing manager before testing")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	desktopName := wide("pqfs-test-" + rand.Text())
	desktop, _, err := user32.NewProc("CreateDesktopW").Call(uintptr(unsafe.Pointer(desktopName)), 0, 0, 0, 0x1ff, 0)
	if desktop == 0 {
		t.Fatal(err)
	}
	defer user32.NewProc("CloseDesktop").Call(desktop)
	exe, err := filepath.Abs("pqfs-gui.exe")
	if err != nil {
		t.Fatal(err)
	}
	box := filepath.Join(t.TempDir(), "test with spaces.pqfs")
	pass := rand.Text()
	if err := createPortable(box, "", nil, answers(t, pass, pass)); err != nil {
		t.Fatal(err)
	}
	start := windows.StartupInfo{Desktop: desktopName}
	start.Cb = uint32(unsafe.Sizeof(start))
	var proc windows.ProcessInformation
	if err := windows.CreateProcess(wide(exe), wide(windows.ComposeCommandLine([]string{exe})), nil, nil, false, 0, nil, nil, &start, &proc); err != nil {
		t.Fatal(err)
	}
	windows.CloseHandle(proc.Thread)
	defer windows.CloseHandle(proc.Process)
	defer func() {
		if state, _ := windows.WaitForSingleObject(proc.Process, 0); state != windows.WAIT_OBJECT_0 {
			windows.TerminateProcess(proc.Process, 1)
			windows.WaitForSingleObject(proc.Process, 3000)
		}
	}()
	var target string
	var found win.HWND
	enum := syscall.NewCallback(func(h win.HWND, _ uintptr) uintptr {
		var pid uint32
		win.GetWindowThreadProcessId(h, &pid)
		if pid == proc.ProcessId && controlText(h) == target {
			found = h
			return 0
		}
		return 1
	})
	wait := func(description string, ok func() bool) {
		t.Helper()
		for until := time.Now().Add(12 * time.Second); time.Now().Before(until); {
			if ok() {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("timed out waiting for", description)
	}
	find := func(title string) win.HWND {
		target = title
		wait(title, func() bool {
			found = 0
			user32.NewProc("EnumDesktopWindows").Call(desktop, enum, 0)
			return found != 0 && win.IsWindowVisible(found)
		})
		return found
	}
	panel := find("pqfs - Encrypted drives")

	var second windows.ProcessInformation
	if err := windows.CreateProcess(wide(exe), wide(windows.ComposeCommandLine([]string{exe, box})), nil, nil, false, 0, nil, nil, &start, &second); err != nil {
		t.Fatal(err)
	}
	windows.CloseHandle(second.Thread)
	defer windows.CloseHandle(second.Process)
	if state, _ := windows.WaitForSingleObject(second.Process, 5000); state != windows.WAIT_OBJECT_0 {
		windows.TerminateProcess(second.Process, 1)
		t.Fatal("second launch did not forward selection")
	}
	if controlText(win.GetDlgItem(panel, pathID)) != box {
		t.Fatal("wrong forwarded path")
	}
	result := win.GetDlgItem(panel, resultID)
	click := func(h win.HWND, id int32) {
		btn := win.GetDlgItem(h, id)
		if btn == 0 || !win.IsWindowEnabled(btn) {
			t.Fatal("control unavailable", id)
		}
		win.PostMessage(btn, win.BM_CLICK, 0, 0)
	}
	answer := func() {
		dialog := find("pqfs - Passphrase")
		edit := win.GetDlgItem(dialog, passwordEdit)
		if edit == 0 || win.GetWindowLong(edit, win.GWL_STYLE)&win.ES_PASSWORD == 0 {
			t.Fatal("expected a masked input")
		}
		sendText(edit, win.WM_SETTEXT, pass)
		click(dialog, win.IDOK)
	}
	click(panel, verifyID)
	answer()
	wait("verified", func() bool { return controlText(result) == "Container verified." })
	click(panel, verifyID)
	click(find("pqfs - Passphrase"), win.IDCANCEL)
	wait("cancelled", func() bool { return controlText(result) == "Cancelled." })
	if os.Getenv("PQFS_TEST_WINFSP") == "1" {
		drives, err := windowsDrives()
		if err != nil || len(drives) != 0 {
			t.Fatal("live panel test requires no existing pqfs mounts")
		}
		click(panel, readOnlyID)
		click(panel, mountID)
		answer()
		defer func() {
			drives, _ := windowsDrives()
			for _, s := range drives {
				if s.Container == box {
					unmountSelected(s)
				}
			}
		}()
		wait("mounted", func() bool { return controlText(result) == "Drive mounted." })
		drives, err = windowsDrives()
		if err != nil || len(drives) != 1 || drives[0].Container != box || drives[0].Mode != "read-only" {
			t.Fatal("wrong mount configuration", err)
		}
		if controlText(win.GetDlgItem(panel, detailID)) != box {
			t.Fatal("wrong selected drive details")
		}
		click(panel, unmountID)
		wait("unmounted", func() bool {
			return controlText(result) == drives[0].Drive+" unmounted."
		})
	}
	if win.IsWindowEnabled(win.GetDlgItem(panel, unmountID)) {
		t.Fatal("unmount enabled after detach")
	}
	click(panel, exitID)
	if state, _ := windows.WaitForSingleObject(proc.Process, 3000); state != windows.WAIT_OBJECT_0 {
		t.Fatal("GUI did not exit")
	}
}

func controlText(h win.HWND) string {
	var buf [256]uint16
	win.SendMessage(h, win.WM_GETTEXT, uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
	return windows.UTF16ToString(buf[:])
}

func TestTrayMenu(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for n := 0; n <= 2; n++ {
		menu := newTrayMenu([]driveStatus{{Drive: "X:", Container: "a&b.pqfs", Mode: "read-only"}, {Drive: "Y:", Container: "other.pqfs", Mode: "writable"}}[:n])
		if menu == 0 {
			t.Fatal("tray menu creation failed")
		}
		defer win.DestroyMenu(menu)
		count, _, _ := user32.NewProc("GetMenuItemCount").Call(uintptr(menu))
		if int(count) != 3+n {
			t.Fatal("incorrect menu size", count)
		}
		for i := 0; i < n; i++ {
			id, _, _ := user32.NewProc("GetMenuItemID").Call(uintptr(menu), uintptr(i+2))
			if int(id) != firstDriveItem+i {
				t.Fatal("incorrect drive command", id)
			}
		}
	}
}
