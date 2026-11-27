// Command git-coworktree is a disk-saving drop-in for git worktree. Run it as
// "git coworktree <subcommand>".
package main

import (
	"fmt"
	"os"
	"syscall"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

// run returns the process exit status. It returns only when git could not be
// started: a successful passthrough replaces the process.
func run(args []string) int {
	g, err := newGit(os.Getenv("GIT_EXEC_PATH"))
	if err == nil {
		err = execWorktree(g, args)
	}

	fmt.Fprintln(os.Stderr, "git-coworktree:", err)

	return 1
}

// execWorktree replaces this process with "git worktree <args>", so exit
// status, signals and the terminal behave exactly as with native git.
func execWorktree(g git, args []string) error {
	argv := append([]string{"git", "worktree"}, args...)

	err := syscall.Exec(g.bin, argv, os.Environ()) //nolint:gosec // g.bin is the git binary resolved by newGit.

	return fmt.Errorf("exec %s: %w", g.bin, err)
}
