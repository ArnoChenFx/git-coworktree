//go:build !darwin && !linux

package main_test

import "os"

// bsdFlags returns "-": the tests don't read BSD flags on this platform.
func bsdFlags(_ os.FileInfo) string {
	return "-"
}
