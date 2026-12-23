//go:build !windows

package main

// UNC/URL paths are rejected by the shared validator. Host actions still have
// no executor in Phase 7A; non-Windows mount checks belong to that executor's
// platform-specific target verification before any future dispatch.
func computerManagementLocalVolume(path string) error { return nil }
