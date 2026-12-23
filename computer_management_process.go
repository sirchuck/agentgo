package main

// Host process operations use a fresh native snapshot. These are deliberately
// separate from the project runtime manager: a launched app is not monitored,
// restarted, or owned by a later AgentGO task.
import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type cmmProcessInfo struct {
	PID        int    `json:"pid"`
	ParentPID  int    `json:"parentPid,omitempty"`
	Name       string `json:"name"`
	Executable string `json:"executable"`
	Identity   string `json:"identity"`
	Status     string `json:"status"`
}

var (
	cmmErrProcessNotRunning      = errors.New("the process is no longer running")
	cmmErrProcessIdentityChanged = errors.New("the process identity changed; inspect it again before requesting a new approval")
)

const cmmProcessScanLimit = 16384

func cmmProcessIdentity(parts ...string) string {
	digest := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(digest[:])
}

func cmmHostProcessesAvailable() bool { return cmmNativeProcessesAvailable() }

func cmmProcessMatches(info cmmProcessInfo, filter string) bool {
	return filter == "" || strings.Contains(strings.ToLower(info.Name), filter) || strings.Contains(strings.ToLower(info.Executable), filter) || strconv.Itoa(info.PID) == filter
}

func cmmListHostProcesses(ctx context.Context, filter string, limit int) ([]cmmProcessInfo, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	filter = strings.ToLower(strings.TrimSpace(filter))
	if len(filter) > 256 || strings.ContainsAny(filter, "\x00\r\n") {
		return nil, false, errors.New("use a process name, executable path fragment, or PID of at most 256 characters")
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 200 {
		limit = 200
	}
	processes, truncated, err := cmmNativeListHostProcesses(ctx, filter, limit)
	if err != nil {
		return nil, false, err
	}
	sort.Slice(processes, func(i, j int) bool {
		if strings.EqualFold(processes[i].Name, processes[j].Name) {
			return processes[i].PID < processes[j].PID
		}
		return strings.ToLower(processes[i].Name) < strings.ToLower(processes[j].Name)
	})
	return processes, truncated, nil
}

func cmmInspectHostProcess(ctx context.Context, pid int) (cmmProcessInfo, error) {
	if err := ctx.Err(); err != nil {
		return cmmProcessInfo{}, err
	}
	if pid <= 0 || uint64(pid) > uint64(^uint32(0)) {
		return cmmProcessInfo{}, errors.New("use a positive host process ID")
	}
	return cmmNativeInspectHostProcess(ctx, pid)
}

func cmmStartIndependent(ctx context.Context, command computerManagementCommand) (cmmProcessInfo, error) {
	return cmmStartIndependentWithEnvironment(ctx, command, os.Environ())
}

// environment is supplied by the command runner after applying its environment
// policy. No pipe survives this call. Wait only reaps our child; it does not
// poll, retain a managed-app entry, or trigger a model call.
func cmmStartIndependentWithEnvironment(ctx context.Context, command computerManagementCommand, environment []string) (cmmProcessInfo, error) {
	if !cmmHostProcessesAvailable() {
		return cmmProcessInfo{}, errors.New("host process controls are not available on this operating system")
	}
	if err := ctx.Err(); err != nil {
		return cmmProcessInfo{}, err
	}
	if !filepath.IsAbs(command.Executable) || !filepath.IsAbs(command.WorkingDirectory) {
		return cmmProcessInfo{}, errors.New("an independent launch requires an approved absolute executable and working directory")
	}
	cmd := exec.Command(command.Executable, command.Args...)
	cmd.Dir = command.WorkingDirectory
	cmd.Env = append([]string{}, environment...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	cmmConfigureIndependentProcess(cmd)
	if err := ctx.Err(); err != nil {
		return cmmProcessInfo{}, err
	}
	if err := cmd.Start(); err != nil {
		return cmmProcessInfo{}, fmt.Errorf("the application could not be started: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(150 * time.Millisecond)
	defer timer.Stop()
	select {
	case err := <-done:
		if err != nil {
			return cmmProcessInfo{}, fmt.Errorf("the launched process exited before startup could be confirmed: %w", err)
		}
		return cmmProcessInfo{}, errors.New("the launched process exited before startup could be confirmed; a launcher may have handed off to another process, so inspect the current process list")
	case <-timer.C:
	case <-ctx.Done():
		// Creation already succeeded. The application is independent; cancellation
		// must not silently kill it. Inspect and report the launched PID below.
	}
	inspection, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	info, err := cmmInspectHostProcess(inspection, cmd.Process.Pid)
	if err != nil {
		return cmmProcessInfo{}, fmt.Errorf("the application was launched but its running process could not be confirmed; inspect the host process list: %w", err)
	}
	info.Status = "running"
	return info, nil
}

func cmmStopIndependent(ctx context.Context, target cmmProcessInfo, force bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if target.PID <= 1 || target.PID == os.Getpid() {
		return "", errors.New("AgentGO cannot stop itself or the host system process")
	}
	if target.Identity == "" || len(target.Identity) != 64 || target.Executable == "" {
		return "", errors.New("a fresh process identity and executable path are required before stopping an application")
	}
	return cmmNativeStopIndependent(ctx, target, force)
}

// Completion may win the race against an Emergency Stop. Native signalling
// checks the still-owned child/process handle before addressing any group.
func cmmStopForegroundCommand(controller *agenticProcessController, cmd *exec.Cmd, done <-chan error, grace time.Duration) (error, error) {
	select {
	case err := <-done:
		return err, nil
	default:
	}
	softErr := cmmSignalForegroundCommand(controller, cmd, false)
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case err := <-done:
		return err, nil
	case <-timer.C:
	}
	forceErr := cmmSignalForegroundCommand(controller, cmd, true)
	forceTimer := time.NewTimer(5 * time.Second)
	defer forceTimer.Stop()
	select {
	case err := <-done:
		return err, nil
	case <-forceTimer.C:
		return nil, errors.Join(errors.New("foreground termination could not be confirmed; inspect the host process list"), softErr, forceErr)
	}
}
