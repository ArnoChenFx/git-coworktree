//go:build !windows

package main_test

import (
	"os"
	"strings"
	"syscall"
	"testing"
)

// seedHelperEnv makes this test binary run only TestSeedHelper, which
// seed_helper_internal_test.go defines. Its value is the path of the log that
// the helper's clone function writes.
const seedHelperEnv = "GIT_COWORKTREE_TEST_SEED_HELPER"

// removeMarkerEnv names the file that the helper creates when it starts to
// remove the worktree; it also makes the removal slow.
const removeMarkerEnv = "GIT_COWORKTREE_TEST_REMOVE_MARKER"

// seedWorkers is the number of clone workers in git-coworktree.
const seedWorkers = 4

// subWorktree is the native subcommand that compareRuns passes to a run function.
const subWorktree = "worktree"

// fatalStatus is the exit status of git's fatal errors.
const fatalStatus = 128

// runSeedSignalled runs "git coworktree add" with scen's arguments in a helper
// process, which is this test binary running TestSeedHelper. The helper clones
// slowly: each clone logs "start <name>", waits and logs "done <name>". This
// signals the helper's process group once the first clone has started, which
// is while seeding runs, and checks that seeding then behaved: no new file
// after the signal, every clone it started finished before the process exited
// (so that nothing writes into the directories that are removed), and no
// warning.
func (scen scenario) runSeedSignalled(t *testing.T, sbx *sandbox, sig syscall.Signal) result {
	t.Helper()

	logPath := sbx.path("clone.log")
	res := scen.runHelper(t, sbx, signalAt{marker: logPath, sig: sig, alone: false})

	assertSeedStopped(t, logPath)

	if strings.Contains(res.stderr, seedWarningPrefix) {
		t.Errorf("a signal made seeding print a warning:\n%s", res.stderr)
	}

	return res
}

// runHelper runs scen's command in the helper process, whose removal of a
// worktree is slow, and sends it the signals of steps.
func (scen scenario) runHelper(t *testing.T, sbx *sandbox, steps ...signalAt) result {
	t.Helper()

	dir, env, _ := scen.invocation(sbx, "coworktree")

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	env = append(env, seedHelperEnv+"="+sbx.path("clone.log"), removeMarkerEnv+"="+sbx.path("removing"))
	argv := append([]string{exe, "-test.run=^TestSeedHelper$", "--"}, scen.args...)

	return runSteps(t, dir, env, argv, steps...)
}

// assertSeedStopped checks the clone log of a helper that a signal ended.
func assertSeedStopped(t *testing.T, logPath string) {
	t.Helper()

	data, err := os.ReadFile(logPath) //nolint:gosec // The test's own log.
	if err != nil {
		t.Fatal(err)
	}

	started := map[string]bool{}
	done := map[string]bool{}

	for line := range strings.Lines(string(data)) {
		event, name, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")

		switch event {
		case "start":
			started[name] = true
		case "done":
			done[name] = true
		}
	}

	if len(started) == 0 || len(started) > seedWorkers {
		t.Errorf("%d clones started, want between 1 and %d: workers must take no file after the signal\n%s",
			len(started), seedWorkers, data)
	}

	for name := range started {
		if !done[name] {
			t.Errorf("the clone of %s was still running when the process exited\n%s", name, data)
		}
	}
}

// TestAddSignalsDuringSeeding signals "git coworktree add" while its clone
// workers run, and expects what native git leaves for a signal during its
// checkout: no worktree and no admin directory, the branch that -b created, and
// the status a shell reports for a process the signal killed.
func TestAddSignalsDuringSeeding(t *testing.T) {
	t.Parallel()

	scen := addScenario("signalled", setupBadFilter, "-b", "kept", "../w").withEnv(slowSmudgeEnv)

	// SIGPIPE is left out: Go's runtime drops a SIGPIPE that kill(2) sends, even
	// to a program that asked for it, so only a git child that dies of it can end
	// the command. Seeding has none running while workers clone.
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT} {
		t.Run(sig.String(), func(t *testing.T) {
			t.Parallel()

			compareRuns(t, scen, false, func(t *testing.T, scen scenario, sbx *sandbox, sub string) result {
				t.Helper()

				if sub == subWorktree {
					return normalizeSignal(scen.runSignalled(t, sbx, sub, sig))
				}

				return normalizeSignal(scen.runSeedSignalled(t, sbx, sig))
			})
		})
	}
}

// otherSignal returns a signal that isn't sig, for the second one.
func otherSignal(sig syscall.Signal) syscall.Signal {
	if sig == syscall.SIGINT {
		return syscall.SIGTERM
	}

	return syscall.SIGINT
}

// TestAddSecondSignalDuringCleanup sends a second signal while the new worktree
// is being removed after the first. The removal must finish, and the command
// must still end with the first signal's status: git's cleanup waits for a
// repeated signal (sigchain.c:25), and a half-removed worktree has a .git file
// whose admin directory is gone.
func TestAddSecondSignalDuringCleanup(t *testing.T) {
	t.Parallel()

	scen := addScenario("signalled", setupBadFilter, "-b", "kept", "../w").withEnv(slowSmudgeEnv)

	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			t.Parallel()

			compareRuns(t, scen, false, func(t *testing.T, scen scenario, sbx *sandbox, sub string) result {
				t.Helper()

				if sub == subWorktree {
					return normalizeSignal(scen.runSignalled(t, sbx, sub, sig))
				}

				return normalizeSignal(scen.runHelper(t, sbx,
					signalAt{marker: sbx.path("clone.log"), sig: sig, alone: false},
					signalAt{marker: sbx.path("removing"), sig: otherSignal(sig), alone: false}))
			})
		})
	}
}

// failingCheckoutEnv makes the smudge filter of setupBadFilter's attributes fail.
func failingCheckoutEnv(*sandbox) []string {
	return []string{
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=filter.bad.smudge", "GIT_CONFIG_VALUE_0=false",
		"GIT_CONFIG_KEY_1=filter.bad.required", "GIT_CONFIG_VALUE_1=true",
	}
}

// TestAddSignalDuringCleanupAfterFailedCheckout signals the command while it
// removes the worktree of a checkout that failed by itself. The removal must
// finish, and the command then ends as the signal would have ended it. Git keeps
// its handlers armed from before the checkout to the end of its cleanup, which
// runs at exit, and re-raises the signal after it (builtin/worktree.c:270-292,
// 483-488, 561): a SIGTERM there ends it with status 143, not with the status
// of the failure. Native git's cleanup is too fast to signal, so the status is
// asserted here, and the directories are compared with a native run that
// wasn't signalled.
func TestAddSignalDuringCleanupAfterFailedCheckout(t *testing.T) {
	t.Parallel()

	scen := addScenario("failing", setupBadFilter, "-b", "kept", "../w").withEnv(failingCheckoutEnv)

	compareRuns(t, scen, false, func(t *testing.T, scen scenario, sbx *sandbox, sub string) result {
		t.Helper()

		if sub == subWorktree {
			return scen.run(t, sbx, sub)
		}

		res := scen.runHelper(t, sbx, signalAt{marker: sbx.path("removing"), sig: syscall.SIGTERM, alone: false})
		if want := shellSignalBase + int(syscall.SIGTERM); res.status() != want {
			t.Errorf("exit status = %d, want %d: the signal that arrived during the cleanup", res.status(), want)
		}

		// What follows compares the state with native's, whose exit is git's fatal.
		return result{code: fatalStatus, signal: 0, stdout: res.stdout, stderr: res.stderr}
	})
}
