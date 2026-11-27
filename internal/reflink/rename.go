//go:build darwin || linux

package reflink

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix" //nolint:depguard // the only dependency for clone syscalls; the default depguard list denies every non-stdlib import
)

// RenameNoReplace renames the entry oldName to newName inside dir, and fails
// with EEXIST, changing nothing, when newName exists.
//
// It asks the kernel for a rename that can't replace: renameatx_np(2) with
// RENAME_EXCL on macOS and renameat2(2) with RENAME_NOREPLACE on Linux. Some
// file systems don't implement that flag, among them exFAT on macOS and,
// probably, NFS on Linux. There the call looks at newName and renames only if
// it is absent.
//
// That fallback leaves a window between the look and the rename. A directory
// rename replaces only an empty directory, and it fails with ENOTEMPTY, which
// reads as an exists error, for any other. A file rename replaces something
// only if another process creates newName in that instant.
func RenameNoReplace(dir *os.File, oldName, newName string) error {
	return renameNoReplace(dir, oldName, newName, renameExcl)
}

// renameNoReplace is RenameNoReplace with the rename that can't replace given,
// so that a test can make it fail as unsupported.
func renameNoReplace(dir *os.File, oldName, newName string, exclusive renameFunc) error {
	err := withFD(dir, func(dirFD int) error {
		err := exclusive(dirFD, oldName, newName)
		if !isUnsupportedRename(err) {
			return err
		}

		return renameIfAbsent(dirFD, oldName, newName)
	})
	if err != nil {
		return fmt.Errorf("reflink: rename %q to %q: %w", oldName, newName, err)
	}

	return nil
}

// renameFunc renames oldName to newName inside the directory dirFD.
type renameFunc func(dirFD int, oldName, newName string) error

// renameIfAbsent is a rename that replaces nothing, unless another process
// creates newName meanwhile. It fails with EEXIST when newName exists, a
// symlink included.
func renameIfAbsent(dirFD int, oldName, newName string) error {
	var info unix.Stat_t

	err := unix.Fstatat(dirFD, newName, &info, unix.AT_SYMLINK_NOFOLLOW)

	switch {
	case err == nil:
		return unix.EEXIST
	case !errors.Is(err, unix.ENOENT):
		return fmt.Errorf("fstatat %q: %w", newName, err)
	}

	err = unix.Renameat(dirFD, oldName, dirFD, newName)
	if err != nil {
		return fmt.Errorf("renameat %q: %w", oldName, err)
	}

	return nil
}

// isUnsupportedRename matches what a rename that can't replace returns where it
// isn't available: ENOTSUP, which macOS gives for exFAT, its alias EOPNOTSUPP,
// EINVAL, which the kernel gives for a flag the file system doesn't know, and
// ENOSYS, from a kernel before 3.15, which lacks renameat2(2), and from a
// seccomp filter that blocks it.
func isUnsupportedRename(err error) bool {
	return errors.Is(err, unix.ENOTSUP) ||
		errors.Is(err, unix.EOPNOTSUPP) ||
		errors.Is(err, unix.EINVAL) ||
		errors.Is(err, unix.ENOSYS)
}
