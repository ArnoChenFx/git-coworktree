//go:build darwin || linux

package reflink

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"golang.org/x/sys/unix" //nolint:depguard // the only dependency for the descriptor-relative syscalls; the default depguard list denies every non-stdlib import
)

const (
	// permBits are the bits of a mode that a tree keeps from its source. Setuid,
	// setgid and sticky bits are dropped, as cp does without -p.
	permBits = 0o777

	// scratchDirMode lets the walk write into a directory whose source mode
	// forbids it. The source mode is applied once the directory is full.
	scratchDirMode = 0o700

	// scratchFileMode is the mode a copied file has until its data is written.
	scratchFileMode = 0o600

	// maxLinkTarget bounds the target of a symlink that the walk reads.
	maxLinkTarget = 1 << 16
)

// CopyTree copies the entry srcParent/srcName to dstParent/dstName: the data of
// regular files, directories and symlinks, with their permission bits and
// timestamps.
//
// It copies the extended attributes of regular files and directories, never
// those of symlinks. On Linux it copies the "user." ones, and skips the other
// namespaces. On macOS it copies all of them, but only into an APFS or HFS+
// volume: another volume, such as FAT, exFAT or SMB, would store each one as an
// AppleDouble "._" file next to the file it belongs to, so it gets none. A
// destination that refuses them, or an attribute that it refuses as not
// permitted, is left out without an error.
//
// Every name is looked up with O_NOFOLLOW, so a symlink is recreated and never
// followed, and nothing existing is overwritten: the destination must not
// exist. On error, a partial tree can remain at dstName, and the caller removes
// it. A source that is neither a regular file, a directory nor a symlink fails
// with [ErrSpecialFile].
func CopyTree(srcParent, dstParent *os.File, srcName, dstName string) (Report, error) {
	return walkTree(srcParent, dstParent, srcName, dstName, nil)
}

// walkTree writes the tree, cloning each regular file with cloneData when it
// isn't nil and copying its data otherwise.
func walkTree(
	srcParent, dstParent *os.File, srcName, dstName string, cloneData func(dst, src int) error,
) (Report, error) {
	err := checkName(srcName)
	if err != nil {
		return emptyReport(), err
	}

	err = checkName(dstName)
	if err != nil {
		return emptyReport(), err
	}

	walk := walker{cloneData: cloneData, report: emptyReport(), xattrs: false}

	err = withFDs(srcParent, dstParent, func(srcFD, dstFD int) error {
		// The destination's file system decides once for the whole tree.
		walk.xattrs = xattrsNative(dstFD)

		return walk.node(srcFD, dstFD, srcName, dstName, srcName)
	})
	if err != nil {
		return walk.report, err
	}

	// The entry itself is the one thing the report names without a "/".
	if slices.Contains(walk.report.Skipped, srcName) {
		return emptyReport(), fmt.Errorf("%w: %q", ErrSpecialFile, srcName)
	}

	return walk.report, nil
}

// walker writes one tree. It holds a directory's descriptors only while it
// writes that directory, so the depth of the tree decides how many it has open.
type walker struct {
	cloneData func(dst, src int) error
	report    Report

	// xattrs says whether to copy extended attributes. It turns false when the
	// destination turns out to take none.
	xattrs bool
}

// copyXattrs gives the copy open as dst the extended attributes of src, which is
// open too, unless the destination takes none.
func (w *walker) copyXattrs(src, dst int, rel string) error {
	if !w.xattrs {
		return nil
	}

	err := copyXattrs(src, dst, keepXattr, rel)
	if errors.Is(err, errXattrsRefused) {
		w.xattrs = false

		return nil
	}

	return err
}

// node writes the entry srcDir/name as dstDir/dstName. rel names it for errors
// and for the report: it is the path from the entry that the caller gave.
func (w *walker) node(srcDir, dstDir int, name, dstName, rel string) error {
	var stat unix.Stat_t

	err := unix.Fstatat(srcDir, name, &stat, unix.AT_SYMLINK_NOFOLLOW)
	if err != nil {
		return fmt.Errorf("reflink: stat %q: %w", rel, err)
	}

	switch stat.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		return w.dir(srcDir, dstDir, &stat, name, dstName, rel)
	case unix.S_IFREG:
		return w.file(srcDir, dstDir, name, dstName, rel)
	case unix.S_IFLNK:
		return w.symlink(srcDir, dstDir, &stat, name, dstName, rel)
	default:
		w.report.Skipped = append(w.report.Skipped, rel)

		return nil
	}
}

func (w *walker) dir(srcDir, dstDir int, stat *unix.Stat_t, name, dstName, rel string) error {
	srcFile, err := openDir(srcDir, name)
	if err != nil {
		return fmt.Errorf("reflink: open %q: %w", rel, err)
	}

	defer func() { _ = srcFile.Close() }()

	err = unix.Mkdirat(dstDir, dstName, scratchDirMode)
	if err != nil {
		return fmt.Errorf("reflink: mkdir %q: %w", rel, err)
	}

	dstFile, err := openDir(dstDir, dstName)
	if err != nil {
		return fmt.Errorf("reflink: open the copy of %q: %w", rel, err)
	}

	defer func() { _ = dstFile.Close() }()

	entries, err := srcFile.ReadDir(-1)
	if err != nil {
		return fmt.Errorf("reflink: list %q: %w", rel, err)
	}

	for _, entry := range entries {
		child := entry.Name()

		err = w.node(int(srcFile.Fd()), int(dstFile.Fd()), child, child, rel+"/"+child)
		if err != nil {
			return err
		}
	}

	// The attributes, the mode and the times wait until the directory is full: a
	// mode without write permission would stop the walk and the attributes, and
	// every entry changes the times.
	err = w.copyXattrs(int(srcFile.Fd()), int(dstFile.Fd()), rel)
	if err != nil {
		return err
	}

	err = chmod(int(dstFile.Fd()), stat, rel)
	if err != nil {
		return err
	}

	return setTimes(dstDir, dstName, stat, rel)
}

func (w *walker) file(srcDir, dstDir int, name, dstName, rel string) error {
	// O_NONBLOCK keeps open(2) from waiting on a FIFO that replaced the file.
	srcFD, err := unix.Openat(srcDir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("reflink: open %q: %w", rel, err)
	}

	src := os.NewFile(uintptr(srcFD), name)

	defer func() { _ = src.Close() }()

	var now unix.Stat_t

	err = unix.Fstat(srcFD, &now)
	if err != nil {
		return fmt.Errorf("reflink: stat %q: %w", rel, err)
	}

	if now.Mode&unix.S_IFMT != unix.S_IFREG {
		w.report.Skipped = append(w.report.Skipped, rel)

		return nil
	}

	err = unix.SetNonblock(srcFD, false)
	if err != nil {
		return fmt.Errorf("reflink: open %q: %w", rel, err)
	}

	const flags = unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL | unix.O_NOFOLLOW | unix.O_CLOEXEC

	dstFD, err := unix.Openat(dstDir, dstName, flags, scratchFileMode)
	if err != nil {
		return fmt.Errorf("reflink: create the copy of %q: %w", rel, err)
	}

	dst := os.NewFile(uintptr(dstFD), dstName)

	// The mode and the times come from the file that was opened, which is the
	// one the data comes from, even if the name was swapped after node's stat.
	err = w.fill(dst, src, &now, rel)

	// A failed close can mean the filesystem lost the data.
	closeErr := dst.Close()
	if err == nil && closeErr != nil {
		err = fmt.Errorf("reflink: close the copy of %q: %w", rel, closeErr)
	}

	if err != nil {
		return err
	}

	// The times wait for the close, which can write data back and touch them.
	return setTimes(dstDir, dstName, &now, rel)
}

// fill gives the new file dst the data, the extended attributes and the mode of
// src, in that order: a mode without write permission would stop the others.
func (w *walker) fill(dst, src *os.File, stat *unix.Stat_t, rel string) error {
	err := w.writeData(dst, src, rel)
	if err != nil {
		return err
	}

	err = w.copyXattrs(int(src.Fd()), int(dst.Fd()), rel)
	if err != nil {
		return err
	}

	return chmod(int(dst.Fd()), stat, rel)
}

// writeData gives dst the data of src.
func (w *walker) writeData(dst, src *os.File, rel string) error {
	if w.cloneData != nil {
		err := w.cloneData(int(dst.Fd()), int(src.Fd()))
		if err != nil {
			return fmt.Errorf("reflink: clone %q: %w", rel, err)
		}

		return nil
	}

	// io.Copy uses copy_file_range(2) between two files where the kernel has it.
	n, err := io.Copy(dst, src)
	w.report.Bytes += n

	if err != nil {
		return fmt.Errorf("reflink: copy %q: %w", rel, err)
	}

	return nil
}

func (w *walker) symlink(srcDir, dstDir int, stat *unix.Stat_t, name, dstName, rel string) error {
	target, err := readLink(srcDir, name)
	if err != nil {
		return fmt.Errorf("reflink: read link %q: %w", rel, err)
	}

	err = unix.Symlinkat(target, dstDir, dstName)
	if err != nil {
		return fmt.Errorf("reflink: symlink %q: %w", rel, err)
	}

	return setTimes(dstDir, dstName, stat, rel)
}

// modeBits widens Stat_t.Mode, whose type differs between platforms.
func modeBits[T ~uint16 | ~uint32](mode T) uint32 {
	return uint32(mode)
}

// chmod gives the copy open as fd the permission bits of its source.
func chmod(fd int, stat *unix.Stat_t, rel string) error {
	err := unix.Fchmod(fd, modeBits(stat.Mode)&permBits)
	if err != nil {
		return fmt.Errorf("reflink: chmod the copy of %q: %w", rel, err)
	}

	return nil
}

// setTimes gives dstDir/dstName the access and modification times of stat. A
// symlink keeps its own times.
func setTimes(dstDir int, dstName string, stat *unix.Stat_t, rel string) error {
	times := []unix.Timespec{stat.Atim, stat.Mtim}

	err := unix.UtimesNanoAt(dstDir, dstName, times, unix.AT_SYMLINK_NOFOLLOW)
	if err != nil {
		return fmt.Errorf("reflink: set the times of the copy of %q: %w", rel, err)
	}

	return nil
}

// openDir opens the directory parent/name without following a symlink at name.
func openDir(parent int, name string) (*os.File, error) {
	const flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC

	fd, err := unix.Openat(parent, name, flags, 0)
	if err != nil {
		return nil, fmt.Errorf("openat: %w", err)
	}

	return os.NewFile(uintptr(fd), name), nil
}

var errLongTarget = errors.New("symlink target is too long")

// readLink returns the target of the symlink dir/name.
func readLink(dir int, name string) (string, error) {
	for size := 256; size <= maxLinkTarget; size *= 2 {
		buf := make([]byte, size)

		length, err := unix.Readlinkat(dir, name, buf)
		if err != nil {
			return "", fmt.Errorf("readlinkat: %w", err)
		}

		if length < size {
			return string(buf[:length]), nil
		}
	}

	return "", errLongTarget
}
