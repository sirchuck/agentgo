//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

var phase2User32 = syscall.NewLazyDLL("user32.dll")
var phase2OpenInputDesktop = phase2User32.NewProc("OpenInputDesktop")
var phase8GetUserObjectInformation = phase2User32.NewProc("GetUserObjectInformationW")
var phase2CloseDesktop = phase2User32.NewProc("CloseDesktop")
var phase2SetCursorPos = phase2User32.NewProc("SetCursorPos")
var phase2MouseEvent = phase2User32.NewProc("mouse_event")
var phase2SendInput = phase2User32.NewProc("SendInput")
var phase9WTS = syscall.NewLazyDLL("wtsapi32.dll")
var phase9WTSQuery = phase9WTS.NewProc("WTSQuerySessionInformationW")
var phase9WTSFree = phase9WTS.NewProc("WTSFreeMemory")

func phase9CheckSessionActive() error {
	var data unsafe.Pointer
	var size uint32
	// WTS_CURRENT_SESSION=0xffffffff, WTSConnectState=8, WTSActive=0.
	ok, _, e := phase9WTSQuery.Call(0, 0xffffffff, 8, uintptr(unsafe.Pointer(&data)), uintptr(unsafe.Pointer(&size)))
	if ok == 0 || data == nil {
		return fmt.Errorf("Windows session state unavailable: %v", e)
	}
	defer phase9WTSFree.Call(uintptr(data))
	if size < 4 || *(*uint32)(data) != 0 {
		return errors.New("Windows interactive session is not active (disconnected or unavailable); human intervention required")
	}
	return nil
}

func phase2CheckInteractiveDesktop() error {
	// Services running in Session 0 cannot interact with a user's Windows desktop.
	if err := phase9CheckSessionActive(); err != nil {
		return err
	}
	desktop, _, callErr := phase2OpenInputDesktop.Call(0, 0, 0x0001|0x0100)
	if desktop == 0 {
		return fmt.Errorf("Windows interactive input desktop unavailable (locked, disconnected RDP, or Session 0): %v", callErr)
	}
	defer phase2CloseDesktop.Call(desktop)
	// OpenInputDesktop success alone is not sufficient: a different input
	// desktop (Winlogon/UAC/lock screen) must never receive automated input.
	var name [256]uint16
	var needed uint32
	ok, _, nameErr := phase8GetUserObjectInformation.Call(desktop, 2, uintptr(unsafe.Pointer(&name[0])), uintptr(unsafe.Sizeof(name)), uintptr(unsafe.Pointer(&needed)))
	if ok == 0 || !strings.EqualFold(syscall.UTF16ToString(name[:]), "Default") {
		return fmt.Errorf("Windows normal interactive desktop unavailable (secure desktop/UAC/lock screen); human intervention required: %v", nameErr)
	}
	return nil
}
func phase2CaptureHostDesktop(ctx context.Context) ([]byte, error) {
	g, err := phase7DesktopGeometry()
	if err != nil {
		return nil, err
	}
	view, err := phase9FullView(g)
	if err != nil {
		return nil, err
	}
	return phase9CaptureViewport(ctx, g, view)
}

type phase2WinInput struct {
	Kind     uint32
	Reserved uint32
	Data     [32]byte
}
type phase2KeyInput struct {
	VirtualKey uint16
	Scan       uint16
	Flags      uint32
	Time       uint32
	Extra      uintptr
}

func phase2SendUnicode(text string) error {
	for _, code := range utf16.Encode([]rune(text)) {
		for _, up := range []bool{false, true} {
			input := phase2WinInput{Kind: 1}
			key := (*phase2KeyInput)(unsafe.Pointer(&input.Data[0]))
			key.Scan = code
			key.Flags = 0x0004
			if up {
				key.Flags |= 0x0002
			}
			n, _, err := phase2SendInput.Call(1, uintptr(unsafe.Pointer(&input)), unsafe.Sizeof(input))
			if n != 1 {
				return fmt.Errorf("Windows SendInput failed: %v", err)
			}
		}
	}
	return nil
}
func phase2HostDesktopInput(action string, x, y int, text string) error {
	return errors.New("legacy direct desktop input is disabled; use the supervised desktop_sequence protocol")
}
