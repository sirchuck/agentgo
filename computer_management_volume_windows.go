package main

import (
	"errors"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"
)

var computerManagementGetDriveType = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDriveTypeW")

// A mapped network share can look like an ordinary drive-letter path after
// EvalSymlinks. Check the final volume before accepting a host command target.
func computerManagementLocalVolume(path string) error {
	volume := filepath.VolumeName(path)
	if volume == "" {
		return errors.New("the local drive could not be identified")
	}
	root, err := syscall.UTF16PtrFromString(volume + "\\")
	if err != nil {
		return errors.New("invalid local drive")
	}
	kind, _, _ := computerManagementGetDriveType.Call(uintptr(unsafe.Pointer(root)))
	runtime.KeepAlive(root)
	switch kind {
	case 2, 3, 5, 6: // Removable, fixed, CD-ROM and RAM disk.
		return nil
	case 4:
		return errors.New("mapped network drives cannot be Computer Management targets")
	default:
		return errors.New("the selected drive cannot be verified as local")
	}
}
