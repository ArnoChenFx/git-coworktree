package reflink

import (
	"golang.org/x/sys/unix" //nolint:depguard // the only dependency for the descriptor-relative syscalls; the default depguard list denies every non-stdlib import
)

// errNoAttr is what reading an attribute that doesn't exist returns.
var errNoAttr = unix.ENOATTR

// keepXattr accepts every attribute.
func keepXattr(string) bool {
	return true
}

// xattrsNative reports whether to copy attributes into the directory dirFD:
// only on a volume that stores them itself. A volume without that, such as FAT,
// exFAT and SMB, gets them as "._" AppleDouble files next to the files, which
// git sees as untracked. When the type can't be read, nothing is copied.
func xattrsNative(dirFD int) bool {
	var stat unix.Statfs_t

	err := unix.Fstatfs(dirFD, &stat)

	return err == nil && nativeXattrFS(unix.ByteSliceToString(stat.Fstypename[:]))
}

// nativeXattrFS reports whether the file system type that statfs names stores
// extended attributes itself.
func nativeXattrFS(fstype string) bool {
	return fstype == "apfs" || fstype == "hfs"
}
