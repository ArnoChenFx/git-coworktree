package main_test

import "os"

// bsdFlags returns "-": Linux has no BSD file flags.
func bsdFlags(_ os.FileInfo) string {
	return "-"
}
