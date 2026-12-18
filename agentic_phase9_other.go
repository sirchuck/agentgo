//go:build !windows

package main

import (
	"context"
	"errors"
)

func phase9CaptureViewport(ctx context.Context, g phase7ScreenLayout, v phase9Viewport) ([]byte, error) {
	return nil, errors.New("desktop capture requires Windows")
}
func phase9CollectEvidence(ctx context.Context, g phase7ScreenLayout, s phase7DesktopInstruction, list, access bool) (phase9Evidence, error) {
	return phase9Evidence{}, errors.New("desktop inspection requires Windows")
}

func phase9TrackPriorTarget(ctx context.Context, prior *phase9Window) *phase9PriorTarget { return nil }
