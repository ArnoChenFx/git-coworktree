//go:build !windows

package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.dw1.io/git-coworktree/internal/reflink" //nolint:depguard // the module's own clone primitive; depguard's default list denies every non-stdlib import.
)

const (
	// includeHelperEnv makes TestIncludeHelper do its work. Its value is the path
	// of the log that a stalled clone writes.
	includeHelperEnv = "GIT_COWORKTREE_TEST_INCLUDE_HELPER"

	// includeModeEnv is what the helper does: "unsupported" fails every clone the
	// way a filesystem without clones does, and "stall:<name>" writes the entry
	// <name> under its temporary name, cloned or, where the file system can't
	// clone, copied, and then waits.
	includeModeEnv = "GIT_COWORKTREE_TEST_INCLUDE_MODE"

	// stallDelay is how long a stalled write waits. A test signals the helper long
	// before.
	stallDelay = time.Minute

	stallPrefix = "stall:"
	modeNoClone = "unsupported"
)

// TestIncludeHelper is not a test of its own. TestMain runs this test binary
// with includeHelperEnv set, so that "git coworktree include" runs in the process
// with write functions that a test controls. The arguments follow "--" on the
// command line, starting with "include". Without the variable the test is
// skipped.
func TestIncludeHelper(t *testing.T) {
	t.Parallel()

	logPath := os.Getenv(includeHelperEnv)
	if logPath == "" {
		t.Skip("runs only as the child process of the include tests")
	}

	runner, err := newGit("")
	if err != nil {
		t.Fatal(err)
	}

	args := flag.Args()
	if len(args) == 0 || args[0] != subInclude {
		t.Fatalf("arguments %q don't start with %q", args, subInclude)
	}

	err = runHelper(runner, args[1:], os.Getenv(includeModeEnv), logPath)
	if err != nil {
		t.Fatal(err)
	}
}

// runHelper runs "include" with the arguments args, as mode says.
func runHelper(runner git, args []string, mode, logPath string) error {
	if mode == modeNoClone {
		return runInclude(runner, args, noClone)
	}

	stalled, ok := strings.CutPrefix(mode, stallPrefix)
	if !ok {
		panic("unknown mode " + mode)
	}

	if len(args) != 1 {
		return errIncludeUsage
	}

	inc, err := includerFor(runner, args[0])
	if err != nil {
		return err
	}

	// Whichever of the two writes the entry, the helper waits after it.
	inc.clone = stallAfter(reflink.CloneTree, stalled, logPath)
	inc.copyTree = stallAfter(reflink.CopyTree, stalled, logPath)

	return inc.apply(context.Background())
}

// noClone fails the way a clone does on a file system that can't clone.
func noClone(_, _ *os.File, _, _ string) (reflink.Report, error) {
	return reflink.Report{}, fmt.Errorf("test: %w", syscall.EXDEV)
}

// stallAfter returns write, except that it waits after it has written the entry
// stalled.
func stallAfter(write treeFunc, stalled, logPath string) treeFunc {
	return func(srcParent, dstParent *os.File, srcName, dstName string) (reflink.Report, error) {
		report, err := write(srcParent, dstParent, srcName, dstName)
		if err != nil || srcName != stalled {
			return report, err
		}

		// The entry is complete under its temporary name and not yet renamed.
		//nolint:gosec // The test's own log file.
		err = os.WriteFile(logPath, []byte("written "+srcName+"\n"), 0o600)
		if err != nil {
			return report, fmt.Errorf("test: %w", err)
		}

		time.Sleep(stallDelay)

		return report, nil
	}
}
