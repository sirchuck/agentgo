package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	cmmGetFinalPathNameByHandle     = syscall.NewLazyDLL("kernel32.dll").NewProc("GetFinalPathNameByHandleW")
	cmmGetFileInformationByHandleEx = syscall.NewLazyDLL("kernel32.dll").NewProc("GetFileInformationByHandleEx")
)

const cmmUnsupportedWindowsAttributes = uint32(0x00000400 | 0x00001000 | 0x00040000 | 0x00400000) // reparse, offline, recall-on-open/data

func cmmDirectFilesSupported() bool { return true }

func cmmFileOpenFlags(flags int) int                { return flags }
func cmmOpenHostRoot(path string) (*os.Root, error) { return os.OpenRoot(path) }

// Go's 0700/0600 modes do not create private Windows ACLs. Restrict only the
// AgentGO-owned Computer Management storage to its process account, SYSTEM and
// Administrators, and let new descendants inherit those entries. This grants
// no authority to modify ACLs on host folders selected by the user.
func cmmSecureStorageDirectory(directory *os.File) error {
	if directory == nil {
		return errors.New("Computer Management storage is not open")
	}
	info, err := directory.Stat()
	if err != nil || !info.IsDir() {
		return errors.New("Computer Management storage must be a directory")
	}
	identity, err := cmmFileHandleIdentity(directory)
	if err != nil {
		return err
	}
	path, err := cmmFileHandlePath(directory)
	if err != nil {
		return err
	}
	wide, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return errors.New("the storage directory path is invalid")
	}
	// The caller's read handle cannot set a DACL. Open an ACL-capable handle
	// without following the final reparse point, then compare full file IDs.
	handle, err := windows.CreateFile(wide, windows.WRITE_DAC|windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return errors.New("Computer Management storage permissions cannot be changed by this account")
	}
	secured := os.NewFile(uintptr(handle), path)
	if secured == nil {
		windows.CloseHandle(handle)
		return errors.New("Computer Management storage could not be verified")
	}
	defer secured.Close()
	actual, err := cmmFileHandleIdentity(secured)
	if err != nil || actual != identity {
		return errors.New("Computer Management storage changed while its permissions were checked")
	}
	native, err := cmmWindowsFileInformation(secured)
	if err != nil || native.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY == 0 || native.FileAttributes&cmmUnsupportedWindowsAttributes != 0 {
		return errors.New("Computer Management storage must be an ordinary local directory")
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return errors.New("the current account could not be identified for private backup storage")
	}
	current, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return errors.New("Computer Management storage ownership could not be verified")
	}
	owner, _, err := current.Owner()
	if err != nil || owner == nil {
		return errors.New("Computer Management storage ownership could not be verified")
	}
	ownerSID := owner.String()
	if ownerSID != user.User.Sid.String() && ownerSID != "S-1-5-18" && ownerSID != "S-1-5-32-544" {
		return errors.New("Computer Management storage belongs to another account; choose private AgentGO storage")
	}
	descriptor, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return errors.New("private backup storage permissions could not be prepared")
	}
	dacl, _, err := descriptor.DACL()
	if err != nil || dacl == nil {
		return errors.New("private backup storage permissions could not be prepared")
	}
	// Do not recursively reapply an unchanged inheritable ACL on every audit
	// append. That would repeatedly walk all retained backup files.
	currentDACL, _, aclErr := current.DACL()
	control, _, controlErr := current.Control()
	if aclErr == nil && controlErr == nil && control&windows.SE_DACL_PROTECTED != 0 && cmmWindowsSameACL(currentDACL, dacl) {
		runtime.KeepAlive(current)
		runtime.KeepAlive(descriptor)
		return nil
	}
	err = windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
	runtime.KeepAlive(descriptor)
	runtime.KeepAlive(user)
	if err != nil {
		return errors.New("Computer Management storage permissions could not be restricted; no host file will be changed")
	}
	return nil
}

func cmmWindowsSameACL(actual, expected *windows.ACL) bool {
	if actual == nil || expected == nil || actual.AceCount != expected.AceCount {
		return false
	}
	for i := uint32(0); i < uint32(expected.AceCount); i++ {
		var a, b *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(actual, i, &a) != nil || windows.GetAce(expected, i, &b) != nil || a == nil || b == nil || a.Header.AceSize != b.Header.AceSize {
			return false
		}
		if !bytes.Equal(unsafe.Slice((*byte)(unsafe.Pointer(a)), int(a.Header.AceSize)), unsafe.Slice((*byte)(unsafe.Pointer(b)), int(b.Header.AceSize))) {
			return false
		}
	}
	return true
}

func cmmWindowsFileInformation(file *os.File) (syscall.ByHandleFileInformation, error) {
	var info syscall.ByHandleFileInformation
	if file == nil {
		return info, errors.New("the host file is not open")
	}
	if err := syscall.GetFileInformationByHandle(syscall.Handle(file.Fd()), &info); err != nil {
		return info, errors.New("the host file identity could not be checked")
	}
	return info, nil
}

func cmmFileHandleIdentity(file *os.File) (string, error) {
	if file == nil {
		return "", errors.New("the host file is not open")
	}
	// FILE_ID_INFO retains the full 128-bit identity used by ReFS as well as
	// NTFS. A narrowed legacy file index is not sufficient for persistent grants.
	var info struct {
		VolumeSerialNumber uint64
		FileID             [16]byte
	}
	result, _, _ := cmmGetFileInformationByHandleEx.Call(file.Fd(), 18, uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info))
	runtime.KeepAlive(file)
	runtime.KeepAlive(&info)
	if result == 0 {
		return "", errors.New("the filesystem does not provide a stable host-file identity")
	}
	return fmt.Sprintf("windows:%016x:%x", info.VolumeSerialNumber, info.FileID), nil
}

// Asking Windows for the open handle's normalized DOS path also resolves
// short-name and drive aliases before the common layer rechecks protected paths.
func cmmFileHandlePath(file *os.File) (string, error) {
	if file == nil {
		return "", errors.New("the host file is not open")
	}
	buffer := make([]uint16, 32768)
	n, _, _ := cmmGetFinalPathNameByHandle.Call(file.Fd(), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)), 0)
	runtime.KeepAlive(file)
	runtime.KeepAlive(buffer)
	if n == 0 || n >= uintptr(len(buffer)) {
		return "", errors.New("the open host file's local path could not be verified")
	}
	path := syscall.UTF16ToString(buffer[:n])
	if strings.HasPrefix(strings.ToUpper(path), `\\?\UNC\`) {
		return "", errors.New("network files are not Computer Management targets")
	}
	path = strings.TrimPrefix(path, `\\?\`)
	if err := cmmWindowsPathSyntax(path); err != nil {
		return "", err
	}
	if err := computerManagementLocalVolume(path); err != nil {
		return "", err
	}
	return filepath.Clean(path), nil
}

func cmmWindowsPathSyntax(path string) error {
	if !filepath.IsAbs(path) || strings.HasPrefix(strings.ReplaceAll(path, "\\", "/"), "//") {
		return errors.New("use an absolute path on a local Windows drive")
	}
	volume := filepath.VolumeName(path)
	if len(volume) != 2 || volume[1] != ':' {
		return errors.New("device namespaces and network paths are not Computer Management targets")
	}
	for _, part := range strings.FieldsFunc(strings.TrimPrefix(path, volume), func(r rune) bool { return r == '\\' || r == '/' }) {
		if part == "." || part == ".." || strings.TrimRight(part, ". ") != part || strings.ContainsAny(part, ":<>\"|?*\x00") {
			return errors.New("alternate data streams, device names and ambiguous Windows paths are not supported")
		}
		for _, r := range part {
			if r < 32 {
				return errors.New("control characters are not supported in host file paths")
			}
		}
		base := strings.ToUpper(strings.SplitN(part, ".", 2)[0])
		if base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" || base == "CONIN$" || base == "CONOUT$" || len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '0' && base[3] <= '9' {
			return errors.New("Windows device names are not Computer Management files")
		}
		if strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT") {
			if suffix := base[3:]; suffix == "¹" || suffix == "²" || suffix == "³" {
				return errors.New("Windows device names are not Computer Management files")
			}
		}
	}
	return nil
}

func cmmCheckFileHandle(file *os.File, expected os.FileInfo) error {
	if file == nil {
		return errors.New("the host file is not open")
	}
	info, err := file.Stat()
	if err != nil {
		return errors.New("the open host file could not be inspected")
	}
	if expected != nil && !os.SameFile(expected, info) {
		return errors.New("the host file changed while it was being opened; inspect it again")
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return errors.New("Computer Management supports ordinary files and folders only")
	}
	native, err := cmmWindowsFileInformation(file)
	if err != nil {
		return err
	}
	if native.FileAttributes&cmmUnsupportedWindowsAttributes != 0 {
		return errors.New("reparse points and cloud/offline files are not supported by Computer Management")
	}
	if info.Mode().IsRegular() && native.NumberOfLinks != 1 {
		return errors.New("hard-linked host files are not supported by Computer Management")
	}
	_, err = cmmFileHandlePath(file)
	return err
}

func cmmCheckLocalFilePath(path string, info os.FileInfo) error {
	if err := cmmWindowsPathSyntax(path); err != nil {
		return err
	}
	if info == nil || (!info.IsDir() && !info.Mode().IsRegular()) || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("Computer Management supports ordinary local files and folders only")
	}
	if err := computerManagementLocalVolume(path); err != nil {
		return err
	}
	wide, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return errors.New("the Windows path could not be inspected")
	}
	attributes, err := syscall.GetFileAttributes(wide)
	if err != nil {
		return errors.New("the Windows file attributes could not be inspected")
	}
	if attributes&cmmUnsupportedWindowsAttributes != 0 {
		return errors.New("reparse points and cloud/offline files are not supported by Computer Management")
	}
	return nil
}
