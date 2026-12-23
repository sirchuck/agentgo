//go:build !windows && !linux

package main

import (
	"errors"
	"os"
)

func cmmCheckExecutableHandle(file *os.File, expected os.FileInfo) error {
	return errors.New("host command execution is supported on Windows and Linux")
}
