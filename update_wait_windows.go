//go:build windows

package main

import (
	"errors"
	"syscall"
	"time"
)

func waitForAgentGOUpdaterParent(pid int, timeout time.Duration) error {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	openProcess := kernel32.NewProc("OpenProcess")
	waitObject := kernel32.NewProc("WaitForSingleObject")
	closeHandle := kernel32.NewProc("CloseHandle")
	const synchronize = uintptr(0x00100000)
	handle, _, openErr := openProcess.Call(synchronize, 0, uintptr(pid))
	if handle == 0 {
		return errors.New("could not wait for original AgentGO process: " + openErr.Error())
	}
	defer closeHandle.Call(handle)
	ms := uintptr(timeout / time.Millisecond)
	result, _, _ := waitObject.Call(handle, ms)
	if result != 0 {
		return errors.New("AgentGO did not stop in time; update cancelled")
	}
	return nil
}
