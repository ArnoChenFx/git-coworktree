package reflink

import (
	"strings"

	"golang.org/x/sys/unix" //nolint:depguard // the only dependency for the descriptor-relative syscalls; the default depguard list denies every non-stdlib import
)

// errNoAttr is what reading an attribute that doesn't exist returns.
var errNoAttr = unix.ENODATA

// keepXattr accepts the attributes of the "user." namespace. "security.",
// "trusted." and "system." ones need privileges to set or hold access control,
// not data of the file.
func keepXattr(name string) bool {
	return strings.HasPrefix(name, "user.")
}

// xattrsNative reports whether to copy attributes into the directory dirFD. A
// file system that takes none says so on the first attribute that it is given.
func xattrsNative(int) bool {
	return true
}
