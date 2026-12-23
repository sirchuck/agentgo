//go:build !windows && !linux

package main

import (
	"errors"
	"os"
)

func cmmDirectFilesSupported() bool { return false }

func cmmFileOpenFlags(flags int) int { return flags }
func cmmOpenHostRoot(path string) (*os.Root, error) {
	return nil, errors.New("direct Computer Management file access is supported on Windows and Linux in this release")
}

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

func cmmFileHandleIdentity(file *os.File) (string, error) {
	return "", errors.New("direct Computer Management file access is supported on Windows and Linux in this release")
}

func cmmFileHandlePath(file *os.File) (string, error) {
	return "", errors.New("direct Computer Management file access is supported on Windows and Linux in this release")
}

func cmmCheckFileHandle(file *os.File, info os.FileInfo) error {
	return errors.New("direct Computer Management file access is supported on Windows and Linux in this release")
}

func cmmCheckLocalFilePath(path string, info os.FileInfo) error {
	return errors.New("direct Computer Management file access is supported on Windows and Linux in this release")
}
