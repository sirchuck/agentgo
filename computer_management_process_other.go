//go:build !linux && !windows

package main

import (
	"context"
	"errors"
	"os/exec"
)

func cmmNativeProcessesAvailable() bool            { return false }
func cmmConfigureIndependentProcess(*exec.Cmd)     {}
func cmmPrepareForegroundCommand(*exec.Cmd) error  { return nil }
func cmmResumeForegroundCommand(*exec.Cmd) error   { return nil }
func cmmWaitForegroundCommand(cmd *exec.Cmd) error { return cmd.Wait() }
func cmmSignalForegroundCommand(controller *agenticProcessController, cmd *exec.Cmd, force bool) error {
	if force {
		controller.Force(cmd)
	} else {
		controller.Graceful(cmd)
	}
	return nil
}
func cmmNativeListHostProcesses(context.Context, string, int) ([]cmmProcessInfo, bool, error) {
	return nil, false, errors.New("host process controls are not available on this operating system")
}
func cmmNativeInspectHostProcess(context.Context, int) (cmmProcessInfo, error) {
	return cmmProcessInfo{}, errors.New("host process controls are not available on this operating system")
}
func cmmNativeStopIndependent(context.Context, cmmProcessInfo, bool) (string, error) {
	return "", errors.New("host process controls are not available on this operating system")
}
