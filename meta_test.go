//go:build darwin || linux || freebsd || netbsd

package main_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix" //nolint:depguard // x/sys is a declared dependency; the test reads extended attributes.
)

// xattrs lists the extended attributes of path, without following a symlink,
// as sorted "name=hex-value" pairs.
func xattrs(path string) (string, error) {
	size, err := unix.Llistxattr(path, nil)
	if err != nil {
		return "", fmt.Errorf("list xattrs of %s: %w", path, err)
	}

	if size == 0 {
		return "", nil
	}

	buf := make([]byte, size)

	size, err = unix.Llistxattr(path, buf)
	if err != nil {
		return "", fmt.Errorf("list xattrs of %s: %w", path, err)
	}

	var pairs []string

	for name := range strings.SplitSeq(strings.TrimSuffix(string(buf[:size]), "\x00"), "\x00") {
		value, err := xattrValue(path, name)
		if err != nil {
			return "", err
		}

		pairs = append(pairs, fmt.Sprintf("%s=%x", name, value))
	}

	slices.Sort(pairs)

	return strings.Join(pairs, ","), nil
}

func xattrValue(path, name string) ([]byte, error) {
	size, err := unix.Lgetxattr(path, name, nil)
	if err != nil {
		return nil, fmt.Errorf("size of xattr %s of %s: %w", name, path, err)
	}

	value := make([]byte, size)

	size, err = unix.Lgetxattr(path, name, value)
	if err != nil {
		return nil, fmt.Errorf("read xattr %s of %s: %w", name, path, err)
	}

	return value[:size], nil
}

// setXattr gives path the extended attribute that setups use, and skips the test
// where the file system has none.
func setXattr(t *testing.T, path string) {
	t.Helper()

	err := unix.Setxattr(path, testXattr, []byte("v"), 0)
	if errors.Is(err, unix.ENOTSUP) {
		t.Skipf("this file system has no extended attributes: %v", err)
	}

	if err != nil {
		t.Fatal(err)
	}
}
