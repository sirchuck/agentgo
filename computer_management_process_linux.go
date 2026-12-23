//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func cmmNativeProcessesAvailable() bool { return true }

func cmmConfigureIndependentProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func cmmPrepareForegroundCommand(*exec.Cmd) error { return nil }
func cmmResumeForegroundCommand(*exec.Cmd) error  { return nil }

var cmmForegroundReapMu sync.Mutex

func cmmSignalForegroundCommand(_ *agenticProcessController, cmd *exec.Cmd, force bool) error {
	if cmd == nil || cmd.Process == nil {
		return errors.New("the foreground command has not started")
	}
	cmmForegroundReapMu.Lock()
	defer cmmForegroundReapMu.Unlock()
	// ECHILD means this process was already reaped. In particular, never turn
	// its old PID into a process-group lookup after completion.
	var info unix.Siginfo
	err := unix.Waitid(unix.P_PID, cmd.Process.Pid, &info, unix.WEXITED|unix.WNOWAIT|unix.WNOHANG, nil)
	if errors.Is(err, unix.ECHILD) {
		return nil
	}
	if err != nil {
		return err
	}
	group, err := unix.Getpgid(cmd.Process.Pid)
	if err != nil {
		return err
	}
	if group != cmd.Process.Pid {
		return errors.New("the foreground process no longer belongs to its original owned group")
	}
	signal := unix.SIGTERM
	if force {
		signal = unix.SIGKILL
	}
	err = unix.Kill(-cmd.Process.Pid, signal)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	return err
}

// Preserve the exited parent as our unreaped child until cleanup is complete.
// Its PID cannot be reused during the process-group signal. Calling cmd.Wait
// first would reap it and make a later kill(-oldPID) unsafe.
func cmmWaitForegroundCommand(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return errors.New("the foreground command has not started")
	}
	var info unix.Siginfo
	var observed error
	for {
		observed = unix.Waitid(unix.P_PID, cmd.Process.Pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if !errors.Is(observed, unix.EINTR) {
			break
		}
	}
	// This lock starts only after the blocking exit observation. Stop can
	// signal a live child while waitid is waiting; reaping and signalling are
	// serialized so neither can act on a recycled PID.
	cmmForegroundReapMu.Lock()
	defer cmmForegroundReapMu.Unlock()
	var cleanup error
	if observed == nil {
		group, err := unix.Getpgid(cmd.Process.Pid)
		if err != nil {
			cleanup = err
		} else if group != cmd.Process.Pid {
			cleanup = errors.New("the foreground process group changed before cleanup")
		} else if err = unix.Kill(-group, unix.SIGKILL); err != nil && !errors.Is(err, unix.ESRCH) {
			cleanup = err
		}
	} else {
		cleanup = fmt.Errorf("could not preserve the foreground parent for safe child cleanup: %w", observed)
	}
	waited := cmd.Wait()
	if cleanup != nil {
		return errors.Join(waited, cleanup)
	}
	return waited
}

type cmmLinuxProcessStat struct {
	name, status, started string
	parent                int
}

func cmmReadLinuxProcessStat(pid int) (cmmLinuxProcessStat, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if errors.Is(err, os.ErrNotExist) {
		return cmmLinuxProcessStat{}, cmmErrProcessNotRunning
	}
	if err != nil {
		return cmmLinuxProcessStat{}, err
	}
	text := string(data)
	open, close := strings.Index(text, "("), strings.LastIndex(text, ")")
	if open < 0 || close <= open {
		return cmmLinuxProcessStat{}, errors.New("the native process record is malformed")
	}
	fields := strings.Fields(text[close+1:])
	if len(fields) < 20 {
		return cmmLinuxProcessStat{}, errors.New("the native process record is incomplete")
	}
	if fields[0] == "Z" || fields[0] == "X" || fields[0] == "x" {
		return cmmLinuxProcessStat{}, cmmErrProcessNotRunning
	}
	if _, err := strconv.ParseUint(fields[19], 10, 64); err != nil {
		return cmmLinuxProcessStat{}, errors.New("the process start time is unavailable")
	}
	parent, _ := strconv.Atoi(fields[1])
	return cmmLinuxProcessStat{name: text[open+1 : close], status: fields[0], started: fields[19], parent: parent}, nil
}

func cmmNativeInspectHostProcess(ctx context.Context, pid int) (cmmProcessInfo, error) {
	if err := ctx.Err(); err != nil {
		return cmmProcessInfo{}, err
	}
	before, err := cmmReadLinuxProcessStat(pid)
	if err != nil {
		return cmmProcessInfo{}, err
	}
	image := fmt.Sprintf("/proc/%d/exe", pid)
	executable, err := os.Readlink(image)
	if errors.Is(err, os.ErrNotExist) {
		return cmmProcessInfo{}, cmmErrProcessNotRunning
	}
	if err != nil {
		return cmmProcessInfo{}, fmt.Errorf("the process executable cannot be inspected: %w", err)
	}
	var imageStat unix.Stat_t
	if err := unix.Stat(image, &imageStat); err != nil {
		return cmmProcessInfo{}, err
	}
	after, err := cmmReadLinuxProcessStat(pid)
	if err != nil {
		return cmmProcessInfo{}, err
	}
	imageAfter, err := os.Readlink(image)
	if err != nil {
		return cmmProcessInfo{}, err
	}
	if before.started != after.started || executable != imageAfter {
		return cmmProcessInfo{}, cmmErrProcessIdentityChanged
	}
	if err := ctx.Err(); err != nil {
		return cmmProcessInfo{}, err
	}
	bootID, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil || len(bootID) == 0 || len(bootID) > 128 {
		return cmmProcessInfo{}, errors.New("the host boot identity is unavailable")
	}
	identity := cmmProcessIdentity("linux", strings.TrimSpace(string(bootID)), strconv.Itoa(pid), before.started, executable, strconv.FormatUint(uint64(imageStat.Dev), 10), strconv.FormatUint(imageStat.Ino, 10))
	return cmmProcessInfo{PID: pid, ParentPID: after.parent, Name: after.name, Executable: executable, Identity: identity, Status: strings.ToLower(linuxProcessStatus(after.status))}, nil
}

func cmmNativeListHostProcesses(ctx context.Context, filter string, limit int) ([]cmmProcessInfo, bool, error) {
	dir, err := os.Open("/proc")
	if err != nil {
		return nil, false, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(cmmProcessScanLimit + 1)
	if err != nil && len(entries) == 0 {
		return nil, false, err
	}
	truncated := len(entries) > cmmProcessScanLimit
	if truncated {
		entries = entries[:cmmProcessScanLimit]
	}
	result := []cmmProcessInfo{}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		info, err := cmmNativeInspectHostProcess(ctx, pid)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, false, err
			}
			// Show a live name/PID even when its executable is protected. An empty
			// identity is deliberately nonactionable and is not proof of absence.
			stat, statErr := cmmReadLinuxProcessStat(pid)
			if statErr != nil {
				continue
			}
			info = cmmProcessInfo{PID: pid, ParentPID: stat.parent, Name: stat.name, Status: "unavailable"}
		}
		if !cmmProcessMatches(info, filter) {
			continue
		}
		if len(result) == limit {
			return result, true, nil
		}
		result = append(result, info)
	}
	return result, truncated, nil
}

func cmmNativeStopIndependent(ctx context.Context, target cmmProcessInfo, force bool) (string, error) {
	fd, err := unix.PidfdOpen(target.PID, 0)
	if errors.Is(err, unix.ESRCH) {
		return "not_running", nil
	}
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) {
		return "", errors.New("safe process control requires Linux pidfd support; no signal was sent")
	}
	if err != nil {
		return "", fmt.Errorf("the process handle could not be opened: %w", err)
	}
	defer unix.Close(fd)
	current, err := cmmNativeInspectHostProcess(ctx, target.PID)
	if errors.Is(err, cmmErrProcessNotRunning) {
		return "not_running", nil
	}
	if err != nil {
		return "", err
	}
	if current.Identity != target.Identity || filepath.Clean(current.Executable) != filepath.Clean(target.Executable) {
		return "", cmmErrProcessIdentityChanged
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// pidfd pins the inspected process. If that PID exits and is reused after
	// this check, the signal still cannot be delivered to its replacement.
	signal := unix.SIGTERM
	if force {
		signal = unix.SIGKILL
	}
	if err := unix.PidfdSendSignal(fd, signal, nil, 0); errors.Is(err, unix.ESRCH) {
		return "not_running", nil
	} else if err != nil {
		return "", err
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if err := ctx.Err(); err != nil {
			return "still_running", err
		}
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, 50)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return "", err
		}
		if n > 0 && fds[0].Revents&(unix.POLLIN|unix.POLLHUP) != 0 {
			return "stopped", nil
		}
		if !time.Now().Before(deadline) {
			return "still_running", nil
		}
	}
}
