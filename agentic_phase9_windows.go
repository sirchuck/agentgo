//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var phase9SetThreadDPI = phase2User32.NewProc("SetThreadDpiAwarenessContext")
var phase9EnumMonitors = phase2User32.NewProc("EnumDisplayMonitors")
var phase9GetMonitorInfo = phase2User32.NewProc("GetMonitorInfoW")
var phase9ScaleFactor = syscall.NewLazyDLL("shcore.dll").NewProc("GetScaleFactorForMonitor")
var phase9GetWindowRect = phase2User32.NewProc("GetWindowRect")
var phase9GetWindowThreadProcessID = phase2User32.NewProc("GetWindowThreadProcessId")
var phase9GetClassName = phase2User32.NewProc("GetClassNameW")
var phase9IsWindow = phase2User32.NewProc("IsWindow")
var phase9IsHungWindow = phase2User32.NewProc("IsHungAppWindow")
var phase9WindowFromPoint = phase2User32.NewProc("WindowFromPoint")
var phase9GetAncestor = phase2User32.NewProc("GetAncestor")
var phase9GetGUIThreadInfo = phase2User32.NewProc("GetGUIThreadInfo")
var phase9SetWindowPos = phase2User32.NewProc("SetWindowPos")
var phase9ShowWindowAsync = phase2User32.NewProc("ShowWindowAsync")
var phase9Kernel32 = syscall.NewLazyDLL("kernel32.dll")
var phase9OpenProcess = phase9Kernel32.NewProc("OpenProcess")
var phase9CloseHandle = phase9Kernel32.NewProc("CloseHandle")
var phase9WaitProcess = phase9Kernel32.NewProc("WaitForSingleObject")
var phase9QueryProcessImage = phase9Kernel32.NewProc("QueryFullProcessImageNameW")
var phase9GetDC = phase2User32.NewProc("GetDC")
var phase9ReleaseDC = phase2User32.NewProc("ReleaseDC")
var phase9GDI = syscall.NewLazyDLL("gdi32.dll")
var phase9CreateDC = phase9GDI.NewProc("CreateCompatibleDC")
var phase9DeleteDC = phase9GDI.NewProc("DeleteDC")
var phase9CreateDIB = phase9GDI.NewProc("CreateDIBSection")
var phase9SelectObject = phase9GDI.NewProc("SelectObject")
var phase9DeleteObject = phase9GDI.NewProc("DeleteObject")
var phase9BitBlt = phase9GDI.NewProc("BitBlt")
var phase9GdiFlush = phase9GDI.NewProc("GdiFlush")

type phase9RECT struct{ Left, Top, Right, Bottom int32 }
type phase9MonitorInfo struct {
	Size          uint32
	Monitor, Work phase9RECT
	Flags         uint32
	Device        [32]uint16
}
type phase9EnumResult struct {
	monitors []phase9Monitor
	err      error
}

// Each native capture/input call pins the current OS thread and switches it
// to per-monitor-v2 awareness, then restores the prior awareness. Failing
// that switch is a hard failure, never a silent logical/physical mismatch.
func phase9PhysicalThread() (func(), error) {
	runtime.LockOSThread()
	if err := phase9SetThreadDPI.Find(); err != nil {
		runtime.UnlockOSThread()
		return nil, err
	}
	old, _, e := phase9SetThreadDPI.Call(^uintptr(3)) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (-4)
	if old == 0 {
		runtime.UnlockOSThread()
		return nil, fmt.Errorf("cannot establish per-monitor DPI awareness: %v", e)
	}
	return func() { phase9SetThreadDPI.Call(old); runtime.UnlockOSThread() }, nil
}

// One callback allocated for the life of the process. EnumDisplayMonitors
// and EnumWindows call it synchronously, so no callback slots accumulate.
var phase9MonitorMu sync.Mutex
var phase9MonitorActive *phase9EnumResult
var phase9MonitorCallback = syscall.NewCallback(func(hmon, hdc, rect, data uintptr) uintptr {
	r := phase9MonitorActive
	if r == nil {
		return 0
	}
	if len(r.monitors) >= 32 {
		r.err = errors.New("more than 32 desktop monitors")
		return 0
	}
	info := phase9MonitorInfo{Size: uint32(unsafe.Sizeof(phase9MonitorInfo{}))}
	ok, _, e := phase9GetMonitorInfo.Call(hmon, uintptr(unsafe.Pointer(&info)))
	if ok == 0 {
		r.err = fmt.Errorf("GetMonitorInfoW failed: %v", e)
		return 0
	}
	scale := int32(0)
	if phase9ScaleFactor.Find() == nil {
		hr, _, _ := phase9ScaleFactor.Call(hmon, uintptr(unsafe.Pointer(&scale)))
		if int32(hr) < 0 {
			scale = 0
		}
	}
	m := phase9Monitor{Device: syscall.UTF16ToString(info.Device[:]), Left: int(info.Monitor.Left), Top: int(info.Monitor.Top), Width: int(info.Monitor.Right - info.Monitor.Left), Height: int(info.Monitor.Bottom - info.Monitor.Top), Primary: info.Flags&1 != 0, ScalePercent: int(scale)}
	if m.Width < 1 || m.Height < 1 || m.Width > phase9MaxDimension || m.Height > phase9MaxDimension || m.Device == "" {
		r.err = errors.New("invalid physical monitor information")
		return 0
	}
	r.monitors = append(r.monitors, m)
	return 1
})

func phase9WindowsGeometry() (phase7ScreenLayout, error) {
	var g phase7ScreenLayout
	unlock, err := phase9PhysicalThread()
	if err != nil {
		return g, err
	}
	defer unlock()
	if err = phase2CheckInteractiveDesktop(); err != nil {
		return g, err
	}
	result := phase9EnumResult{}
	phase9MonitorMu.Lock()
	phase9MonitorActive = &result
	ok, _, e := phase9EnumMonitors.Call(0, 0, phase9MonitorCallback, 0)
	phase9MonitorActive = nil
	phase9MonitorMu.Unlock()
	if result.err != nil {
		return g, result.err
	}
	if ok == 0 || len(result.monitors) == 0 {
		return g, fmt.Errorf("cannot enumerate physical monitors: %v", e)
	}
	sort.Slice(result.monitors, func(i, j int) bool {
		a, b := result.monitors[i], result.monitors[j]
		if a.Primary != b.Primary {
			return a.Primary
		}
		if a.Left != b.Left {
			return a.Left < b.Left
		}
		if a.Top != b.Top {
			return a.Top < b.Top
		}
		return a.Device < b.Device
	})
	var union image.Rectangle
	for i := range result.monitors {
		m := &result.monitors[i]
		m.ID = i + 1
		rect := image.Rect(m.Left, m.Top, m.Left+m.Width, m.Top+m.Height)
		if i == 0 {
			union = rect
		} else {
			union = union.Union(rect)
		}
	}
	g = phase7ScreenLayout{Left: union.Min.X, Top: union.Min.Y, Width: union.Dx(), Height: union.Dy(), MonitorCount: len(result.monitors), Monitors: result.monitors}
	if g.Width < 1 || g.Height < 1 || g.Width > phase9MaxDimension || g.Height > phase9MaxDimension {
		return g, errors.New("invalid virtual desktop dimensions")
	}
	g.LayoutID = phase7LayoutID(g)
	return g, nil
}

type phase9BitmapInfo struct {
	Size                   uint32
	Width, Height          int32
	Planes, BitCount       uint16
	Compression, SizeImage uint32
	XPels, YPels           int32
	ClrUsed, ClrImportant  uint32
	Color                  uint32
}

func phase9CaptureViewport(ctx context.Context, g phase7ScreenLayout, v phase9Viewport) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !phase9ImageSizeOK(v.Width, v.Height) {
		return nil, errors.New("invalid physical capture dimensions")
	}
	vr := image.Rect(v.Left, v.Top, v.Left+v.Width, v.Top+v.Height)
	bounds := image.Rect(g.Left, g.Top, g.Left+g.Width, g.Top+g.Height)
	if !vr.In(bounds) {
		return nil, errors.New("capture lies outside virtual desktop")
	}
	unlock, err := phase9PhysicalThread()
	if err != nil {
		return nil, err
	}
	defer unlock()
	fresh, err := phase9WindowsGeometry()
	if err != nil {
		return nil, err
	}
	if fresh.LayoutID != g.LayoutID {
		return nil, errors.New("display changed before screenshot")
	}
	dc, _, e := phase9GetDC.Call(0)
	if dc == 0 {
		return nil, fmt.Errorf("GetDC failed: %v", e)
	}
	defer phase9ReleaseDC.Call(0, dc)
	mem, _, e := phase9CreateDC.Call(dc)
	if mem == 0 {
		return nil, fmt.Errorf("CreateCompatibleDC failed: %v", e)
	}
	defer phase9DeleteDC.Call(mem)
	info := phase9BitmapInfo{Size: 40, Width: int32(v.Width), Height: -int32(v.Height), Planes: 1, BitCount: 32}
	var bits unsafe.Pointer
	bmp, _, e := phase9CreateDIB.Call(mem, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 || bits == nil {
		return nil, fmt.Errorf("CreateDIBSection failed: %v", e)
	}
	defer phase9DeleteObject.Call(bmp)
	old, _, e := phase9SelectObject.Call(mem, bmp)
	if old == 0 || old == ^uintptr(0) {
		return nil, fmt.Errorf("SelectObject failed: %v", e)
	}
	defer phase9SelectObject.Call(mem, old)
	// SRCCOPY | CAPTUREBLT includes layered windows (e.g. desktop overlays).
	ok, _, e := phase9BitBlt.Call(mem, 0, 0, uintptr(v.Width), uintptr(v.Height), dc, uintptr(int64(v.Left)), uintptr(int64(v.Top)), 0x40CC0020)
	if ok == 0 {
		return nil, fmt.Errorf("desktop BitBlt failed: %v", e)
	}
	ok, _, e = phase9GdiFlush.Call()
	if ok == 0 {
		return nil, fmt.Errorf("desktop GDI flush failed: %v", e)
	}
	raw := unsafe.Slice((*byte)(bits), v.Width*v.Height*4)
	img := image.NewRGBA(image.Rect(0, 0, v.Width, v.Height))
	for y := 0; y < v.Height; y++ {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		start := y * v.Width * 4
		end := start + v.Width*4
		for i := start; i < end; i += 4 {
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = raw[i+2], raw[i+1], raw[i], 255
		}
	}
	fresh, err = phase9WindowsGeometry()
	if err != nil {
		return nil, err
	}
	if fresh.LayoutID != g.LayoutID {
		return nil, errors.New("display changed during screenshot")
	}
	return phase9EncodePNG(ctx, img)
}

func phase9ProcessName(pid uint32) string {
	h, _, _ := phase9OpenProcess.Call(0x1000, 0, uintptr(pid))
	if h == 0 {
		return ""
	}
	defer phase9CloseHandle.Call(h)
	var path [1024]uint16
	size := uint32(len(path))
	ok, _, _ := phase9QueryProcessImage.Call(h, 0, uintptr(unsafe.Pointer(&path[0])), uintptr(unsafe.Pointer(&size)))
	if ok == 0 || size == 0 || size > uint32(len(path)) {
		return ""
	}
	return filepath.Base(syscall.UTF16ToString(path[:size]))
}
func phase9WindowInfo(hwnd uintptr) (*phase9Window, error) {
	if hwnd == 0 {
		return nil, nil
	}
	ok, _, _ := phase9IsWindow.Call(hwnd)
	if ok == 0 {
		return nil, nil
	}
	var pid uint32
	thread, _, _ := phase9GetWindowThreadProcessID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if thread == 0 || pid == 0 {
		return nil, nil
	}
	var title [512]uint16
	phase7GetWindowText.Call(hwnd, uintptr(unsafe.Pointer(&title[0])), uintptr(len(title)))
	var class [128]uint16
	phase9GetClassName.Call(hwnd, uintptr(unsafe.Pointer(&class[0])), uintptr(len(class)))
	var rect phase9RECT
	ok, _, _ = phase9GetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rect)))
	if ok == 0 {
		return nil, errors.New("cannot read target window bounds")
	}
	hung, _, _ := phase9IsHungWindow.Call(hwnd)
	mini, _, _ := phase8IsIconic.Call(hwnd)
	return &phase9Window{Handle: strconv.FormatUint(uint64(hwnd), 16), PID: pid, Executable: phase9ProcessName(pid), Thread: uint32(thread), Title: phase2CleanText(syscall.UTF16ToString(title[:]), 300), Class: phase2CleanText(syscall.UTF16ToString(class[:]), 128), Left: int(rect.Left), Top: int(rect.Top), Width: int(rect.Right - rect.Left), Height: int(rect.Bottom - rect.Top), Hung: hung != 0, Minimized: mini != 0}, nil
}

type phase9WindowList struct {
	windows []phase9Window
	title   string
	handles []uintptr
}

var phase9WindowMu sync.Mutex
var phase9WindowActive *phase9WindowList
var phase9WindowCallback = syscall.NewCallback(func(hwnd, data uintptr) uintptr {
	r := phase9WindowActive
	if r == nil {
		return 0
	}
	visible, _, _ := phase7IsWindowVisible.Call(hwnd)
	if visible == 0 {
		return 1
	}
	// GetWindowText can truncate long captions; only match the full bounded
	// caption, and reject ambiguous exact titles rather than choosing one.
	if r.title != "" {
		var title [512]uint16
		n, _, _ := phase7GetWindowText.Call(hwnd, uintptr(unsafe.Pointer(&title[0])), uintptr(len(title)))
		if n > 0 && n < uintptr(len(title)-1) && strings.EqualFold(strings.TrimSpace(syscall.UTF16ToString(title[:])), r.title) {
			r.handles = append(r.handles, hwnd)
			if len(r.handles) > 1 {
				return 0
			}
		}
		return 1
	}
	if w, err := phase9WindowInfo(hwnd); err == nil && w != nil && w.Title != "" {
		r.windows = append(r.windows, *w)
	}
	if len(r.windows) >= 32 {
		return 0
	}
	return 1
})

func phase9FindExactWindow(title string) (uintptr, error) {
	r := phase9WindowList{title: strings.TrimSpace(title)}
	if r.title == "" {
		return 0, errors.New("window title required")
	}
	phase9WindowMu.Lock()
	phase9WindowActive = &r
	ok, _, e := phase7EnumWindows.Call(phase9WindowCallback, 0)
	phase9WindowActive = nil
	phase9WindowMu.Unlock()
	if len(r.handles) > 1 {
		return 0, phase9Replan(fmt.Sprintf("ambiguous exact window title %q", title))
	}
	if ok == 0 {
		return 0, fmt.Errorf("window enumeration failed: %v", e)
	}
	if len(r.handles) != 1 {
		return 0, phase9Replan(fmt.Sprintf("visible window with exact title %q not found", title))
	}
	return r.handles[0], nil
}

type phase9GUIThreadInfo struct {
	Size, Flags                                        uint32
	Active, Focus, Capture, MenuOwner, MoveSize, Caret uintptr
	CaretRect                                          phase9RECT
}

func phase9WindowAt(x, y int) (uintptr, uintptr) {
	var hit uintptr
	if unsafe.Sizeof(uintptr(0)) == 8 {
		packed := uint64(uint32(int32(x))) | uint64(uint32(int32(y)))<<32
		hit, _, _ = phase9WindowFromPoint.Call(uintptr(packed))
	} else {
		hit, _, _ = phase9WindowFromPoint.Call(uintptr(uint32(int32(x))), uintptr(uint32(int32(y))))
	}
	if hit == 0 {
		return 0, 0
	}
	root, _, _ := phase9GetAncestor.Call(hit, 2)
	return root, hit
}

func phase9CollectEvidence(ctx context.Context, g phase7ScreenLayout, step phase7DesktopInstruction, list, access bool) (phase9Evidence, error) {
	var ev phase9Evidence
	if err := ctx.Err(); err != nil {
		return ev, err
	}
	unlock, err := phase9PhysicalThread()
	if err != nil {
		return ev, err
	}
	defer unlock()
	if err = phase2CheckInteractiveDesktop(); err != nil {
		return ev, err
	}
	fg, _, _ := phase8ForegroundWindow.Call()
	ev.Foreground, err = phase9WindowInfo(fg)
	if err != nil {
		return ev, err
	}
	target, hit := fg, uintptr(0)
	switch step.Instruction {
	case "window":
		target, err = phase9FindExactWindow(step.WindowTitle)
		if err != nil {
			return ev, err
		}
	case "click", "rclick", "dclick", "hold", "drag":
		x, y, e := phase7PixelPoint(step, g, false)
		if e != nil {
			return ev, e
		}
		target, hit = phase9WindowAt(x, y)
		if step.Instruction == "drag" {
			tx, ty, e := phase7PixelPoint(step, g, true)
			if e != nil {
				return ev, e
			}
			root, child := phase9WindowAt(tx, ty)
			ev.DragTarget, err = phase9WindowInfo(root)
			if err != nil {
				return ev, err
			}
			ev.DragHit, err = phase9WindowInfo(child)
			if err != nil {
				return ev, err
			}
		}
	case "scroll":
		var point struct{ X, Y int32 }
		ok, _, e := phase7GetCursorPos.Call(uintptr(unsafe.Pointer(&point)))
		if ok == 0 {
			return ev, fmt.Errorf("cannot determine scroll target: %v", e)
		}
		target, hit = phase9WindowAt(int(point.X), int(point.Y))
	case "kb", "type":
		if ev.Foreground != nil {
			info := phase9GUIThreadInfo{Size: uint32(unsafe.Sizeof(phase9GUIThreadInfo{}))}
			ok, _, _ := phase9GetGUIThreadInfo.Call(uintptr(ev.Foreground.Thread), uintptr(unsafe.Pointer(&info)))
			if ok == 0 {
				return ev, phase9Replan("cannot determine keyboard focus")
			}
			hit = info.Focus
			if hit == 0 {
				return ev, phase9Replan("no focused keyboard control")
			}
			root, _, _ := phase9GetAncestor.Call(hit, 2)
			if root != fg {
				return ev, phase9Replan("keyboard focus is outside the foreground window")
			}
		}
	}
	ev.Target, err = phase9WindowInfo(target)
	if err != nil {
		return ev, err
	}
	ev.Hit, err = phase9WindowInfo(hit)
	if err != nil {
		return ev, err
	}
	if list {
		r := phase9WindowList{}
		phase9WindowMu.Lock()
		phase9WindowActive = &r
		phase7EnumWindows.Call(phase9WindowCallback, 0)
		phase9WindowActive = nil
		phase9WindowMu.Unlock()
		ev.Windows = r.windows
	}
	if access && target != 0 && ev.Target != nil && !ev.Target.Hung {
		ev.Accessibility, ev.AccessibilityStatus = phase9InspectUIA(ctx, target, ev.Target.PID)
	}
	if err = phase2CheckInteractiveDesktop(); err != nil {
		return ev, err
	}
	return ev, ctx.Err()
}

// UI Automation only reads bounded structural metadata. No Invoke, Value,
// selection, text pattern, or input calls; no app-provided strings enter a
// command. Do not enumerate password fields or names of editable controls.
const phase9UIAScript = `$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)
Add-Type -AssemblyName UIAutomationClient
Add-Type -AssemblyName UIAutomationTypes
$h = [IntPtr]::new([Int64]::Parse($env:AGENTGO_UIA_HANDLE))
$pidExpected = [Int32]::Parse($env:AGENTGO_UIA_PID)
$root = [System.Windows.Automation.AutomationElement]::FromHandle($h)
if ($null -eq $root -or $root.Current.ProcessId -ne $pidExpected) { throw 'Window no longer matches' }
$walker = [System.Windows.Automation.TreeWalker]::ControlViewWalker
$queue = New-Object System.Collections.Queue
$queue.Enqueue($root)
$result = New-Object System.Collections.ArrayList
$seen = 0
function Short([string]$s, [int]$max) { if ($null -eq $s) { return '' }; if ($s.Length -gt $max) { return $s.Substring(0,$max) }; return $s }
while ($queue.Count -gt 0 -and $seen -lt 100 -and $result.Count -lt 48) {
  $node = $queue.Dequeue(); $seen++
  try {
    $p = $node.Current
    if ($p.IsPassword) { continue }
    $ct = [string]$p.ControlType.ProgrammaticName
    $r = $p.BoundingRectangle
    if (-not $p.IsOffscreen -and -not $r.IsEmpty -and $p.ProcessId -eq $pidExpected -and $r.Width -gt 0 -and $r.Height -gt 0) {
      $name = ''; if ($ct -notmatch 'Edit|Document|Text') { $name = Short $p.Name 160 }
      [void]$result.Add([pscustomobject]@{name=$name;control_type=(Short $ct 80);automation_id=(Short $p.AutomationId 120);enabled=$p.IsEnabled;focused=$p.HasKeyboardFocus;left=$r.Left;top=$r.Top;width=$r.Width;height=$r.Height})
    }
    if ($p.ProcessId -eq $pidExpected -and $queue.Count -lt 100) {
      $child = $walker.GetFirstChild($node); $siblings = 0
      while ($null -ne $child -and $queue.Count -lt 100 -and $siblings -lt 100) { $queue.Enqueue($child); $siblings++; $child = $walker.GetNextSibling($child) }
    }
  } catch { }
}
ConvertTo-Json -InputObject @($result.ToArray()) -Compress -Depth 3`

type phase9BoundedBuffer struct {
	bytes.Buffer
	max int
}

func (b *phase9BoundedBuffer) Write(p []byte) (int, error) {
	if len(p) > b.max-b.Len() {
		return 0, errors.New("bounded inspection output exceeded")
	}
	return b.Buffer.Write(p)
}
func phase9InspectUIA(ctx context.Context, hwnd uintptr, pid uint32) ([]phase9AccessibleElement, string) {
	c, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	// Fixed, trusted Windows executable path; no project PATH lookup.
	windows := os.Getenv("SystemRoot")
	if windows == "" {
		return nil, "SystemRoot unavailable"
	}
	exe := windows + `\System32\WindowsPowerShell\v1.0\powershell.exe`
	cmd := exec.CommandContext(c, exe, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", phase9UIAScript)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	cmd.Env = append(os.Environ(), "AGENTGO_UIA_HANDLE="+strconv.FormatUint(uint64(hwnd), 10), "AGENTGO_UIA_PID="+strconv.FormatUint(uint64(pid), 10))
	out := &phase9BoundedBuffer{max: 96 << 10}
	errOut := &phase9BoundedBuffer{max: 8 << 10}
	cmd.Stdout = out
	cmd.Stderr = errOut
	if err := cmd.Run(); err != nil {
		return nil, "UI Automation unavailable or timed out; use screenshot evidence"
	}
	var elements []phase9AccessibleElement
	if err := json.Unmarshal(bytes.TrimSpace(bytes.TrimPrefix(out.Bytes(), []byte{0xEF, 0xBB, 0xBF})), &elements); err != nil || len(elements) > 48 {
		return nil, "UI Automation returned invalid or excessive metadata"
	}
	return elements, "read-only UI Automation metadata (bounded; custom or elevated controls may be unavailable)"
}

// Only diagnose; never automatically launch/restart a program or dismiss a
// dialog. PID reuse and provider limitations mean an exit is not proof of a crash.
func phase9TrackPriorTarget(ctx context.Context, prior *phase9Window) *phase9PriorTarget {
	if prior == nil || ctx.Err() != nil {
		return nil
	}
	result := &phase9PriorTarget{Window: *prior, Status: "window closed or replaced", ProcessStatus: "unknown"}
	unlock, e := phase9PhysicalThread()
	if e != nil {
		return result
	}
	defer unlock()
	if phase2CheckInteractiveDesktop() != nil {
		return result
	}
	if raw, e := strconv.ParseUint(prior.Handle, 16, 64); e == nil {
		w, e := phase9WindowInfo(uintptr(raw))
		if e == nil && w != nil && w.PID == prior.PID && w.Thread == prior.Thread && w.Class == prior.Class {
			result.Window = *w
			result.Status = "window still present"
			if w.Hung {
				result.Status = "window unresponsive"
			}
		}
	}
	// SYNCHRONIZE only; no process modification. A signalled process has exited.
	h, _, _ := phase9OpenProcess.Call(0x00100000, 0, uintptr(prior.PID))
	if h == 0 {
		result.ProcessStatus = "process missing or access denied"
		return result
	}
	defer phase9CloseHandle.Call(h)
	status, _, _ := phase9WaitProcess.Call(h, 0)
	switch status {
	case 0:
		result.ProcessStatus = "process exited"
	case 258:
		result.ProcessStatus = "process present"
	}
	return result
}
