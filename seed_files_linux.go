//go:build linux

package main

import (
	"context"
	"fmt"
	"os"

	"golang.org/x/sys/unix" //nolint:depguard // x/sys is a declared dependency; it makes the openat2(2) call.
)

// openat2Func is the signature of [unix.Openat2]. Tests replace it to stand in
// for a kernel without the call.
type openat2Func func(dirfd int, path string, how *unix.OpenHow) (int, error)

// beneathOpener is a dirOpener that opens a directory with one openat2(2) call
// from the root's descriptor. RESOLVE_BENEATH makes the kernel refuse a path that
// leaves the root, and RESOLVE_NO_SYMLINKS one with a symlink at any component,
// the last one included. So a directory that was opened is the one with that
// name below the root, and a swap can't come between the check and the open.
type beneathOpener struct {
	file    *os.File
	fd      int
	openat2 openat2Func
	how     unix.OpenHow
}

// newOpener opens the worktree whose root is dir. It uses openat2(2) if the
// kernel allows the call, and [os.Root] otherwise.
func newOpener(dir string) (dirOpener, error) { //nolint:ireturn // The opener varies.
	return newOpenerWith(dir, unix.Openat2)
}

// newOpenerWith is newOpener with the call that opens a directory. It tries the
// call once, on the root itself, and keeps the answer for the opener: a kernel
// before 5.6 fails it with ENOSYS, and a seccomp filter that doesn't know the
// call, as in older container runtimes, with EPERM or ENOSYS. Any other failure
// also ends in the fallback, which then reports what is wrong with the root.
func newOpenerWith(dir string, openat2 openat2Func) (dirOpener, error) { //nolint:ireturn // The opener varies.
	file, err := os.Open(dir) //nolint:gosec // The worktree's root, from git.
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", dir, err)
	}

	opener := &beneathOpener{
		file: file, fd: int(file.Fd()), openat2: openat2,
		how: unix.OpenHow{
			Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
			Mode:    0,
			Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS,
		},
	}

	probe, err := opener.openDir(".")
	if err != nil {
		_ = file.Close()

		return newRootOpener(dir)
	}

	_ = probe.Close()

	return opener, nil
}

// openDir opens the directory rel. It fails with ELOOP for a symlink anywhere
// in rel, EXDEV for a path that leaves the root, ENOTDIR for a file, and ENOENT
// if there is nothing.
func (o *beneathOpener) openDir(rel string) (*os.File, error) {
	fd, err := o.openat2(o.fd, rel, &o.how)
	if err != nil {
		return nil, &os.PathError{Op: "openat2", Path: rel, Err: err}
	}

	return os.NewFile(uintptr(fd), rel), nil
}

func (o *beneathOpener) makeDirs(ctx context.Context, batches []batch) error {
	return makeDirsAt(ctx, o.fd, batches)
}

func (o *beneathOpener) close() {
	_ = o.file.Close()
}
