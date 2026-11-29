//go:build !windows

package main

import (
	"errors"
	"flag"
	"os"
	"testing"
	"time"

	"go.dw1.io/git-coworktree/internal/reflink" //nolint:depguard // the module's own clone primitive; depguard's default list denies every non-stdlib import.
)

// seedHelperEnv makes TestSeedHelper do its work. Its value is the path of the
// clone log. removeMarkerEnv names the file that marks the start of the removal
// of the worktree, which then takes slowRemoveDelay.
const (
	seedHelperEnv   = "GIT_COWORKTREE_TEST_SEED_HELPER"
	removeMarkerEnv = "GIT_COWORKTREE_TEST_REMOVE_MARKER"
)

// slowRemoveDelay is how long the removal of a worktree takes in the helper
// before it starts, so that a signal reliably arrives during it.
const slowRemoveDelay = 1500 * time.Millisecond

// slowCloneDelay is how long each clone of the helper takes, so that a signal
// reliably arrives while workers are in the middle of a clone.
const slowCloneDelay = 1500 * time.Millisecond

// TestSeedHelper is not a test of its own. TestAddSignalsDuringSeeding runs
// this test binary with seedHelperEnv set, so that "git coworktree add" runs in
// the process with a clone function that is slow and logs its calls; a test
// can signal such a process mid-seed. Without the variable the test is skipped.
//
// The arguments follow "--" on the command line, starting with "add". The signal ends the
// process inside create, so create returning is a failure.
func TestSeedHelper(t *testing.T) {
	t.Parallel()

	logPath := os.Getenv(seedHelperEnv)
	if logPath == "" {
		t.Skip("runs only as the child process of TestAddSignalsDuringSeeding")
	}

	runner, err := newGit("")
	if err != nil {
		t.Fatal(err)
	}

	args := flag.Args()
	if len(args) == 0 || args[0] != subAdd {
		t.Fatalf("arguments %q don't start with %q", args, subAdd)
	}

	opts, ok := parseAdd(args[1:])
	if !ok {
		t.Fatalf("parseAdd rejected %q", args[1:])
	}

	opts.clone = slowClone(logPath)
	opts.remove = slowRemove(os.Getenv(removeMarkerEnv))

	err = opts.create(runner, readUmask())

	// A failed checkout ends the command with git's status, as main does.
	if exit, isExit := errors.AsType[*exitError](err); isExit {
		os.Exit(exit.code)
	}

	t.Fatalf("create returned (%v) instead of dying from a signal or git's failure", err)
}

// slowRemove returns a removal that creates the file marker, waits, and removes
// the worktree.
func slowRemove(marker string) removeFunc {
	return func(runner git, path string, throughLink bool) {
		err := os.WriteFile(marker, nil, 0o600) //nolint:gosec // The test names its own marker file.
		if err != nil {
			return
		}

		time.Sleep(slowRemoveDelay)
		removeWorktree(runner, path, throughLink)
	}
}

// slowClone returns a clone function that logs "start <name>", waits, clones,
// and logs "done <name>".
func slowClone(logPath string) cloneFunc {
	logLine := func(line string) {
		//nolint:gosec // The test's own log file.
		file, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			return
		}

		// One write per line keeps lines from different workers apart.
		_, _ = file.WriteString(line + "\n")
		_ = file.Close()
	}

	return func(src, dstDir *os.File, name string, perm os.FileMode) error {
		logLine("start " + name)
		time.Sleep(slowCloneDelay)

		err := reflink.CloneFile(src, dstDir, name, perm)

		logLine("done " + name)

		return err //nolint:wrapcheck // The caller classifies the error from the primitive itself.
	}
}
