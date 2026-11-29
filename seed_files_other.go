//go:build !linux && !darwin && !windows

package main

// newOpener opens the worktree whose root is dir through [os.Root]: only Linux
// and macOS have a call that opens a path below a directory in one step.
func newOpener(dir string) (dirOpener, error) { //nolint:ireturn // The opener varies.
	return newRootOpener(dir)
}
