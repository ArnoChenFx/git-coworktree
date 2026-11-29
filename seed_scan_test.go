//go:build !windows

package main_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// failingListingWrapper is a git whose "ls-files" fails, and that runs the real
// git for every other command. %s is the path of the real git.
const failingListingWrapper = `#!/bin/sh
if [ "$1" = ls-files ]; then
	echo "ls-files failed on purpose" >&2
	exit 1
fi
unset GIT_EXEC_PATH
exec "%s" "$@"
`

// setupFailingListing adds to setupBasic a git in "wrapper", for the scenario to
// put first with GIT_EXEC_PATH, that fails the listing of the source's index. The
// failure comes from the git that runs, not from the repository or its
// configuration, so that nothing the checkout leaves behind, such as the status
// of the new worktree, depends on it.
func setupFailingListing(t *testing.T, sbx *sandbox) {
	t.Helper()

	setupBasic(t, sbx)

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}

	sbx.write(t, "wrapper/git", fmt.Sprintf(failingListingWrapper, realGit), perm755)
}

func failingListingEnv(sbx *sandbox) []string {
	return []string{"GIT_EXEC_PATH=" + sbx.path("wrapper")}
}

// TestAddWhenTheSourceListingFails runs "git worktree add" and "git coworktree
// add" where "git ls-files" fails in the source, which coworktree runs while git
// makes the worktree. Seeding then warns once, and git writes every file: the
// new worktree must be what native git makes, and clean. Native git runs no
// ls-files, so the failure shows only in coworktree's warning.
func TestAddWhenTheSourceListingFails(t *testing.T) {
	t.Parallel()

	scen := addScenario("failing listing", setupFailingListing, "../w").
		withEnv(failingListingEnv).warnsOfSeeding()

	compareScenario(t, scen)
}

// listingWrapper is a git that blocks the first "ls-files": it creates
// $LISTING_STARTED, and waits for a signal. It waits for "git worktree add" to
// make the new worktree $NEW_WORKTREE, which a slow add may not have done yet,
// takes a second to die of the signal, as a git that cleans up does, and then
// records whether the worktree still existed. Every other command runs the real
// git.
const listingWrapper = `#!/bin/sh
if [ "$1" = ls-files ] && [ ! -e "$LISTING_STARTED" ]; then
	sleep 30 >/dev/null 2>&1 &
	pid=$!
	die() {
		kill $pid
		n=0
		while [ ! -d "$NEW_WORKTREE" ] && [ $n -lt 20 ]; do
			sleep 1
			n=$((n + 1))
		done
		sleep 1
		if [ -d "$NEW_WORKTREE" ]; then echo present; else echo gone; fi > "$LISTING_EXITED"
		exit 143
	}
	trap die TERM INT HUP QUIT
	: > "$LISTING_STARTED"
	wait $pid
	exit 1
fi
unset GIT_EXEC_PATH
exec "$COWORKTREE_TEST_REAL_GIT" "$@"
`

// listingEnv installs listingWrapper as the git of the sandbox, and returns the
// environment that makes git-coworktree run it.
func listingEnv(t *testing.T, sbx *sandbox, env []string) []string {
	t.Helper()

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}

	wrapper := sbx.path("wrapper")

	err = os.MkdirAll(wrapper, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	//nolint:gosec // The stand-in git must be executable.
	err = os.WriteFile(filepath.Join(wrapper, "git"), []byte(listingWrapper), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	return append(env,
		"GIT_EXEC_PATH="+wrapper,
		"COWORKTREE_TEST_REAL_GIT="+realGit,
		"LISTING_STARTED="+sbx.path("listing-started"),
		"LISTING_EXITED="+sbx.path("listing-exited"),
		"NEW_WORKTREE="+sbx.path("w"),
	)
}

// wantListingExitedFirst checks that the listing had exited by the time the
// command ended, and that the worktree was still there when it did.
func wantListingExitedFirst(t *testing.T, sbx *sandbox) {
	t.Helper()

	exited, err := os.ReadFile(sbx.path("listing-exited"))
	if err != nil {
		t.Fatalf("the command ended before the listing exited: %v", err)
	}

	if got := strings.TrimSpace(string(exited)); got != "present" {
		t.Errorf("the new worktree was %q when the listing exited, want it still present", got)
	}
}

// TestAddSignalDuringSourceListing sends git-coworktree alone a signal while the
// listing of the source's index, which it starts before "git worktree add", is
// blocked. The first signal doesn't reach the add, which makes the worktree, but
// it ends the listing. The worktree must be removed only after the listing has
// exited, and the command must die of the signal, leaving what native git leaves.
func TestAddSignalDuringSourceListing(t *testing.T) {
	t.Parallel()

	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			t.Parallel()

			scen := addScenario("signalled", setupBasic, "-b", "kept", "../w")
			sbx := newSandbox(t, "A")
			scen.setup(t, sbx)

			dir, env, _ := scen.invocation(sbx, subOurs)
			argv := append([]string{filepath.Join(os.Getenv(binDirEnv), "git-coworktree")}, scen.args...)
			res := runSteps(t, dir, listingEnv(t, sbx, env), argv,
				signalAt{marker: sbx.path("listing-started"), sig: sig, alone: true})

			if res.signal != int(sig) {
				t.Errorf("ended with code %d, signal %d; want signal %d\n%s", res.code, res.signal, sig, res.stderr)
			}

			wantListingExitedFirst(t, sbx)

			if strings.Contains(res.stderr, seedWarningPrefix) {
				t.Errorf("a signal made seeding print a warning:\n%s", res.stderr)
			}

			for _, rel := range []string{"w", newAdminDir} {
				_, err := os.Lstat(sbx.path(rel))
				if err == nil {
					t.Errorf("%s exists after the signal", rel)
				}
			}

			if got := registered(t, sbx); len(got) != 1 {
				t.Errorf("registered worktrees = %v, want only the main one", got)
			}

			// The branch that -b made stays, as in native git.
			sbx.git(t, repoDir, "rev-parse", "--verify", "refs/heads/kept")
		})
	}
}
