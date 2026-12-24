//go:build pqfsgui && windows && amd64 && !cgo

package main

import (
	"bytes"
	"crypto/rand"
	"os"
	"os/exec"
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

func TestOpenDriveRejectsInvalidSelection(t *testing.T) {
	for _, d := range []driveStatus{{}, {Drive: "X:"}, {Drive: "X:\\folder", Device: "device"}, {Drive: "X:", Device: "stale"}} {
		if err := openMountedDrive(d, func(string) error { t.Fatal("launched stale selection"); return nil }); err == nil {
			t.Fatal("accepted invalid selection")
		}
	}
}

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
	explore := os.Getenv("PQFS_TEST_EXPLORER") == "1" && os.Getenv("PQFS_TEST_WINFSP") == "1"
	var desktopName *uint16
	var desktop uintptr
	if !explore {
		desktopName = wide("pqfs-test-" + rand.Text())
		var err error
		desktop, _, err = user32.NewProc("CreateDesktopW").Call(uintptr(unsafe.Pointer(desktopName)), 0, 0, 0, 0x1ff, 0)
		if desktop == 0 {
			t.Fatal(err)
		}
		defer user32.NewProc("CloseDesktop").Call(desktop)
	}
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
	if err := windows.CreateProcess(wide(exe), wide(windows.ComposeCommandLine([]string{exe, box})), nil, nil, false, 0, nil, nil, &start, &proc); err != nil {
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

	forward := func() {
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
	wait("activation prompt", func() bool {
		for _, title := range []string{"pqfs - Passphrase", "pqfs"} {
			target = title
			found = 0
			user32.NewProc("EnumDesktopWindows").Call(desktop, enum, 0)
			if found != 0 && win.IsWindowVisible(found) {
				return true
			}
		}
		return false
	})
	if target == "pqfs - Passphrase" {
		click(find("pqfs - Passphrase"), win.IDCANCEL)
		wait("cancelled activation", func() bool { return controlText(result) == "Cancelled." })
	} else {
		win.PostMessage(find("pqfs"), win.WM_CLOSE, 0, 0)
		wait("mount failure", func() bool { return win.IsWindowEnabled(panel) })
	}
	click(panel, infoID)
	answer()
	win.PostMessage(find("pqfs - Container information"), win.WM_CLOSE, 0, 0)
	wait("information", func() bool { return controlText(result) == "Container information verified." })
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
		if explore {
			forward()
		} else {
			click(panel, mountID)
		}
		answer()
		defer func() {
			drives, _ := windowsDrives()
			for _, s := range drives {
				if s.Container == box {
					unmountSelected(s)
				}
			}
		}()
		wait("mounted", func() bool {
			if explore {
				return controlText(result) == "Opened drive in Explorer."
			}
			return controlText(result) == "Drive mounted."
		})
		drives, err = windowsDrives()
		if err != nil || len(drives) != 1 || drives[0].Container != box || drives[0].Mode != "read-only" {
			t.Fatal("wrong mount configuration", err)
		}
		if controlText(win.GetDlgItem(panel, detailID)) != box {
			t.Fatal("wrong selected drive details")
		}
		if !win.IsWindowEnabled(win.GetDlgItem(panel, openDriveID)) {
			t.Fatal("Open disabled for mounted drive")
		}
		var root string
		if err := openMountedDrive(drives[0], func(s string) error { root = s; return nil }); err != nil || root != drives[0].Drive+"\\" {
			t.Fatal("incorrect Explorer destination", root, err)
		}
		if explore {
			for attempt := 0; attempt < 2; attempt++ {
				if attempt == 1 {
					forward()
				}
				// Only close the window showing this test's disposable drive.
				check := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", `
				$shell = New-Object -ComObject Shell.Application
				for ($i=0; $i -lt 50; $i++) {
					foreach ($w in $shell.Windows()) {
						if ($w.Document.Folder.Self.Path -eq $env:PQFS_TEST_ROOT) {
							$w.Quit()
							exit 0
						}
					}
					Start-Sleep -Milliseconds 100
				}
				exit 1`)
				check.Env = append(os.Environ(), "PQFS_TEST_ROOT="+root)
				if err := check.Run(); err != nil {
					t.Fatal("Explorer did not show the mounted root", err)
				}
				wait("opened", func() bool { return controlText(result) == "Opened drive in Explorer." })
			}
		}
		click(panel, unmountID)
		wait("unmounted", func() bool {
			return controlText(result) == drives[0].Drive+" unmounted."
		})
	}
	if win.IsWindowEnabled(win.GetDlgItem(panel, unmountID)) || win.IsWindowEnabled(win.GetDlgItem(panel, openDriveID)) {
		t.Fatal("drive actions enabled after detach")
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

func TestCompactPortableCopy(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "source.pqfs"), filepath.Join(dir, "copy.pqfs")
	pass := rand.Text()
	if err := createPortable(src, "", nil, answers(t, pass, pass)); err != nil {
		t.Fatal(err)
	}
	read := func(path string) []byte {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	before := read(src)
	lock, err := lockContainer(src)
	if err != nil {
		t.Fatal(err)
	}
	err = compactPortableCopy(src, dst, answers(t))
	lock.Close()
	if err == nil {
		t.Fatal("accepted busy source")
	}
	if err = compactPortableCopy(src, dst, answers(t, rand.Text())); err == nil {
		t.Fatal("accepted wrong password")
	}
	if _, err = os.Stat(dst); !os.IsNotExist(err) {
		t.Fatal("published on failure")
	}
	if err = compactPortableCopy(src, dst, answers(t, pass)); err != nil {
		t.Fatal(err)
	}
	copyBytes := read(dst)
	if err = compactPortableCopy(src, dst, answers(t, pass)); err == nil {
		t.Fatal("replaced destination")
	}
	if !bytes.Equal(copyBytes, read(dst)) || !bytes.Equal(before, read(src)) {
		t.Fatal("existing file changed")
	}
	for _, path := range []string{src, dst} {
		id, err := unlockContainer(path, answers(t, pass))
		if err != nil {
			t.Fatal(err)
		}
		v, err := load(path, id)
		if err != nil || v.tree.Version != 4 {
			t.Fatal("failed to reopen v4", err)
		}
	}
}
