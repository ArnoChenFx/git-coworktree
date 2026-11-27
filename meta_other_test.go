//go:build !(darwin || linux || freebsd || netbsd)

package main_test

// These platforms have no Llistxattr and Lgetxattr in x/sys, the calls that the
// tests use to compare extended attributes.

// xattrs lists no attributes: they aren't compared here.
func xattrs(string) (string, error) {
	return "", nil
}
