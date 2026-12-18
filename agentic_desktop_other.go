//go:build !windows

package main

import (
	"context"
	"errors"
)

func phase2CaptureHostDesktop(ctx context.Context) ([]byte, error) {
	return nil, errors.New("host desktop capture requires Windows with an interactive desktop")
}
func phase2HostDesktopInput(action string, x, y int, text string) error {
	return errors.New("host desktop input requires Windows with an interactive desktop")
}
