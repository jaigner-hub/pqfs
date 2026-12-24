package hostfile

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows byte-range locks are mandatory. Lock one byte beyond any pqfs
// payload so independent reads of the locked key and journal still work.
func LockFile(f *os.File) error {
	pos := windows.Overlapped{OffsetHigh: 0x7fffffff}
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &pos)
}

func PrivateDescriptor() (*windows.SECURITY_DESCRIPTOR, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	return windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")")
}

// Set a protected DACL at creation, before even a plaintext key can be
// written. Do not follow a reparse point supplied as an existing sidecar.
func privateOpen(path string, disposition uint32) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	sd, err := PrivateDescriptor()
	if err != nil {
		return nil, err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, &sa, disposition, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(h), path)
	var info windows.ByHandleFileInformation
	err = windows.GetFileInformationByHandle(h, &info)
	if err == nil && info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		err = errors.New("expected regular file")
	}
	if err == nil && disposition == windows.CREATE_NEW {
		// Filesystems without persistent ACLs can silently ignore security attributes.
		var actual *windows.SECURITY_DESCRIPTOR
		actual, err = windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err == nil && actual.String() != sd.String() {
			err = errors.New("filesystem did not retain private permissions")
		}
	}
	if err != nil {
		f.Close()
		if disposition == windows.CREATE_NEW {
			os.Remove(path)
		}
		return nil, err
	}
	return f, nil
}

func openSidecar(path string) (*os.File, error) { return privateOpen(path, windows.OPEN_ALWAYS) }

func privateTemp(dir string) (*os.File, error) {
	return CreatePrivate(filepath.Join(dir, ".pqfs-"+rand.Text()))
}

// CreatePrivate creates a new file exclusively for the current user.
func CreatePrivate(path string) (*os.File, error) {
	return privateOpen(path, windows.CREATE_NEW)
}

// FILE_RENAME_INFO has a variable-length UTF-16 name, measured in bytes.
type renameInfo struct {
	flags  uint32
	root   windows.Handle
	length uint32
	name   [1]uint16
}

// Request a single same-volume rename. POSIX semantics allow existing
// readers (including passwd's locked handle) to retain the old file.
// Never fall back to deleting the destination or copying over it.
func publish(temp, path string, create bool) error {
	dst, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if strings.Contains(dst[len(filepath.VolumeName(dst)):], ":") {
		return errors.New("alternate data streams are unsupported")
	}
	name, err := windows.UTF16FromString(dst)
	if err != nil {
		return err
	}
	src, err := windows.UTF16PtrFromString(temp)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(src, windows.DELETE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_WRITE_THROUGH, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	buf := make([]byte, int(unsafe.Sizeof(renameInfo{}))+2*len(name))
	info := (*renameInfo)(unsafe.Pointer(&buf[0]))
	if !create {
		info.flags = windows.FILE_RENAME_REPLACE_IF_EXISTS | windows.FILE_RENAME_POSIX_SEMANTICS
	}
	info.length = uint32(2 * (len(name) - 1))
	copy(unsafe.Slice(&info.name[0], len(name)), name)
	if err = windows.SetFileInformationByHandle(h, windows.FileRenameInfoEx, &buf[0], uint32(len(buf))); err != nil {
		return &os.LinkError{Op: "publish", Old: temp, New: path, Err: err}
	}
	return nil
}

// A regular Go file handle denies delete sharing and would block our own rename.
func OpenForReplacement(path string, writable bool) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	access := uint32(windows.GENERIC_READ)
	if writable {
		access |= windows.GENERIC_WRITE
	}
	h, err := windows.CreateFile(name, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}
