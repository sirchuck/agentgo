//go:build !windows

package main

import (
	"errors"
	"time"
)

func waitForAgentGOUpdaterParent(pid int, timeout time.Duration) error {
	return errors.New("the automatic update helper is only available on Windows")
}
