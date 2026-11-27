//go:build darwin || linux

package reflink

import (
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sys/unix" //nolint:depguard // the only dependency for the descriptor-relative syscalls; the default depguard list denies every non-stdlib import
)

// errXattrsRefused means the destination file system doesn't take extended
// attributes, so the walk stops trying to set them.
var errXattrsRefused = errors.New("reflink: the destination takes no extended attributes")

// copyXattrs copies the extended attributes of the open file or directory src
// that keep accepts to dst, which is open too. The names that keep rejects
// belong to namespaces that need privileges or mean something else.
//
// It returns [errXattrsRefused] when dst's file system takes none. An
// attribute that dst can't take is left out, one at a time, so that the file
// keeps the others, and so is one that vanishes from src meanwhile. See
// [isSkippedXattr] for what can't be taken. Every other error fails the copy.
func copyXattrs(src, dst int, keep func(name string) bool, rel string) error {
	names, err := listXattrs(src)
	if isUnsupportedXattr(err) {
		// The source file system has none.
		return nil
	}

	if err != nil {
		return fmt.Errorf("reflink: list the attributes of %q: %w", rel, err)
	}

	for _, name := range names {
		if !keep(name) {
			continue
		}

		value, err := getXattr(src, name)
		if errors.Is(err, errNoAttr) {
			continue
		}

		if err != nil {
			return fmt.Errorf("reflink: read the attribute %s of %q: %w", name, rel, err)
		}

		err = unix.Fsetxattr(dst, name, value, 0)

		switch {
		case err == nil, isSkippedXattr(err):
		case isUnsupportedXattr(err):
			return errXattrsRefused
		default:
			return fmt.Errorf("reflink: set the attribute %s of the copy of %q: %w", name, rel, err)
		}
	}

	return nil
}

// isSkippedXattr reports whether err says that the destination can't take this
// one attribute, though it takes others. Like "cp -a", the copy leaves the
// attribute out then, since a file with the data and the other attributes is
// worth more than none of them.
//
// EPERM means the file or the attribute isn't one to set. E2BIG and ERANGE mean
// that the value or the name exceeds a limit of the file system, which
// setxattr(2) lists on Linux and macOS. ENOSPC and EDQUOT mean that there is no
// room for it. ext4 without ea_inode keeps the attributes of an inode in one
// block, so a value that another file system took can fail there with ENOSPC
// or E2BIG.
//
// A full volume is no limit of the attribute, but only the attribute is skipped
// then. The copy writes the data of a file before its attributes, and gives a
// directory its attributes after its children, so a failure to set an attribute
// leaves the data and the entries already in place, and nothing later need fail
// for that entry. A write of data or a creation of an entry that runs out of
// space fails the copy. Any other error, such as EIO, fails the copy.
func isSkippedXattr(err error) bool {
	return errors.Is(err, unix.EPERM) || errors.Is(err, unix.E2BIG) || errors.Is(err, unix.ERANGE) ||
		errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT)
}

// isUnsupportedXattr reports whether err says that the file system has no
// extended attributes.
func isUnsupportedXattr(err error) bool {
	return errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP)
}

// listXattrs returns the names of the attributes of the open file descriptor.
func listXattrs(descriptor int) ([]string, error) {
	list, err := readSized("flistxattr", func(buf []byte) (int, error) { return unix.Flistxattr(descriptor, buf) })
	if err != nil {
		return nil, err
	}

	return strings.FieldsFunc(string(list), func(r rune) bool { return r == 0 }), nil
}

// getXattr returns the value of the attribute name of the open file descriptor.
func getXattr(descriptor int, name string) ([]byte, error) {
	return readSized("fgetxattr", func(buf []byte) (int, error) { return unix.Fgetxattr(descriptor, name, buf) })
}

// readSized returns the data that read writes into its buffer. A call with an
// empty buffer returns the size of the data without writing it.
//
// The data can grow between the size query and the read. A buffer too small for
// it fails with ERANGE, but an empty one, as the query was when nothing was
// there, returns the new size instead of failing. Both cases ask again.
func readSized(call string, read func(buf []byte) (int, error)) ([]byte, error) {
	for {
		size, err := read(nil)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", call, err)
		}

		buf := make([]byte, size)

		size, err = read(buf)
		if errors.Is(err, unix.ERANGE) || err == nil && size > len(buf) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("%s: %w", call, err)
		}

		return buf[:size], nil
	}
}
