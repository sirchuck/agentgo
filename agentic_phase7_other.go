//go:build !windows

package main

import (
	"context"
	"errors"
)

func phase7DesktopGeometry() (phase7ScreenLayout, error) {
	return phase7ScreenLayout{}, errors.New("Phase 7 desktop control is currently Windows-only")
}
func phase7ApplyDesktopInstruction(ctx context.Context, s phase7DesktopInstruction, g phase7ScreenLayout) error {
	return errors.New("Phase 7 desktop input requires Windows")
}
func phase7ReleaseHeldInput() {}
