// Command git-coworktree is a disk-saving drop-in for git worktree. Run it as
// "git coworktree <subcommand>".
package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// The subcommands of "git worktree" that this program treats specially, and the
// command itself.
const (
	cmdWorktree = "worktree"
	subAdd      = "add"
)

func main() {
	os.Exit(run(os.Args[1:], readUmask()))
}

// readUmask returns the process umask. The only way to read it is to set it,
// which changes it for every thread until it is set back, so main reads it once
// before this program starts any goroutine, and passes the value down.
func readUmask() os.FileMode {
	mask := syscall.Umask(0)
	syscall.Umask(mask)

	return os.FileMode(mask) //nolint:gosec // A umask has at most nine bits.
}

// run returns the process exit status. A successful passthrough never returns,
// because it replaces the process.
func run(args []string, umask os.FileMode) int {
	g, err := newGit(os.Getenv("GIT_EXEC_PATH"))
	if err == nil {
		err = dispatch(g, args, umask)
	}

	if err == nil {
		return 0
	}

	if exit, ok := errors.AsType[*exitError](err); ok {
		return exit.code
	}

	fmt.Fprintln(os.Stderr, "git-coworktree:", err)

	return 1
}

// dispatch runs the subcommand named by args[0]. Every subcommand except "add"
// is git's own.
func dispatch(g git, args []string, umask os.FileMode) error {
	if len(args) > 0 && args[0] == subAdd {
		return runAdd(g, args[1:], umask)
	}

	return execWorktree(g, args)
}

// execWorktree replaces this process with "git worktree <args>", so exit
// status, signals and the terminal behave exactly as with native git.
func execWorktree(g git, args []string) error {
	argv := append([]string{"git", cmdWorktree}, args...)

	err := syscall.Exec(g.bin, argv, os.Environ()) //nolint:gosec // g.bin is the git binary resolved by newGit.

	return fmt.Errorf("exec %s: %w", g.bin, err)
}
