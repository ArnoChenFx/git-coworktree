package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
)

var errIncludeUnsupported = errors.New("include is not supported on Windows")

// readUmask returns 0: Windows has no umask, and nothing here uses one.
func readUmask() os.FileMode {
	return 0
}

// dispatch runs the subcommand named by args[0]. git-coworktree doesn't clone on
// Windows, so every subcommand but "include", which git doesn't have, is git's
// own.
func dispatch(runner git, args []string, _ os.FileMode) error {
	if len(args) > 0 && args[0] == subInclude {
		return errIncludeUnsupported
	}

	return execWorktree(runner, args)
}

// execWorktree runs "git worktree <args>" as a child with this process's
// standard streams and environment, and waits for it. Windows can't replace a
// process, so the exit status goes back through an *exitError.
//
// A Ctrl+C reaches git too, because both processes share the console, and git
// cleans up on it. This process swallows the signal, so that it doesn't exit
// before git has.
func execWorktree(runner git, args []string) error {
	interrupts := make(chan os.Signal, 1)

	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)

	argv := append([]string{cmdWorktree}, args...)

	//nolint:gosec // runner.bin is the git binary resolved by newGit.
	cmd := exec.CommandContext(context.Background(), runner.bin, argv...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	err := cmd.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return &exitError{args: strings.Join(argv, " "), code: exit.ExitCode()}
	}

	if err != nil {
		return fmt.Errorf("run %s: %w", runner.bin, err)
	}

	return nil
}
