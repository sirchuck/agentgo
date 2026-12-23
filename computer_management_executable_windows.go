package main

import (
	"errors"
	"os"
)

// Windows system executables can legitimately have WinSxS hard links. Opening
// an image read-only for identity does not grant permission to read/edit its
// other names. Direct host file operations retain their stricter link checks.
func cmmCheckExecutableHandle(file *os.File, expected os.FileInfo) error {
	if file == nil {
		return errors.New("the executable is not open")
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || expected != nil && !os.SameFile(info, expected) {
		return errors.New("the executable changed while it was inspected")
	}
	native, err := cmmWindowsFileInformation(file)
	if err != nil {
		return err
	}
	if native.FileAttributes&cmmUnsupportedWindowsAttributes != 0 {
		return errors.New("reparse, offline and cloud-recall executable images are not supported")
	}
	_, err = cmmFileHandlePath(file)
	return err
}
