package main

import (
	"errors"
	"os"
	"syscall"
)

// Read-only image fingerprinting permits ordinary hard-linked system tools.
// The stronger no-hard-link rule for direct host file changes is unchanged.
func cmmCheckExecutableHandle(file *os.File, expected os.FileInfo) error {
	if file == nil {
		return errors.New("the executable is not open")
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || expected != nil && !os.SameFile(info, expected) {
		return errors.New("the executable changed while it was inspected")
	}
	var filesystem syscall.Statfs_t
	if err = syscall.Fstatfs(int(file.Fd()), &filesystem); err != nil || !cmmLinuxLocalFilesystem(uint64(uint32(filesystem.Type))) {
		return errors.New("the executable filesystem is not verified as local")
	}
	path, err := cmmFileHandlePath(file)
	if err != nil {
		return err
	}
	return cmmCheckLinuxMount(path)
}
