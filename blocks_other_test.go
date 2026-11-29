//go:build !darwin && !linux && !windows

package main_test

import "testing"

// sharesBlocks can't tell on this platform.
func sharesBlocks(*testing.T, string, string) (bool, bool) {
	return false, false
}

// isInline is false: nothing here is checked.
func isInline(*testing.T, string) bool {
	return false
}

// canClone is false: nothing here clones.
func canClone(*testing.T, string) bool {
	return false
}
