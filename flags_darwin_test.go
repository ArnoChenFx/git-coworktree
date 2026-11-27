package main_test

import (
	"fmt"
	"os"
	"syscall"
)

// bsdFlags returns the BSD file flags (st_flags) of info, such as UF_HIDDEN.
func bsdFlags(info os.FileInfo) string {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "?"
	}

	return fmt.Sprintf("%#x", stat.Flags)
}
