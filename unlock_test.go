//go:build !windows

package main_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// unlockWarning starts the line that add prints when it can't release its lock.
const unlockWarning = "warning: could not unlock the new worktree:"

// failingUnlockWrapper is a git that runs the real one, except that "worktree
// unlock" prints an error and fails, with the lock file in place. %s is the path
// of the real git.
const failingUnlockWrapper = `#!/bin/sh
unset GIT_EXEC_PATH
if [ "$1" = worktree ] && [ "$2" = unlock ]; then
	echo "fatal: injected failure" >&2
	exit 1
fi
exec "%[1]s" "$@"
`

// withFailingUnlock returns a setup that runs setup, then adds the git of
// failingUnlockWrapper to "wrapper", for garbledCheckEnv, which puts it first.
func withFailingUnlock(setup func(*testing.T, *sandbox)) func(*testing.T, *sandbox) {
	return func(t *testing.T, sbx *sandbox) {
		t.Helper()

		setup(t, sbx)

		realGit, err := exec.LookPath("git")
		if err != nil {
			t.Fatal(err)
		}

		sbx.write(t, "wrapper/git", fmt.Sprintf(failingUnlockWrapper, realGit), perm755)
	}
}

// adminLock returns the lock file of the new worktree "w".
func adminLock(t *testing.T, sbx *sandbox) string {
	t.Helper()

	return filepath.Join(strings.TrimSpace(sbx.git(t, "w", "rev-parse", "--absolute-git-dir")), "locked")
}

// requireIncludesAndHook requires that the includes and the post-checkout hook
// ran for the new worktree "w": .env is its copy of the source's ignored file,
// and the hook logged one run.
func requireIncludesAndHook(t *testing.T, sbx *sandbox) {
	t.Helper()

	if got := fileAt(sbx, "w/.env"); got != envContent {
		t.Errorf(".env in the new worktree = %q, want %q", got, envContent)
	}

	log, err := os.ReadFile(sbx.path("hook.log"))
	if err != nil {
		t.Fatal(err)
	}

	if runs := strings.Count(string(log), "hook=git\n"); runs != 1 {
		t.Errorf("post-checkout ran %d times, want 1:\n%s", runs, log)
	}
}

// TestAddFindsItsLockGone requires that a lock that a hook removed before add
// released it changes nothing: add stays silent and still applies .worktreeinclude
// and runs post-checkout, as native add does. The parity scenarios "lock removed
// by a hook" compare the rest with native, which has no .worktreeinclude.
func TestAddFindsItsLockGone(t *testing.T) {
	t.Parallel()

	for _, code := range []int{0, 3} {
		t.Run(fmt.Sprintf("post-checkout exits %d", code), func(t *testing.T) {
			t.Parallel()

			sbx := newSandbox(t, "A")
			withHook(withLockRemovingHook(setupInclude), code)(t, sbx)

			res := coworktree(t, sbx, repoDir, incAdd, pathW)

			if res.status() != code {
				t.Errorf("exit status %d, want %d\nstderr: %s", res.status(), code, res.stderr)
			}

			if strings.Contains(res.stderr, "warning:") {
				t.Errorf("add warned:\n%s", res.stderr)
			}

			_, err := os.Stat(adminLock(t, sbx))
			if err == nil {
				t.Error("the new worktree is locked")
			}

			requireIncludesAndHook(t, sbx)
		})
	}
}

// TestAddWarnsWhenItCannotUnlock requires that a failing "git worktree unlock"
// that leaves the lock in place is a warning: add prints it once, still applies
// .worktreeinclude and runs post-checkout, and exits as the hook decides, as
// native add does when it can't remove the lock.
func TestAddWarnsWhenItCannotUnlock(t *testing.T) {
	t.Parallel()

	for _, code := range []int{0, 3} {
		t.Run(fmt.Sprintf("post-checkout exits %d", code), func(t *testing.T) {
			t.Parallel()

			sbx := newSandbox(t, "A")
			withFailingUnlock(withHook(setupInclude, code))(t, sbx)

			res := execIn(t, sbx.path(repoDir), slices.Concat(sbx.env, garbledCheckEnv(sbx)),
				"git", incCmd, incAdd, pathW)

			if res.status() != code {
				t.Errorf("exit status %d, want %d\nstderr: %s", res.status(), code, res.stderr)
			}

			if warnings := strings.Count(res.stderr, unlockWarning); warnings != 1 {
				t.Errorf("add printed %d unlock warnings, want 1:\n%s", warnings, res.stderr)
			}

			if !strings.Contains(res.stderr, "injected failure") {
				t.Errorf("the warning doesn't say why unlock failed:\n%s", res.stderr)
			}

			_, err := os.Stat(adminLock(t, sbx))
			if err != nil {
				t.Errorf("the lock should be left in place: %v", err)
			}

			requireIncludesAndHook(t, sbx)
		})
	}
}
