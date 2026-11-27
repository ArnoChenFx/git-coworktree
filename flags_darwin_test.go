package main_test

import (
	"fmt"
	"os"
	"syscall"
	"testing"

	"golang.org/x/sys/unix" //nolint:depguard // x/sys is a declared dependency; the test sets a BSD flag.
)

// testXattr names the extended attribute that setups put on files. macOS
// accepts any name.
const testXattr = "com.example.coworktree"

// bsdFlags returns the BSD file flags (st_flags) of info, such as UF_HIDDEN.
func bsdFlags(info os.FileInfo) string {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "?"
	}

	return fmt.Sprintf("%#x", stat.Flags)
}

// setNodump sets UF_NODUMP, a BSD flag that a clone would copy.
func setNodump(t *testing.T, path string) {
	t.Helper()

	err := unix.Chflags(path, unix.UF_NODUMP)
	if err != nil {
		t.Fatal(err)
	}
}
