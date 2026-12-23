//go:build linux

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func cmmDirectFilesSupported() bool { return true }

// A special file substituted after Lstat must not block open before its handle
// can be rejected. O_NONBLOCK has no effect on ordinary local regular files.
func cmmFileOpenFlags(flags int) int { return flags | syscall.O_NONBLOCK }

func cmmOpenHostRoot(path string) (*os.Root, error) {
	// OpenRoot itself does a normal read-open before checking directory type.
	// A terminal /. makes the kernel require a directory during path lookup,
	// so a FIFO swapped into the selected folder's name cannot block that open.
	return os.OpenRoot(filepath.Clean(path) + string(filepath.Separator) + ".")
}

// This is used only for AgentGO's own new Computer Management storage, never
// for an authorized host folder. Descriptor-based chmod avoids a name swap.
func cmmSecureStorageDirectory(directory *os.File) error {
	if directory == nil {
		return errors.New("Computer Management storage is not open")
	}
	info, err := directory.Stat()
	if err != nil || !info.IsDir() {
		return errors.New("Computer Management storage must be a directory")
	}
	if err = directory.Chmod(0700); err != nil {
		return errors.New("Computer Management storage permissions could not be restricted")
	}
	return nil
}

// The identity is obtained from the open descriptor, never from a second path
// lookup. Direct writes must keep using that descriptor after authorization.
func cmmFileHandleIdentity(file *os.File) (string, error) {
	if file == nil {
		return "", errors.New("the host file is not open")
	}
	info, err := file.Stat()
	if err != nil {
		return "", errors.New("the host file identity could not be checked")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", errors.New("the host file identity is unavailable")
	}
	return fmt.Sprintf("linux:%x:%x", uint64(stat.Dev), uint64(stat.Ino)), nil
}

func cmmFileHandlePath(file *os.File) (string, error) {
	if file == nil {
		return "", errors.New("the host file is not open")
	}
	path, err := os.Readlink("/proc/self/fd/" + strconv.FormatUint(uint64(file.Fd()), 10))
	if err != nil || !filepath.IsAbs(path) || strings.HasSuffix(path, " (deleted)") {
		return "", errors.New("the open host file no longer has a verifiable local path")
	}
	return filepath.Clean(path), nil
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
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Mode().IsRegular() && stat.Nlink != 1 {
		return errors.New("hard-linked host files are not supported by Computer Management")
	}
	var filesystem syscall.Statfs_t
	if err := syscall.Fstatfs(int(file.Fd()), &filesystem); err != nil {
		return errors.New("the open host file's filesystem could not be verified")
	}
	if !cmmLinuxLocalFilesystem(uint64(uint32(filesystem.Type))) {
		return errors.New("this filesystem is not verified for local Computer Management file access")
	}
	path, err := cmmFileHandlePath(file)
	if err != nil {
		return err
	}
	return cmmCheckLinuxMount(path)
}

func cmmCheckLocalFilePath(path string, info os.FileInfo) error {
	if !filepath.IsAbs(path) || info == nil || (!info.IsDir() && !info.Mode().IsRegular()) || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("Computer Management supports ordinary local files and folders only")
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || info.Mode().IsRegular() && stat.Nlink != 1 {
		return errors.New("hard-linked host files are not supported by Computer Management")
	}
	var filesystem syscall.Statfs_t
	if err := syscall.Statfs(path, &filesystem); err != nil {
		return errors.New("the host filesystem could not be verified")
	}
	if !cmmLinuxLocalFilesystem(uint64(uint32(filesystem.Type))) {
		return errors.New("network, virtual and unverified filesystems are not Computer Management targets")
	}
	return cmmCheckLinuxMount(path)
}

// A conservative allow-list keeps network/FUSE and proc/device filesystems out
// of this first direct-file implementation. Unknown filesystem types fail
// closed. This remains application policy, not a Linux security sandbox.
func cmmLinuxLocalFilesystem(kind uint64) bool {
	switch kind {
	case 0xef53, // ext2/ext3/ext4
		0x58465342, // XFS
		0x9123683e, // Btrfs
		0x2fc12fc1, // ZFS
		0xf2f52010, // F2FS
		0x01021994, // tmpfs
		0x858458f6, // ramfs
		0x794c7630, // overlayfs
		0x5346544e, // NTFS/NTFS3
		0x2011bab0, // exFAT
		0x4d44,     // FAT
		0x9660,     // ISO 9660
		0x15013346, // UDF
		0x73717368, // Squashfs
		0x52654973: // Reiserfs
		return true
	default:
		return false
	}
}

func cmmLinuxMountField(value string) string {
	return strings.NewReplacer("\\040", " ", "\\011", "\t", "\\012", "\n", "\\134", "\\").Replace(value)
}

// A bind mount of a protected subtree can defeat a pathname-only boundary
// without using a symlink. Reject subtree mount aliases. The process namespace
// root itself can legitimately be a subtree; it is not an extra alias reachable
// within an approved folder. Filesystem roots mounted locally remain supported.
func cmmCheckLinuxMount(path string) error {
	file, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return errors.New("local mount information is unavailable; host file access is disabled")
	}
	defer file.Close()
	scanner := bufio.NewScanner(io.LimitReader(file, (4<<20)+1))
	scanner.Buffer(make([]byte, 4096), 256<<10)
	path = filepath.Clean(path)
	bestPoint, bestRoot := "", ""
	bytesRead := 0
	for scanner.Scan() {
		bytesRead += len(scanner.Bytes()) + 1
		if bytesRead > 4<<20 {
			return errors.New("local mount information exceeds its inspection limit")
		}
		fields := strings.Fields(scanner.Text())
		if len(fields) < 7 {
			return errors.New("local mount information could not be verified")
		}
		point := cmmLinuxMountField(fields[4])
		if (path == point || strings.HasPrefix(path, strings.TrimRight(point, "/")+"/")) && len(point) >= len(bestPoint) {
			bestPoint, bestRoot = point, cmmLinuxMountField(fields[3])
		}
	}
	if scanner.Err() != nil || bestPoint == "" {
		return errors.New("the host file's mount could not be verified")
	}
	if bestPoint != "/" && bestRoot != "/" {
		return errors.New("bind-mounted subtrees are not supported by Computer Management file access")
	}
	return nil
}
