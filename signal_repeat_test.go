//go:build !windows

package main_test

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// hookStarted is the file, in the sandbox root, that the blocking hook creates
// when it starts.
const hookStarted = "hook-started"

// repeatPause is how long git-coworktree must keep waiting for git after a
// signal, in the test below.
const repeatPause = time.Second

// hangingHook returns a reference-transaction hook that creates marker and
// blocks on its first run, and exits 0 on every later run, so that the commands
// after the one it blocks go through. Its output goes nowhere, so that the
// process that waits for it doesn't wait for the sleep.
func hangingHook(marker string) string {
	return fmt.Sprintf(`#!/bin/sh
[ -e '%[1]s' ] && exit 0
: > '%[1]s'
exec sleep 60 >/dev/null 2>&1 </dev/null
`, marker)
}

// setupHungHook adds to setupBasic a worktree "keep" with a file that is not
// committed, and a hook that blocks the first update of a ref after that. Git
// runs the hook twice, "prepared" and "committed", for the HEAD that
// "worktree add --detach" writes, and twice more for a branch that -b creates.
// The first run is inside "worktree add", after git has made the directories
// that its signal handler removes, so the form without -b gets to the same
// place with fewer updates.
func setupHungHook(t *testing.T, sbx *sandbox) {
	t.Helper()

	setupBasic(t, sbx)
	sbx.git(t, repoDir, "worktree", "add", "-q", "../keep")
	sbx.write(t, "keep/precious.txt", "not committed\n", perm644)
	installHook(t, sbx, "repo/.git/hooks/reference-transaction", hangingHook(sbx.path(hookStarted)))
}

// TestAddRepeatedSignalReachesTheAdd signals git-coworktree alone while the git
// that creates the worktree hangs in a hook. The first SIGTERM waits for that
// git, so that its exit status says whether it made the worktree. A second one
// is for a git that doesn't return: it reaches that git, which removes what it
// made and dies by it. Native git gets one SIGTERM at the same point and leaves
// the same state. Neither removes the worktree that was there before, and the
// hook that git abandoned is killed when the test ends.
func TestAddRepeatedSignalReachesTheAdd(t *testing.T) {
	t.Parallel()

	scen := addScenario("hung", setupHungHook, "--detach", "../w")

	compareRuns(t, scen, false, func(t *testing.T, scen scenario, sbx *sandbox, sub string) result {
		t.Helper()

		dir, env, args := scen.invocation(sbx, sub)
		marker := sbx.path(hookStarted)

		var res result

		if sub == subOurs {
			// The binary itself, as the signals go to it and not to the git that
			// starts it.
			argv := append([]string{filepath.Join(os.Getenv(binDirEnv), "git-coworktree")}, scen.args...)
			sigterm := signalAt{marker: marker, sig: syscall.SIGTERM, alone: true}

			res = runPaced(t, dir, env, argv, repeatPause, sigterm, sigterm)
		} else {
			argv := append([]string{"git"}, args...)

			res = runSteps(t, dir, env, argv, signalAt{marker: marker, sig: syscall.SIGTERM, alone: true})
		}

		if res.signal != int(syscall.SIGTERM) {
			t.Errorf("%s ended with code %d, signal %d; want signal %d", sub, res.code, res.signal, syscall.SIGTERM)
		}

		wantOnlyExistingWorktree(t, sbx)

		return res
	})
}

// wantOnlyExistingWorktree checks that "keep" is still registered, with its
// file, and that the add left no worktree "w" and no admin directory for it.
func wantOnlyExistingWorktree(t *testing.T, sbx *sandbox) {
	t.Helper()

	got, err := os.ReadFile(sbx.path("keep/precious.txt"))
	if err != nil || string(got) != "not committed\n" {
		t.Errorf("the file of the existing worktree = %q (%v)", got, err)
	}

	for _, rel := range []string{"w", newAdminDir} {
		_, err = os.Lstat(sbx.path(rel))
		if err == nil {
			t.Errorf("%s exists after the signal", rel)
		}
	}

	if paths := registered(t, sbx); len(paths) != 2 {
		t.Errorf("registered worktrees = %v, want the main one and keep", paths)
	}
}

// TestAddRepeatedSignalAfterGitMadeTheWorktree sends git-coworktree alone a
// SIGTERM after the git that creates the worktree made it, and a second one
// that reaches that git while it waits to exit. That git exits 0 all the same,
// as it does when the signal reaches it only as it exits, before it is reaped.
// os/exec then reports the canceled context and not the exit status, and the
// exit status is what says that this run made the worktree: git-coworktree
// must remove it and end by the signal.
func TestAddRepeatedSignalAfterGitMadeTheWorktree(t *testing.T) {
	t.Parallel()

	scen := addScenario("signalled", setupBasic, "-b", "kept", "../w")
	sbx := newSandbox(t, "A")
	scen.setup(t, sbx)

	// The wrapper waits longer than the pause between the signals, so that the
	// second one finds it waiting, and exits 0 on it.
	wrapperEnv := append(afterAdd(), "COWORKTREE_TEST_TRAP_EXIT=0", "COWORKTREE_TEST_WAIT=10")
	res := scen.signalWrapped(t, sbx, signalTo{sig: syscall.SIGTERM, alone: true, twice: true}, wrapperEnv)

	if res.signal != int(syscall.SIGTERM) {
		t.Errorf("ended with code %d, signal %d; want signal %d", res.code, res.signal, syscall.SIGTERM)
	}

	log, err := os.ReadFile(sbx.path("wrapper.log"))
	if err != nil {
		t.Errorf("the second signal didn't reach the git that added the worktree: %v", err)
	}

	for _, rel := range []string{"w", newAdminDir} {
		_, err = os.Lstat(sbx.path(rel))
		if err == nil {
			t.Errorf("%s exists after the signals (wrapper log %q)", rel, log)
		}
	}

	if got := registered(t, sbx); len(got) != 1 {
		t.Errorf("registered worktrees = %v, want only the main one", got)
	}

	// The branch that -b made stays, as in native git.
	sbx.git(t, repoDir, "rev-parse", "--verify", "refs/heads/kept")
}
