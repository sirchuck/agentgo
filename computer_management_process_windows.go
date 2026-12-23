//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func cmmNativeProcessesAvailable() bool { return true }

func cmmConfigureIndependentProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS}
}

// The command runner calls this after creating its Job Object controller.
// Suspending the initial thread prevents a fast child from spawning outside
// the job before AfterStart has assigned the foreground process to it.
func cmmPrepareForegroundCommand(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process != nil {
		return errors.New("prepare foreground containment before starting the command")
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	return nil
}

func cmmResumeForegroundCommand(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil || cmd.SysProcAttr == nil || cmd.SysProcAttr.CreationFlags&windows.CREATE_SUSPENDED == 0 {
		return errors.New("the foreground process was not created with its startup thread suspended")
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	if err = windows.Thread32First(snapshot, &entry); err != nil {
		return err
	}
	threads := []uint32{}
	for scanned := 0; ; scanned++ {
		if scanned >= cmmProcessScanLimit {
			return errors.New("the foreground startup thread could not be identified within the native snapshot limit")
		}
		if entry.OwnerProcessID == uint32(cmd.Process.Pid) {
			threads = append(threads, entry.ThreadID)
		}
		entry = windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
		if err = windows.Thread32Next(snapshot, &entry); err != nil {
			if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				return err
			}
			break
		}
	}
	// A normally suspended new process has exactly its initial thread. An
	// ambiguous/injected thread set is failed closed rather than guessed at.
	if len(threads) != 1 {
		return errors.New("the suspended foreground startup thread is ambiguous; the command was not resumed")
	}
	thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME|windows.THREAD_QUERY_LIMITED_INFORMATION, false, threads[0])
	if err != nil {
		return err
	}
	defer windows.CloseHandle(thread)
	owner, _, ownerErr := cmmGetProcessIDOfThread.Call(uintptr(thread))
	if owner == 0 {
		return fmt.Errorf("the startup thread owner could not be verified: %w", ownerErr)
	}
	if owner != uintptr(cmd.Process.Pid) {
		return errors.New("the startup thread identity changed; the command was not resumed")
	}
	previous, err := windows.ResumeThread(thread)
	if err != nil {
		return err
	}
	if previous != 1 {
		return errors.New("the foreground startup thread suspension changed unexpectedly")
	}
	return nil
}

func cmmWaitForegroundCommand(cmd *exec.Cmd) error { return cmd.Wait() }

var cmmGetProcessIDOfThread = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessIdOfThread")
var cmmIsProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

func cmmSignalForegroundCommand(controller *agenticProcessController, cmd *exec.Cmd, force bool) error {
	if controller == nil || controller.job == 0 || cmd == nil || cmd.Process == nil {
		return errors.New("the foreground command has no owned process job")
	}
	if force {
		controller.Force(cmd) // TerminateJobObject addresses only this owned job.
		return nil
	}
	handle, err := cmmWindowsOpenProcess(cmd.Process.Pid, false)
	if errors.Is(err, cmmErrProcessNotRunning) {
		return nil
	}
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	state, err := windows.WaitForSingleObject(handle, 0)
	if err != nil {
		return err
	}
	if state == windows.WAIT_OBJECT_0 {
		return nil
	}
	var belongs int32
	ok, _, callErr := cmmIsProcessInJob.Call(uintptr(handle), uintptr(controller.job), uintptr(unsafe.Pointer(&belongs)))
	if ok == 0 {
		return fmt.Errorf("the foreground process job could not be verified: %w", callErr)
	}
	if belongs == 0 {
		return errors.New("the old foreground PID no longer belongs to this task's process job")
	}
	// The owned-process handle pins the PID across the console-group request.
	controller.Graceful(cmd)
	return nil
}

func cmmWindowsOpenProcess(pid int, force bool) (windows.Handle, error) {
	rights := uint32(windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.SYNCHRONIZE)
	if force {
		rights |= windows.PROCESS_TERMINATE
	}
	handle, err := windows.OpenProcess(rights, false, uint32(pid))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return 0, cmmErrProcessNotRunning
	}
	return handle, err
}

func cmmWindowsInspectHandle(ctx context.Context, handle windows.Handle, pid int) (cmmProcessInfo, error) {
	if err := ctx.Err(); err != nil {
		return cmmProcessInfo{}, err
	}
	state, err := windows.WaitForSingleObject(handle, 0)
	if err != nil {
		return cmmProcessInfo{}, err
	}
	if state == windows.WAIT_OBJECT_0 {
		return cmmProcessInfo{}, cmmErrProcessNotRunning
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(handle, &created, &exited, &kernel, &user); err != nil {
		return cmmProcessInfo{}, err
	}
	buffer := make([]uint16, 32768)
	size := uint32(len(buffer))
	if err := windows.QueryFullProcessImageName(handle, 0, &buffer[0], &size); err != nil {
		return cmmProcessInfo{}, err
	}
	if size == 0 {
		return cmmProcessInfo{}, errors.New("the process executable is unavailable")
	}
	executable := filepath.Clean(windows.UTF16ToString(buffer[:size]))
	birth := uint64(created.HighDateTime)<<32 | uint64(created.LowDateTime)
	if birth == 0 {
		return cmmProcessInfo{}, errors.New("the process creation time is unavailable")
	}
	identity := cmmProcessIdentity("windows", strconv.Itoa(pid), strconv.FormatUint(birth, 10), strings.ToLower(executable))
	return cmmProcessInfo{PID: pid, Name: filepath.Base(executable), Executable: executable, Identity: identity, Status: "running"}, nil
}

func cmmNativeInspectHostProcess(ctx context.Context, pid int) (cmmProcessInfo, error) {
	handle, err := cmmWindowsOpenProcess(pid, false)
	if err != nil {
		return cmmProcessInfo{}, err
	}
	defer windows.CloseHandle(handle)
	return cmmWindowsInspectHandle(ctx, handle, pid)
}

func cmmNativeListHostProcesses(ctx context.Context, filter string, limit int) ([]cmmProcessInfo, bool, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, false, err
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	if err := windows.Process32First(snapshot, &entry); err != nil {
		if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
			return []cmmProcessInfo{}, false, nil
		}
		return nil, false, err
	}
	result := []cmmProcessInfo{}
	truncated, scanned := false, 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		scanned++
		if scanned > cmmProcessScanLimit {
			truncated = true
			break
		}
		if entry.ProcessID > 0 {
			info, err := cmmNativeInspectHostProcess(ctx, int(entry.ProcessID))
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, false, err
			}
			if err != nil && !errors.Is(err, cmmErrProcessNotRunning) {
				info = cmmProcessInfo{PID: int(entry.ProcessID), Name: windows.UTF16ToString(entry.ExeFile[:]), Status: "unavailable"}
			}
			if info.PID > 0 && cmmProcessMatches(info, filter) {
				info.ParentPID = int(entry.ParentProcessID)
				if len(result) == limit {
					return result, true, nil
				} else {
					result = append(result, info)
				}
			}
		}
		entry = windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
		if err := windows.Process32Next(snapshot, &entry); err != nil {
			if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				return nil, false, err
			}
			break
		}
	}
	return result, truncated, nil
}

type cmmWindowCloseRequest struct {
	ctx    context.Context
	pid    uint32
	handle windows.Handle
	posted int
	err    error
}

var (
	cmmWindowCloseMu       sync.Mutex
	cmmWindowCloseSerial   uintptr
	cmmWindowCloseRequests = map[uintptr]*cmmWindowCloseRequest{}
	cmmPostMessageW        = windows.NewLazySystemDLL("user32.dll").NewProc("PostMessageW")
	// One callback for the process lifetime. NewCallback allocations cannot be
	// freed on Windows, so per-request callbacks would eventually exhaust them.
	cmmWindowCloseCallback = syscall.NewCallback(func(hwnd uintptr, token uintptr) uintptr {
		cmmWindowCloseMu.Lock()
		request := cmmWindowCloseRequests[token]
		cmmWindowCloseMu.Unlock()
		if request == nil {
			return 0
		}
		if err := request.ctx.Err(); err != nil {
			request.err = err
			return 0
		}
		state, err := windows.WaitForSingleObject(request.handle, 0)
		if err != nil {
			request.err = err
			return 0
		}
		if state == windows.WAIT_OBJECT_0 {
			return 0
		}
		var pid uint32
		if _, err := windows.GetWindowThreadProcessId(windows.HWND(hwnd), &pid); err != nil || pid != request.pid {
			return 1
		}
		ok, _, callErr := cmmPostMessageW.Call(hwnd, 0x0010 /* WM_CLOSE */, 0, 0)
		if ok == 0 {
			request.err = fmt.Errorf("Windows refused the application's close request: %w", callErr)
		} else {
			request.posted++
		}
		return 1
	})
)

func cmmWindowsRequestClose(ctx context.Context, handle windows.Handle, pid int) (bool, error) {
	request := &cmmWindowCloseRequest{ctx: ctx, handle: handle, pid: uint32(pid)}
	cmmWindowCloseMu.Lock()
	cmmWindowCloseSerial++
	if cmmWindowCloseSerial == 0 {
		cmmWindowCloseSerial++
	}
	token := cmmWindowCloseSerial
	cmmWindowCloseRequests[token] = request
	cmmWindowCloseMu.Unlock()
	defer func() { cmmWindowCloseMu.Lock(); delete(cmmWindowCloseRequests, token); cmmWindowCloseMu.Unlock() }()
	// EnumWindows synchronously invokes the callback. The numeric token avoids
	// passing a Go pointer through LPARAM and is removed before returning.
	enumWindows := windows.NewLazySystemDLL("user32.dll").NewProc("EnumWindows")
	ok, _, enumErr := enumWindows.Call(cmmWindowCloseCallback, token)
	if request.err != nil && request.posted == 0 {
		return false, request.err
	}
	if ok == 0 && request.posted == 0 {
		state, err := windows.WaitForSingleObject(handle, 0)
		if err == nil && state == windows.WAIT_OBJECT_0 {
			return false, cmmErrProcessNotRunning
		}
		if enumErr != syscall.Errno(0) {
			return false, enumErr
		}
	}
	return request.posted > 0, nil
}

func cmmNativeStopIndependent(ctx context.Context, target cmmProcessInfo, force bool) (string, error) {
	handle, err := cmmWindowsOpenProcess(target.PID, force)
	if errors.Is(err, cmmErrProcessNotRunning) {
		return "not_running", nil
	}
	if err != nil {
		return "", fmt.Errorf("the process could not be opened with the current Windows permissions: %w", err)
	}
	defer windows.CloseHandle(handle)
	current, err := cmmWindowsInspectHandle(ctx, handle, target.PID)
	if errors.Is(err, cmmErrProcessNotRunning) {
		return "not_running", nil
	}
	if err != nil {
		return "", err
	}
	if current.Identity != target.Identity || !strings.EqualFold(current.Executable, filepath.Clean(target.Executable)) {
		return "", cmmErrProcessIdentityChanged
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Keep the opened process object until the operation ends. Both force and
	// exit confirmation use this handle rather than looking up an old PID.
	if force {
		if err := windows.TerminateProcess(handle, 1); err != nil {
			state, waitErr := windows.WaitForSingleObject(handle, 0)
			if waitErr == nil && state == windows.WAIT_OBJECT_0 {
				return "not_running", nil
			}
			return "", err
		}
	} else {
		posted, err := cmmWindowsRequestClose(ctx, handle, target.PID)
		if errors.Is(err, cmmErrProcessNotRunning) {
			return "not_running", nil
		}
		if err != nil {
			return "", err
		}
		if !posted {
			return "graceful_unavailable", nil
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if err := ctx.Err(); err != nil {
			return "still_running", err
		}
		state, err := windows.WaitForSingleObject(handle, 50)
		if err != nil {
			return "", err
		}
		if state == windows.WAIT_OBJECT_0 {
			return "stopped", nil
		}
		if !time.Now().Before(deadline) {
			return "still_running", nil
		}
	}
}
