// Command git-coworktree is a disk-saving drop-in for git worktree. Run it as
// "git coworktree <subcommand>".
package main

import (
	"errors"
	"fmt"
	"os"
)

// The subcommands of "git worktree" that this program treats specially, and the
// command itself.
const (
	cmdWorktree = "worktree"
	subAdd      = "add"
	subInclude  = "include"
)

func main() {
	os.Exit(run(os.Args[1:], readUmask()))
}

// run returns the process exit status. On Unix a successful passthrough never
// returns, because it replaces the process.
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
