package reflink

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix" //nolint:depguard // the only dependency for clone syscalls; the default depguard list denies every non-stdlib import
)

// Supported reports whether this build has a clone primitive. When it is
// false, every clone fails with an error that [IsUnsupported] recognizes.
const Supported = true

// CloneFile creates name in dstDir and clones the open file src into it with
// the FICLONE ioctl. It never falls back to copy_file_range(2) or a read and
// write loop, which would copy the data when the filesystem can't share it.
//
// The file is created exclusively, so the call fails with EEXIST and leaves
// an existing file alone. perm is the mode git would give the file, 0666 or
// 0777; the kernel applies the process umask, as it does for git. If the
// clone fails, the new file is removed.
//
// The clone gets src's modification time, as clonefile(2) gives one on macOS.
// FICLONE alone stamps the new file with the current time, so tracked sources
// look newer than the build output cloned beside them, and an index that
// records the clone's stat treats it as racy for the next second. The access
// time is left alone. A failure to set the time fails the call like a failed
// ioctl, so no clone keeps a wrong time.
func CloneFile(src, dstDir *os.File, name string, perm os.FileMode) error {
	err := checkName(name)
	if err != nil {
		return err
	}

	return withFDs(src, dstDir, func(srcFD, dirFD int) error {
		return cloneFile(srcFD, dirFD, name, perm)
	})
}

func cloneFile(srcFD, dirFD int, name string, perm os.FileMode) error {
	const flags = unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL | unix.O_NOFOLLOW | unix.O_CLOEXEC

	dstFD, err := unix.Openat(dirFD, name, flags, uint32(perm.Perm()))
	if err != nil {
		return fmt.Errorf("reflink: openat %q: %w", name, err)
	}

	err = unix.IoctlFileClone(dstFD, srcFD)
	if err != nil {
		err = fmt.Errorf("reflink: ficlone %q: %w", name, err)
	} else {
		err = copyMtime(dstFD, srcFD, name)
	}

	// A failed close can mean the filesystem lost the clone, so it fails the
	// call just like a failed ioctl.
	closeErr := unix.Close(dstFD)
	if closeErr != nil {
		err = errors.Join(err, fmt.Errorf("reflink: close %q: %w", name, closeErr))
	}

	if err == nil {
		return nil
	}

	// This call made the file: O_EXCL created it above, so removing it can't hit
	// a file that existed before the call.
	unlinkErr := unix.Unlinkat(dirFD, name, 0)
	if unlinkErr != nil {
		err = errors.Join(err, fmt.Errorf("reflink: unlinkat %q: %w", name, unlinkErr))
	}

	return err
}

// copyMtime gives the file open as dstFD the modification time of srcFD, to the
// nanosecond, and leaves its access time alone: git's index and build tools
// compare modification times, not access times. It reads the source after the
// clone, so a source that changes in between gives the clone a time that is
// newer than its data, never older.
func copyMtime(dstFD, srcFD int, name string) error {
	var stat unix.Stat_t

	err := unix.Fstat(srcFD, &stat)
	if err != nil {
		return fmt.Errorf("reflink: fstat the source of %q: %w", name, err)
	}

	times := [2]unix.Timespec{{Sec: 0, Nsec: unix.UTIME_OMIT}, stat.Mtim}

	// x/sys has no futimens: utimensat(2) with a null path acts on the descriptor.
	//nolint:gosec // the array lives through the call.
	_, _, errno := unix.Syscall6(unix.SYS_UTIMENSAT, uintptr(dstFD), 0, uintptr(unsafe.Pointer(&times)), 0, 0, 0)
	if errno != 0 {
		return fmt.Errorf("reflink: futimens %q: %w", name, errno)
	}

	return nil
}

// CloneDir always fails on Linux, which has no directory clone. The caller
// clones files one by one.
func CloneDir(_, _ *os.File, name string) error {
	err := checkName(name)
	if err != nil {
		return err
	}

	return errUnsupported
}

// CloneTree writes the entry srcParent/srcName to dstParent/dstName, which
// must not exist. Linux has no clone of a whole tree, so it walks the entry:
// directories get the source's permission bits, regular files are cloned with
// FICLONE, and symlinks are recreated with the same target, never followed.
// Times are preserved, and so are the "user." extended attributes of regular
// files and directories, as [CopyTree] describes. Sockets, FIFOs and devices
// below the entry are skipped and reported. It never copies data: on a
// filesystem without reflinks it fails with an error that [IsUnsupported]
// recognizes, and the caller removes the partial tree.
func CloneTree(srcParent, dstParent *os.File, srcName, dstName string) (Report, error) {
	return walkTree(srcParent, dstParent, srcName, dstName, unix.IoctlFileClone)
}

// renameExcl is a renameFunc that uses renameat2(2) with RENAME_NOREPLACE.
func renameExcl(dirFD int, oldName, newName string) error {
	err := unix.Renameat2(dirFD, oldName, dirFD, newName, unix.RENAME_NOREPLACE)
	if err != nil {
		return fmt.Errorf("renameat2: %w", err)
	}

	return nil
}

// isUnsupportedErrno matches what FICLONE returns on a filesystem without
// reflink support (EOPNOTSUPP, as on ext4 and tmpfs), on one that doesn't
// implement the ioctl at all (ENOTTY), across mounts (EXDEV), and for
// descriptors the filesystem rejects (EINVAL, EBADF).
func isUnsupportedErrno(err error) bool {
	return errors.Is(err, unix.EOPNOTSUPP) ||
		errors.Is(err, unix.EXDEV) ||
		errors.Is(err, unix.EINVAL) ||
		errors.Is(err, unix.EBADF) ||
		errors.Is(err, unix.ENOTTY)
}
