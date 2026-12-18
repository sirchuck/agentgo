//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unsafe"
)

var phase7GetSystemMetrics = phase2User32.NewProc("GetSystemMetrics")
var phase7GetCursorPos = phase2User32.NewProc("GetCursorPos")
var phase7KeybdEvent = phase2User32.NewProc("keybd_event")
var phase7EnumWindows = phase2User32.NewProc("EnumWindows")
var phase7GetWindowText = phase2User32.NewProc("GetWindowTextW")
var phase7IsWindowVisible = phase2User32.NewProc("IsWindowVisible")
var phase7ShowWindow = phase2User32.NewProc("ShowWindow")
var phase7SetForegroundWindow = phase2User32.NewProc("SetForegroundWindow")
var phase8ForegroundWindow = phase2User32.NewProc("GetForegroundWindow")
var phase8IsIconic = phase2User32.NewProc("IsIconic")
var phase8IsZoomed = phase2User32.NewProc("IsZoomed")
var phase7PostMessage = phase2User32.NewProc("PostMessageW")

func phase7DesktopGeometry() (phase7ScreenLayout, error) { return phase9WindowsGeometry() }
func phase7Mouse(flag uint32, amount int) {
	phase2MouseEvent.Call(uintptr(flag), 0, 0, uintptr(int32(amount)), 0)
}
func phase7MoveMouse(ctx context.Context, x, y, duration int, g phase7ScreenLayout) error {
	move := func(nx, ny int) error {
		ok, _, e := phase2SetCursorPos.Call(uintptr(int64(nx)), uintptr(int64(ny)))
		if ok == 0 {
			return fmt.Errorf("SetCursorPos failed: %v", e)
		}
		return nil
	}
	verify := func() error {
		var actual struct{ X, Y int32 }
		ok, _, e := phase7GetCursorPos.Call(uintptr(unsafe.Pointer(&actual)))
		if ok == 0 || int(actual.X) != x || int(actual.Y) != y {
			return fmt.Errorf("cursor did not reach requested coordinates: %v", e)
		}
		return nil
	}
	if duration <= 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := move(x, y); err != nil {
			return err
		}
		return verify()
	}
	type point struct{ X, Y int32 }
	var p point
	ok, _, e := phase7GetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	if ok == 0 {
		return fmt.Errorf("GetCursorPos failed: %v", e)
	}
	startX, startY := int(p.X), int(p.Y)
	steps := duration / 40
	if steps < 1 {
		steps = 1
	}
	if steps > 75 {
		steps = 75
	}
	for i := 1; i <= steps; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := phase2CheckInteractiveDesktop(); err != nil {
			return err
		}
		layout, e := phase7DesktopGeometry()
		if e != nil {
			return e
		}
		if layout.LayoutID != g.LayoutID {
			return errors.New("display changed during mouse movement")
		}
		nx := startX + (x-startX)*i/steps
		ny := startY + (y-startY)*i/steps
		if err := move(nx, ny); err != nil {
			return err
		}
		if i < steps {
			timer := time.NewTimer(time.Duration(duration/steps) * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	return verify()
}
func phase7KeyCode(key string) (byte, bool) {
	key = strings.ToUpper(strings.TrimSpace(key))
	aliases := map[string]byte{"CTRL": 0x11, "CONTROL": 0x11, "SHIFT": 0x10, "ALT": 0x12, "WIN": 0x5B, "WINDOWS": 0x5B, "TAB": 0x09, "ENTER": 0x0D, "RETURN": 0x0D, "ESC": 0x1B, "ESCAPE": 0x1B, "SPACE": 0x20, "BACKSPACE": 0x08, "DELETE": 0x2E, "INSERT": 0x2D, "HOME": 0x24, "END": 0x23, "UP": 0x26, "DOWN": 0x28, "LEFT": 0x25, "RIGHT": 0x27, "PAGEUP": 0x21, "PAGEDOWN": 0x22}
	if n, ok := aliases[key]; ok {
		return n, true
	}
	if len(key) == 1 && ((key[0] >= 'A' && key[0] <= 'Z') || (key[0] >= '0' && key[0] <= '9')) {
		return key[0], true
	}
	if strings.HasPrefix(key, "F") {
		var n int
		if _, err := fmt.Sscanf(key, "F%d", &n); err == nil && n >= 1 && n <= 12 {
			return byte(0x70 + n - 1), true
		}
	}
	return 0, false
}
func phase7KeyPress(key byte, down bool) {
	flag := uintptr(0)
	if !down {
		flag = 2
	}
	phase7KeybdEvent.Call(uintptr(key), 0, flag, 0)
}
func phase7KeyChord(ctx context.Context, raw string) error {
	parts := strings.Split(raw, "+")
	if len(parts) < 1 || len(parts) > 5 {
		return errors.New("keyboard shortcut may contain 1–5 keys")
	}
	keys := make([]byte, 0, len(parts))
	for _, part := range parts {
		code, ok := phase7KeyCode(part)
		if !ok {
			return fmt.Errorf("unsupported keyboard key %q", part)
		}
		keys = append(keys, code)
	}
	defer func() {
		for i := len(keys) - 1; i >= 0; i-- {
			phase7KeyPress(keys[i], false)
		}
	}()
	for _, code := range keys {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := phase2CheckInteractiveDesktop(); err != nil {
			return err
		}
		phase7KeyPress(code, true)
	}
	return nil
}
func phase7ReleaseHeldInput() {
	if phase2CheckInteractiveDesktop() != nil {
		return
	}
	phase7Mouse(0x0004, 0)
	phase7Mouse(0x0010, 0)
	phase7Mouse(0x0040, 0)
	for _, key := range []byte{0x10, 0x11, 0x12, 0x5B, 0x5C} {
		phase7KeyPress(key, false)
	}
}
func phase7FindWindow(title string) (uintptr, error) { return phase9FindExactWindow(title) }
func phase7WindowAction(ctx context.Context, step phase7DesktopInstruction) error {
	title, action := step.WindowTitle, step.WindowAction
	if err := phase9CheckDispatch(ctx, false); err != nil {
		return err
	}
	hwnd, err := phase7FindWindow(title)
	if err != nil {
		return err
	}
	action = strings.ToLower(action)
	if err := phase9CheckDispatch(ctx, false); err != nil {
		return err
	}
	switch action {
	case "focus":
		ok, _, e := phase7SetForegroundWindow.Call(hwnd)
		if ok == 0 {
			return fmt.Errorf("cannot focus window: %v", e)
		}
	case "minimize":
		if ok, _, e := phase9ShowWindowAsync.Call(hwnd, 6); ok == 0 {
			return fmt.Errorf("cannot minimize window: %v", e)
		}
	case "maximize":
		if ok, _, e := phase9ShowWindowAsync.Call(hwnd, 3); ok == 0 {
			return fmt.Errorf("cannot maximize window: %v", e)
		}
	case "restore":
		if ok, _, e := phase9ShowWindowAsync.Call(hwnd, 9); ok == 0 {
			return fmt.Errorf("cannot restore window: %v", e)
		}
	case "resize":
		iconic, _, _ := phase8IsIconic.Call(hwnd)
		zoomed, _, _ := phase8IsZoomed.Call(hwnd)
		if iconic != 0 || zoomed != 0 {
			return errors.New("restore the target window before resizing")
		}
		ok, _, e := phase9SetWindowPos.Call(hwnd, 0, uintptr(int64(step.X)), uintptr(int64(step.Y)), uintptr(step.WindowWidth), uintptr(step.WindowHeight), 0x4000|0x0010|0x0004|0x0200)
		if ok == 0 {
			return fmt.Errorf("cannot resize window: %v", e)
		}
	case "close":
		ok, _, e := phase7PostMessage.Call(hwnd, 0x0010, 0, 0)
		if ok == 0 {
			return fmt.Errorf("cannot request window close: %v", e)
		}
	default:
		return errors.New("unsupported window operation")
	}
	if action == "close" {
		return nil
	} // Observer must verify the visible result.
	// Poll only the actual requested window state, never claim a broader UI
	// objective completed from a successful Win32 call alone.
	verifyCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for {
		if err := verifyCtx.Err(); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("window did not reach the requested state")
		}
		if err := phase2CheckInteractiveDesktop(); err != nil {
			return err
		}
		iconic, _, _ := phase8IsIconic.Call(hwnd)
		zoomed, _, _ := phase8IsZoomed.Call(hwnd)
		foreground, _, _ := phase8ForegroundWindow.Call()
		visible, _, _ := phase7IsWindowVisible.Call(hwnd)
		if action == "resize" {
			w, e := phase9WindowInfo(hwnd)
			if e != nil {
				return e
			}
			if w != nil && !w.Hung && w.Left == step.X && w.Top == step.Y && w.Width == step.WindowWidth && w.Height == step.WindowHeight {
				return nil
			}
		}
		if visible != 0 && ((action == "focus" && foreground == hwnd) || (action == "minimize" && iconic != 0) || (action == "maximize" && zoomed != 0) || (action == "restore" && iconic == 0 && zoomed == 0)) {
			return nil
		}
		if err := phase8Wait(verifyCtx, 50*time.Millisecond); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("window state verification timed out")
		}
	}
}
func phase7ApplyDesktopInstruction(ctx context.Context, s phase7DesktopInstruction, g phase7ScreenLayout) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	unlock, err := phase9PhysicalThread()
	if err != nil {
		return err
	}
	defer unlock()
	if err := phase2CheckInteractiveDesktop(); err != nil {
		return err
	}
	switch s.Instruction {
	case "window":
		return phase7WindowAction(ctx, s)
	case "type":
		for i, r := range s.Text {
			if err := phase9CheckDispatch(ctx, i != 0); err != nil {
				return err
			}
			if err := phase2SendUnicode(string(r)); err != nil {
				return err
			}
		}
		return nil
	case "kb":
		if err := phase9CheckDispatch(ctx, false); err != nil {
			return err
		}
		return phase7KeyChord(ctx, s.Keys)
	case "release":
		phase7ReleaseHeldInput()
		return nil
	case "scroll":
		if err := phase9CheckDispatch(ctx, false); err != nil {
			return err
		}
		ticks := s.Amount
		if ticks == 0 {
			ticks = 1
		}
		if ticks > 20 || ticks < -20 {
			return errors.New("scroll exceeds 20 steps")
		}
		flag := uint32(0x0800)
		if s.Direction == "horizontal" {
			flag = 0x1000
		}
		phase7Mouse(flag, ticks*120)
		return nil
	case "move", "click", "rclick", "dclick", "hold", "drag":
		x, y, err := phase7PixelPoint(s, g, false)
		if err != nil {
			return err
		}
		switch s.Instruction {
		case "move":
			return phase7MoveMouse(ctx, x, y, s.DurationMS, g)
		case "click", "rclick", "dclick", "hold", "drag":
			if err = phase7MoveMouse(ctx, x, y, 0, g); err != nil {
				return err
			}
			down, up := uint32(0x0002), uint32(0x0004)
			if s.Instruction == "rclick" {
				down, up = 0x0008, 0x0010
			}
			if err = ctx.Err(); err != nil {
				return err
			}
			if err = phase9CheckDispatch(ctx, false); err != nil {
				return err
			}
			switch s.Instruction {
			case "hold":
				phase7Mouse(down, 0)
			case "drag":
				tx, ty, e := phase7PixelPoint(s, g, true)
				if e != nil {
					return e
				}
				phase7Mouse(down, 0)
				defer phase7Mouse(up, 0)
				if err = phase7MoveMouse(ctx, tx, ty, s.DurationMS, g); err != nil {
					return err
				}
			default:
				repeat := 1
				if s.Instruction == "dclick" {
					repeat = 2
				}
				for i := 0; i < repeat; i++ {
					if err := ctx.Err(); err != nil {
						return err
					}
					if err := phase9CheckDispatch(ctx, i != 0); err != nil {
						return err
					}
					phase7Mouse(down, 0)
					phase7Mouse(up, 0)
					if i+1 < repeat {
						if err := phase8Wait(ctx, 80*time.Millisecond); err != nil {
							return err
						}
					}
				}
			}
		}
		return nil
	default:
		return errors.New("unsupported desktop action")
	}
}
