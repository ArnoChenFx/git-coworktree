//go:build !(darwin || linux || freebsd || netbsd) && !windows

package main_test

import "testing"

// These platforms have no Llistxattr and Lgetxattr in x/sys, the calls that the
// tests use to compare extended attributes.

// xattrs lists no attributes: they aren't compared here.
func xattrs(string) (string, error) {
	return "", nil
}

// setXattr skips the test: the scenarios that need an extended attribute can't
// check it here.
func setXattr(t *testing.T, _ string) {
	t.Helper()
	t.Skip("this platform has no extended attribute calls in x/sys")
}
