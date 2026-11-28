//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"os"
	"strings"

	"golang.org/x/sys/unix" //nolint:depguard // x/sys is a declared dependency; it makes and opens directories relative to a directory.
)

// makeDirsAt creates the directory of every batch below the open directory
// rootFD, through no symlink.
func makeDirsAt(ctx context.Context, rootFD int, batches []batch) error {
	cur := dirCursor{root: rootFD, parts: nil, dirs: nil}
	defer cur.close()

	return createDirs(ctx, batches, cur.mkdirAll)
}

// dirCursor creates directories below the root descriptor root, one component
// at a time: it makes each missing component with mkdirat(2) in its parent, and
// opens it with O_NOFOLLOW, so a symlink at any component fails the open, with
// ELOOP on Linux and ENOTDIR on macOS, instead of leading out of the root. It
// keeps the components of the last path open, so that the next path, which for
// sorted paths mostly starts the same way, resumes from the longest common
// prefix.
type dirCursor struct {
	root  int
	parts []string // the components of the last path
	dirs  []int    // dirs[i] is the open descriptor of parts[:i+1]
}

// mkdirAll creates rel, a slash-separated path below the root, and the parents
// it lacks. An existing directory is left as it is.
func (c *dirCursor) mkdirAll(rel string) error {
	var want []string
	if rel != "." {
		want = strings.Split(rel, "/")
	}

	keep := 0
	for keep < min(len(c.parts), len(want)) && c.parts[keep] == want[keep] {
		keep++
	}

	c.truncate(keep)

	// end is where the component that the loop is at ends in rel, so that
	// rel[:end] is the path an error names, as os.Root.MkdirAll names it.
	end := -1
	for _, name := range want[:keep] {
		end += len(name) + 1
	}

	for _, name := range want[keep:] {
		end += len(name) + 1

		parent := c.root
		if last := len(c.dirs); last > 0 {
			parent = c.dirs[last-1]
		}

		dirFD, err := mkdirOpen(parent, name, rel[:end])
		if err != nil {
			return err
		}

		c.parts = append(c.parts, name)
		c.dirs = append(c.dirs, dirFD)
	}

	return nil
}

// mkdirOpen creates the directory name in the directory parent, unless it exists,
// and opens it. It fails with ENOTDIR if name is a file, and with ELOOP or
// ENOTDIR, as the OS reports it, if name is a symlink. An error names path, the
// path of name below the root.
func mkdirOpen(parent int, name, path string) (int, error) {
	// ".." would climb out of the root through a descriptor that O_NOFOLLOW
	// doesn't stop.
	if name == "" || name == "." || name == ".." {
		return -1, &os.PathError{Op: "mkdirat", Path: path, Err: unix.EINVAL}
	}

	err := unix.Mkdirat(parent, name, uint32(permDir))
	if err != nil && !errors.Is(err, unix.EEXIST) {
		return -1, &os.PathError{Op: "mkdirat", Path: path, Err: err}
	}

	const flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC

	dirFD, err := unix.Openat(parent, name, flags, 0)
	if err != nil {
		return -1, &os.PathError{Op: "openat", Path: path, Err: err}
	}

	return dirFD, nil
}

// truncate closes the directories below the first keep components.
func (c *dirCursor) truncate(keep int) {
	for _, dirFD := range c.dirs[keep:] {
		_ = unix.Close(dirFD)
	}

	c.parts = c.parts[:keep]
	c.dirs = c.dirs[:keep]
}

func (c *dirCursor) close() {
	c.truncate(0)
}
