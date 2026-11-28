// Package reflink clones files and directories with the platform's
// copy-on-write primitive.
//
// The API takes open directory handles and a single name rather than paths.
// The caller opens each directory once, so that no symlink leads out of the
// worktree, and every clone is one syscall on a name that can't leave that
// directory.
//
// A clone never degrades to a copy. When the filesystem can't share blocks,
// the call fails and [IsUnsupported] reports whether that is the reason. A
// caller that wants a copy asks for it with [CopyTree].
//
// [CloneTree] and [CopyTree] place a whole entry, which can be a directory
// tree, under a name the caller chooses. [RenameNoReplace] then moves it to
// its real name without replacing anything, so an interrupted run never leaves
// a partial entry under that name.
package reflink

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
)

var (
	errUnsupported = errors.New("reflink: no clone primitive on this platform")
	errInvalidName = errors.New("reflink: name must be a single path component")
)

// IsUnsupported reports whether err means the filesystem or platform can't
// clone here, as opposed to a failure of one particular file. The first such
// error from a probe means the caller should stop seeding. It sees through
// wrapped and joined errors.
func IsUnsupported(err error) bool {
	return errors.Is(err, errUnsupported) || isUnsupportedErrno(err)
}

// IsNoSpace reports whether err means the filesystem or the user's quota is
// full. It sees through wrapped and joined errors.
func IsNoSpace(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}

// ErrSpecialFile reports that the entry given to [CloneTree] or [CopyTree] is
// neither a regular file, a directory nor a symlink, so nothing was written.
var ErrSpecialFile = errors.New("reflink: not a regular file, directory or symlink")

// Report is what [CloneTree] or [CopyTree] did besides writing the tree.
type Report struct {
	// Bytes is the number of data bytes that [CopyTree] wrote. A clone shares
	// blocks and counts none.
	Bytes int64

	// Skipped lists the entries that were left out because they are neither
	// regular files, directories nor symlinks, such as sockets and devices. Each
	// path is slash-separated and starts with the name of the entry that was
	// given. On macOS, [CloneTree] clones such entries along with their
	// directory, so it skips none.
	Skipped []string
}

// emptyReport is what a tree operation reports when it wrote nothing.
func emptyReport() Report { return Report{Bytes: 0, Skipped: nil} }

// checkName rejects anything but one plain directory entry name. NUL is
// rejected too: the syscall wrappers turn it into EINVAL, which
// [IsUnsupported] would misread as "this filesystem can't clone".
func checkName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return fmt.Errorf("%w: %q", errInvalidName, name)
	}

	return nil
}

// withFD is withFDs for one file.
func withFD(file *os.File, body func(fd int) error) error {
	raw, err := file.SyscallConn()
	if err != nil {
		return fmt.Errorf("fds: %w", err)
	}

	var bodyErr error

	err = raw.Control(func(fd uintptr) { bodyErr = body(int(fd)) })
	if err != nil {
		return fmt.Errorf("fds: %w", err)
	}

	return bodyErr
}

// withFDs calls body with the descriptors of src and dst. [os.File.SyscallConn]
// keeps both open for the duration of body, so a concurrent Close or a garbage
// collection of the *os.File can't invalidate them mid-call.
func withFDs(src, dst *os.File, body func(src, dst int) error) error {
	rawSrc, err := src.SyscallConn()
	if err != nil {
		return fmt.Errorf("fds: %w", err)
	}

	rawDst, err := dst.SyscallConn()
	if err != nil {
		return fmt.Errorf("fds: %w", err)
	}

	var bodyErr error

	err = rawSrc.Control(func(srcFD uintptr) {
		ctlErr := rawDst.Control(func(dstFD uintptr) {
			bodyErr = body(int(srcFD), int(dstFD))
		})
		if ctlErr != nil {
			bodyErr = fmt.Errorf("fds: %w", ctlErr)
		}
	})
	if err != nil {
		return fmt.Errorf("fds: %w", err)
	}

	return bodyErr
}
