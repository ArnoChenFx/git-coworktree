//go:build !darwin && !windows

package main

import (
	"golang.org/x/sys/unix" //nolint:depguard // x/sys is a declared dependency; the signature names its Stat_t.
)

// hasBSDFlags is false: FICLONE copies data only, into a file this program
// creates, so source flags never reach the clone.
func hasBSDFlags(*unix.Stat_t) bool {
	return false
}

// xattrsCloneSafe is true for the same reason.
func xattrsCloneSafe(int) bool {
	return true
}
