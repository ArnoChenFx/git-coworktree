//go:build !windows

package main_test

import (
	"bytes"
	"cmp"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// signalTimeout bounds each wait for a process in the signal tests.
const signalTimeout = 30 * time.Second

// slowSmudgeEnv makes the checkout of a.txt run a smudge filter that first
// touches "started" in the sandbox and then sleeps, so that a test can signal
// the command while "git reset --hard" is writing files. It sets the config
// through the environment because the sandbox path is only known per sandbox.
func slowSmudgeEnv(sbx *sandbox) []string {
	return []string{
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=filter.bad.smudge",
		"GIT_CONFIG_VALUE_0=touch " + sbx.path("started") + "; sleep 5; cat",
	}
}

// runSignalled starts the scenario's command in its own process group, waits
// until the checkout has started, signals the whole group as a terminal would,
// and returns the outcome.
//
// The own process group keeps the signal away from go test. The command starts
// through the launcher in main_test.go, so that it runs with default signal
// actions even when go test was started with some signals ignored, which
// children would inherit.
func (scen scenario) runSignalled(t *testing.T, sbx *sandbox, sub string, sig syscall.Signal) result {
	t.Helper()

	dir, env, args := scen.invocation(sbx, sub)

	return runUntilMarker(t, dir, env, append([]string{"git"}, args...), sbx.path("started"), sig)
}

// signalAt is a signal to send to a process once a file exists: to its whole
// process group, as a terminal does, or to the process alone, as a supervisor or
// "timeout" does.
type signalAt struct {
	marker string
	sig    syscall.Signal
	alone  bool
}

// runUntilMarker starts argv through the launcher in its own process group, waits
// until the file marker exists, signals the whole group, and returns the
// outcome.
func runUntilMarker(t *testing.T, dir string, env, argv []string, marker string, sig syscall.Signal) result {
	t.Helper()

	return runSteps(t, dir, env, argv, signalAt{marker: marker, sig: sig, alone: false})
}

// runSteps is runUntilMarker for several signals: for each step in turn, it
// waits until the step's marker exists and signals the whole group.
func runSteps(t *testing.T, dir string, env, argv []string, steps ...signalAt) result {
	t.Helper()

	return runPaced(t, dir, env, argv, 0, steps...)
}

// runPaced is runSteps with a pause after each signal but the last. The process
// must still run when the pause is over, which says that it waits for something
// and has not died from the signal.
//
// Whatever is left of the process group when the test ends is killed, so that a
// child that outlives the process, such as a hook that its git abandoned, does
// not outlive the test.
func runPaced(t *testing.T, dir string, env, argv []string, pause time.Duration, steps ...signalAt) result {
	t.Helper()

	var stdout, stderr bytes.Buffer

	launcher, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	//nolint:gosec // The launcher is this test binary and the arguments are the test's.
	cmd := exec.CommandContext(t.Context(), launcher, argv...)
	cmd.Dir = dir

	cmd.Env = append(slices.Clip(env), defaultSignalsEnv+"=1")
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.SysProcAttr = new(syscall.SysProcAttr)
	cmd.SysProcAttr.Setpgid = true

	err = cmd.Start()
	if err != nil {
		t.Fatal(err)
	}

	group := -cmd.Process.Pid

	t.Cleanup(func() { killGroup(t, group) })

	done := make(chan error, 1)

	go func() { done <- cmd.Wait() }()

	for idx, step := range steps {
		waitForFile(t, step.marker)

		target := group
		if step.alone {
			target = cmd.Process.Pid
		}

		err = syscall.Kill(target, step.sig)
		if err != nil {
			t.Fatal(err)
		}

		if pause > 0 && idx < len(steps)-1 {
			stillRuns(t, done, pause, argv)
		}
	}

	select {
	case err = <-done:
		return resultOf(t, err, &stdout, &stderr)
	case <-time.After(signalTimeout):
		_ = syscall.Kill(group, syscall.SIGKILL)

		t.Fatalf("%v did not exit after %v", argv, steps)

		return result{code: -1, signal: 0, stdout: "", stderr: ""}
	}
}

// stillRuns fails the test if the process that done reports on exits within
// pause.
func stillRuns(t *testing.T, done <-chan error, pause time.Duration, argv []string) {
	t.Helper()

	select {
	case err := <-done:
		t.Fatalf("%v exited within %v of the signal: %v", argv, pause, err)
	case <-time.After(pause):
	}
}

// killGroup kills what is left of the process group and fails the test if
// something stays. It signals only while the group has a member, which keeps its
// ID from being anyone else's.
func killGroup(t *testing.T, group int) {
	t.Helper()

	if syscall.Kill(group, 0) != nil {
		return
	}

	_ = syscall.Kill(group, syscall.SIGKILL)

	deadline := time.Now().Add(signalTimeout)

	for time.Now().Before(deadline) {
		if errors.Is(syscall.Kill(group, 0), syscall.ESRCH) {
			return
		}

		time.Sleep(20 * time.Millisecond)
	}

	t.Errorf("process group %d still has members after SIGKILL", -group)
}

func waitForFile(t *testing.T, path string) {
	t.Helper()

	deadline := time.Now().Add(signalTimeout)

	for time.Now().Before(deadline) {
		_, err := os.Stat(path)
		if err == nil {
			return
		}

		time.Sleep(20 * time.Millisecond)
	}

	t.Fatalf("%s did not appear", path)
}

// TestAddSignals checks that a signal during the checkout leaves what native
// git leaves: no worktree and no admin directory, a branch created by -b, and
// the status a shell reports for a process the signal killed. Native git
// removes both directories from a signal handler and re-raises the signal. The
// output is not compared: the signal also reaches the checkout and its filter,
// and which of them reports the other's death first is a race.
func TestAddSignals(t *testing.T) {
	t.Parallel()

	scen := addScenario("signalled", setupBadFilter, "-b", "kept", "../w").withEnv(slowSmudgeEnv)

	signals := []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGPIPE}

	for _, sig := range signals {
		t.Run(sig.String(), func(t *testing.T) {
			t.Parallel()

			compareRuns(t, scen, false, func(t *testing.T, scen scenario, sbx *sandbox, sub string) result {
				t.Helper()

				return normalizeSignal(scen.runSignalled(t, sbx, sub, sig))
			})
		})
	}
}

// normalizeSignal reports death by SIGQUIT or SIGPIPE as the exit status a shell
// shows for it. Go's runtime dumps stacks on SIGQUIT and ignores a SIGPIPE that
// arrives by kill, so git-coworktree exits with 128 plus the number for those
// two instead of re-raising them.
func normalizeSignal(res result) result {
	if res.signal == int(syscall.SIGQUIT) || res.signal == int(syscall.SIGPIPE) {
		res.code, res.signal = res.status(), 0
	}

	return res
}

// subOurs is the name that compareRuns gives the run of git-coworktree.
const subOurs = "coworktree"

// wrapperScript is a git that runs the real one, except for two commands it is
// told about. For COWORKTREE_TEST_SLOW_ON it creates a marker file and waits
// first, once. For COWORKTREE_TEST_AFTER_ON it runs the real git, then creates
// the marker and waits. The wait lasts COWORKTREE_TEST_WAIT seconds, 5 when it
// is unset. A signal that reaches the wrapper while it waits is logged and ends
// it, as it would end git: by that signal if COWORKTREE_TEST_TRAP_EXIT is
// "signal", else with that exit status, 143 when it is unset. If no signal
// arrives, the wait ends by itself, and the wrapper runs the real git
// (SLOW_ON) or exits with whatever the real git said (AFTER_ON). When
// COWORKTREE_TEST_RACE_PATH is set, either command first makes a worktree there,
// as another run would, with a file that is not committed.
const wrapperScript = `#!/bin/sh
stop() {
	kill $! 2>/dev/null
	echo "$COWORKTREE_TEST_LOG_LINE" >> "$COWORKTREE_TEST_LOG"
	if [ "$COWORKTREE_TEST_TRAP_EXIT" = signal ]; then
		signaled=$1
		return
	fi
	exit "$COWORKTREE_TEST_TRAP_EXIT"
}
# stop only records the signal, because bash keeps a signal blocked while its trap
# runs and a process started from there would inherit the block. die_by_signal
# runs outside the trap and execs the external kill program: exec keeps the PID,
# and kill has no handlers. A fresh shell would not do, as zsh handles HUP and
# ignores QUIT itself.
die_by_signal() {
	[ -z "$signaled" ] || exec kill -s "$signaled" "$$"
}
make_race() {
	[ -z "$COWORKTREE_TEST_RACE_PATH" ] && return
	unset GIT_EXEC_PATH
	"$COWORKTREE_TEST_REAL_GIT" worktree add -q -b racer "$COWORKTREE_TEST_RACE_PATH"
	echo "not committed" > "$COWORKTREE_TEST_RACE_PATH/precious.txt"
}
: "${COWORKTREE_TEST_TRAP_EXIT:=143}"
if [ "$1 $2" = "$COWORKTREE_TEST_AFTER_ON" ]; then
	make_race
	unset GIT_EXEC_PATH
	"$COWORKTREE_TEST_REAL_GIT" "$@"
	status=$?
	COWORKTREE_TEST_LOG_LINE=$COWORKTREE_TEST_AFTER_ON
	for sig in TERM INT HUP QUIT; do
		trap "stop $sig" $sig
	done
	sleep "${COWORKTREE_TEST_WAIT:-5}" &
	: > "$COWORKTREE_TEST_MARKER"
	wait $!
	die_by_signal
	exit $status
fi
if [ "$1 $2" = "$COWORKTREE_TEST_SLOW_ON" ] && [ ! -e "$COWORKTREE_TEST_MARKER" ]; then
	make_race
	COWORKTREE_TEST_LOG_LINE=$COWORKTREE_TEST_SLOW_ON
	for sig in TERM INT HUP QUIT; do
		trap "stop $sig" $sig
	done
	sleep "${COWORKTREE_TEST_WAIT:-5}" &
	: > "$COWORKTREE_TEST_MARKER"
	wait $!
	die_by_signal
fi
unset GIT_EXEC_PATH
exec "$COWORKTREE_TEST_REAL_GIT" "$@"
`

// runWrapped runs git-coworktree with scen's arguments, with a git that waits
// for a while at the command slowOn ("worktree list"), and sends the process,
// and not its group, the signal sig once the wait has begun. The log file of the
// wrapper tells whether the signal reached the git it was running. runWrapper
// takes other wrapper settings, such as a wait during "worktree add".
func (scen scenario) runWrapped(t *testing.T, sbx *sandbox, slowOn string, sig syscall.Signal) result {
	t.Helper()

	return scen.runWrapper(t, sbx, sig, "COWORKTREE_TEST_SLOW_ON="+slowOn)
}

// wrapperWait is how long the wrapper waits when nothing signals it. A signal
// that goes to git-coworktree alone doesn't reach the wrapper while it runs
// "worktree add", so those tests wait this out. It is long enough for the
// signal to arrive first.
const wrapperWait = "2"

// runWrapper is runWrapped with the wrapper's behavior set by wrapperEnv.
func (scen scenario) runWrapper(t *testing.T, sbx *sandbox, sig syscall.Signal, wrapperEnv ...string) result {
	t.Helper()

	return scen.signalWrapped(t, sbx, signalTo{sig: sig, alone: true, twice: false}, wrapperEnv)
}

// runWrapperGroup is runWrapper with the signal sent to the whole process group,
// as a terminal does, so that it reaches the wrapper too.
func (scen scenario) runWrapperGroup(t *testing.T, sbx *sandbox, sig syscall.Signal, wrapperEnv ...string) result {
	t.Helper()

	return scen.signalWrapped(t, sbx, signalTo{sig: sig, alone: false, twice: false}, wrapperEnv)
}

// signalTo is the signal that a wrapper run sends, whether it goes to
// git-coworktree alone or to its whole process group, and whether it goes a
// second time, repeatPause after the first.
type signalTo struct {
	sig   syscall.Signal
	alone bool
	twice bool
}

// signalWrapped runs git-coworktree with the wrapper as its git, and sends it
// the signal once the wrapper waits.
func (scen scenario) signalWrapped(t *testing.T, sbx *sandbox, send signalTo, wrapperEnv []string) result {
	t.Helper()

	dir, env, _ := scen.invocation(sbx, subOurs)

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
	err = os.WriteFile(filepath.Join(wrapper, "git"), []byte(wrapperScript), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	marker := sbx.path("waiting")

	env = append(env,
		"GIT_EXEC_PATH="+wrapper,
		"COWORKTREE_TEST_MARKER="+marker,
		"COWORKTREE_TEST_LOG="+sbx.path("wrapper.log"),
		"COWORKTREE_TEST_REAL_GIT="+realGit,
		"COWORKTREE_TEST_WAIT="+wrapperWait,
	)
	env = append(env, wrapperEnv...)

	argv := append([]string{filepath.Join(os.Getenv(binDirEnv), "git-coworktree")}, scen.args...)
	step := signalAt{marker: marker, sig: send.sig, alone: send.alone}

	if send.twice {
		return runPaced(t, dir, env, argv, repeatPause, step, step)
	}

	return runSteps(t, dir, env, argv, step)
}

// TestWrapperScriptEndsAsTold runs wrapperScript on its own, as the SLOW and the
// AFTER command with a harmless git, and checks that a signal ends it as
// COWORKTREE_TEST_TRAP_EXIT says: by that signal, with 143 when unset, or with the
// given status. The other tests rely on this. A wrapper that exits instead of
// dying by the signal makes them take the "git exited" path without a failure.
// The wrapper runs under each shell that /bin/sh may be, because they differ in
// how they treat their own signals: a zsh that stands in for sh handles HUP and
// ignores QUIT. A run interprets the script with that shell and writes it with
// that shell in place of every /bin/sh, so a shell that the script starts itself
// is that shell too.
func TestWrapperScriptEndsAsTold(t *testing.T) {
	t.Parallel()

	// An empty shell is the sh of this machine. The others are put on the PATH
	// as "sh".
	for _, shell := range []string{"", "dash", "bash", "zsh"} {
		t.Run("shell="+cmp.Or(shell, "sh"), func(t *testing.T) {
			t.Parallel()

			sh, path := useShell(t, shell)
			script := filepath.Join(t.TempDir(), "git")

			//nolint:gosec // The stand-in git must be executable.
			err := os.WriteFile(script, []byte(strings.ReplaceAll(wrapperScript, "/bin/sh", sh)), 0o700)
			if err != nil {
				t.Fatal(err)
			}

			testWrapperScript(t, script, path)
		})
	}
}

// useShell returns the path of the sh that a wrapper run uses and the PATH that
// makes it the "sh" of the run: the PATH of this process, with the shell named
// shell in front of it as "sh". It skips the test if the machine has no such
// shell. An empty shell is the sh of this machine, found on the PATH as it is.
// The returned path ends in "sh", not in the shell's own name, because zsh acts
// as sh only when called that way.
func useShell(t *testing.T, shell string) (string, string) {
	t.Helper()

	path := os.Getenv("PATH")
	name := cmp.Or(shell, "sh")

	found, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("no %s: %v", name, err)
	}

	if shell == "" {
		return found, path
	}

	dir := t.TempDir()
	link := filepath.Join(dir, "sh")

	err = os.Symlink(found, link)
	if err != nil {
		t.Fatal(err)
	}

	return link, dir + string(os.PathListSeparator) + path
}

// testWrapperScript runs the script with "sh" from path for each combination of
// command, COWORKTREE_TEST_TRAP_EXIT and signal, and checks how it ends.
func testWrapperScript(t *testing.T, script, path string) {
	t.Helper()

	exits := []struct {
		name, env string
		// killed means that the wrapper must die by the signal, not exit.
		killed bool
		code   int
	}{
		{name: "signal", env: "COWORKTREE_TEST_TRAP_EXIT=signal", killed: true, code: 0},
		{name: "unset", env: "", killed: false, code: 143},
		{name: "zero", env: "COWORKTREE_TEST_TRAP_EXIT=0", killed: false, code: 0},
	}
	signals := []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT}

	for _, branch := range []string{"SLOW", "AFTER"} {
		for _, exit := range exits {
			for _, sig := range signals {
				t.Run(branch+"/"+exit.name+"/"+sig.String(), func(t *testing.T) {
					t.Parallel()

					res, log := runWrapperScript(t, script, path, "COWORKTREE_TEST_"+branch+"_ON=worktree list", exit.env, sig)

					wantSignal := 0
					if exit.killed {
						wantSignal = int(sig)
					}

					if res.signal != wantSignal || (!exit.killed && res.code != exit.code) {
						t.Errorf("ended with code %d, signal %d; want code %d, signal %d",
							res.code, res.signal, exit.code, wantSignal)
					}

					if strings.TrimSpace(log) != "worktree list" {
						t.Errorf("log = %q, want the trap's line", log)
					}
				})
			}
		}
	}
}

// runWrapperScript runs the script with "sh" from path, with the environment
// entries command and trapExit (which may be empty) added, and sends it sig once
// it waits. It returns the outcome and what the script logged.
func runWrapperScript(t *testing.T, script, path, command, trapExit string, sig syscall.Signal) (result, string) {
	t.Helper()

	realGit, err := exec.LookPath("true")
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	marker := filepath.Join(dir, "waiting")
	logFile := filepath.Join(dir, "wrapper.log")

	env := []string{
		"PATH=" + path,
		"COWORKTREE_TEST_MARKER=" + marker,
		"COWORKTREE_TEST_LOG=" + logFile,
		"COWORKTREE_TEST_REAL_GIT=" + realGit,
		command,
	}
	if trapExit != "" {
		env = append(env, trapExit)
	}

	res := runSteps(t, dir, env, []string{"sh", script, "worktree", "list"},
		signalAt{marker: marker, sig: sig, alone: true})

	//nolint:gosec // The log is in the test's own temporary directory.
	log, err := os.ReadFile(logFile)
	if err != nil {
		t.Errorf("the wrapper wrote no log: %v", err)
	}

	return res, string(log)
}

// TestAddSignalAfterTheAdd signals git-coworktree alone while it lists the
// worktrees, after "git worktree add --no-checkout" has made the new one and
// before the checkout. Native git cleans up from the moment it starts, so it
// ends with no worktree and no admin directory, and with the branch that -b
// made, as git-coworktree must.
func TestAddSignalAfterTheAdd(t *testing.T) {
	t.Parallel()

	scen := addScenario("signalled", setupBadFilter, "-b", "kept", "../w").withEnv(slowSmudgeEnv)

	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			t.Parallel()

			compareRuns(t, scen, false, func(t *testing.T, scen scenario, sbx *sandbox, sub string) result {
				t.Helper()

				if sub == subOurs {
					return normalizeSignal(scen.runWrapped(t, sbx, "worktree list", sig))
				}

				return normalizeSignal(scen.runSignalled(t, sbx, sub, sig))
			})
		})
	}
}

// TestAddSignalDuringTheAdd signals git-coworktree alone while the git that
// creates the worktree runs. The signal must not reach that git: it finishes,
// and git-coworktree then removes the worktree it made and ends by the signal,
// leaving no worktree and no admin directory, and the branch that -b made.
func TestAddSignalDuringTheAdd(t *testing.T) {
	t.Parallel()

	scen := addScenario("signalled", setupBasic, "-b", "kept", "../w")

	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			t.Parallel()

			sbx := newSandbox(t, "A")
			scen.setup(t, sbx)

			// Were the signal sent on, this wrapper would die by it, as real git does.
			res := scen.runWrapper(t, sbx, sig, "COWORKTREE_TEST_SLOW_ON=worktree add", "COWORKTREE_TEST_TRAP_EXIT=signal")
			wantRemoved(t, sbx, res, sig)
		})
	}
}

// newAdminDir is the admin directory, in the sandbox, of the worktree "w" that
// the signal tests add.
const newAdminDir = "repo/.git/worktrees/w"

// wantRemoved checks that git-coworktree ended by sig without sending it to the
// wrapper, and left no worktree "w" and no admin directory, but the branch
// "kept".
func wantRemoved(t *testing.T, sbx *sandbox, res result, sig syscall.Signal) {
	t.Helper()

	if res.signal != int(sig) {
		t.Errorf("ended with code %d, signal %d; want signal %d", res.code, res.signal, sig)
	}

	log, err := os.ReadFile(sbx.path("wrapper.log"))
	if err == nil {
		t.Errorf("the signal reached the git that was adding the worktree: %q", log)
	}

	for _, rel := range []string{"w", newAdminDir} {
		_, err = os.Lstat(sbx.path(rel))
		if err == nil {
			t.Errorf("%s exists after the signal", rel)
		}
	}

	if got := registered(t, sbx); len(got) != 1 {
		t.Errorf("registered worktrees = %v, want only the main one", got)
	}

	// The branch that -b made stays, as in native git.
	sbx.git(t, repoDir, "rev-parse", "--verify", "refs/heads/kept")
}

// afterAdd is the wrapper setting for a git that runs "worktree add" and then
// waits.
func afterAdd() []string {
	return []string{"COWORKTREE_TEST_AFTER_ON=worktree add"}
}

// registered returns the paths of the repository's registered worktrees.
func registered(t *testing.T, sbx *sandbox) []string {
	t.Helper()

	var paths []string

	for line := range strings.Lines(sbx.git(t, repoDir, "worktree", "list", "--porcelain")) {
		path, ok := strings.CutPrefix(line, "worktree ")
		if ok {
			paths = append(paths, strings.TrimSpace(path))
		}
	}

	return paths
}

// TestAddSignalAfterGitMadeTheWorktree signals git-coworktree alone after the
// git that creates the worktree has finished its work and while it has not
// exited yet. The signal doesn't reach it, so it exits 0, and git-coworktree
// removes the worktree and ends by the signal, as native git does for any signal
// before its checkout is done.
func TestAddSignalAfterGitMadeTheWorktree(t *testing.T) {
	t.Parallel()

	scen := addScenario("signalled", setupBasic, "-b", "kept", "../w")

	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			t.Parallel()

			sbx := newSandbox(t, "A")
			scen.setup(t, sbx)

			wantRemoved(t, sbx, scen.runWrapper(t, sbx, sig, afterAdd()...), sig)
		})
	}
}

// TestAddSignalToTheGroupAfterGitMadeTheWorktree signals the whole process group
// after the git that creates the worktree has finished its work and before it
// exits, so that git dies by the signal. git-coworktree can't tell that from a
// git that made nothing, so it removes nothing and ends by the signal. The
// worktree stays empty and locked as "initializing", as after a SIGKILL. That is
// litter and not data loss: it holds no file that anyone wrote.
func TestAddSignalToTheGroupAfterGitMadeTheWorktree(t *testing.T) {
	t.Parallel()

	scen := addScenario("signalled", setupBasic, "-b", "kept", "../w")

	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			t.Parallel()

			sbx := newSandbox(t, "A")
			scen.setup(t, sbx)

			res := scen.runWrapperGroup(t, sbx, sig, append(afterAdd(), "COWORKTREE_TEST_TRAP_EXIT=signal")...)
			if res.signal != int(sig) {
				t.Errorf("ended with code %d, signal %d; want signal %d", res.code, res.signal, sig)
			}

			_, err := os.Lstat(sbx.path("w/.git"))
			if err != nil {
				t.Errorf("the worktree is gone: %v", err)
			}

			entries, err := os.ReadDir(sbx.path("w"))
			if err != nil || len(entries) != 1 {
				t.Errorf("w holds %v (%v), want only .git", entries, err)
			}

			locked, err := os.ReadFile(sbx.path("repo/.git/worktrees/w/locked"))
			if err != nil || strings.TrimSpace(string(locked)) != "initializing" {
				t.Errorf("lock reason = %q (%v), want initializing", locked, err)
			}
		})
	}
}

// TestAddSignalKeepsExistingWorktree signals git-coworktree alone after a git
// that refuses the path: a worktree registered before this run must stay,
// whether its directory is there or has been emptied.
func TestAddSignalKeepsExistingWorktree(t *testing.T) {
	t.Parallel()

	for _, kind := range []struct {
		name string
		// emptied replaces the worktree's files with nothing, leaving an empty
		// directory that git reports as "missing but already registered".
		emptied bool
	}{
		{name: "populated", emptied: false},
		{name: "emptied", emptied: true},
	} {
		setup := func(t *testing.T, sbx *sandbox) {
			t.Helper()

			setupBasic(t, sbx)
			sbx.git(t, repoDir, "worktree", "add", "-q", "../w")

			if kind.emptied {
				sbx.remove(t, "w")

				err := os.Mkdir(sbx.path("w"), 0o750)
				if err != nil {
					t.Fatal(err)
				}
			}
		}

		scen := addScenario("signalled", setup, "../w")

		for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
			t.Run(kind.name+"/"+sig.String(), func(t *testing.T) {
				t.Parallel()

				sbx := newSandbox(t, "A")
				scen.setup(t, sbx)

				res := scen.runWrapper(t, sbx, sig, afterAdd()...)
				if res.signal != int(sig) {
					t.Errorf("ended with code %d, signal %d; want signal %d", res.code, res.signal, sig)
				}

				_, err := os.Lstat(sbx.path("repo/.git/worktrees/w/gitdir"))
				if err != nil {
					t.Errorf("the registered worktree lost its admin directory: %v", err)
				}

				_, err = os.Lstat(sbx.path("w/.git"))
				if kind.emptied == (err == nil) {
					t.Errorf("w/.git: %v, but the worktree was emptied = %t", err, kind.emptied)
				}

				if got := registered(t, sbx); len(got) != 2 {
					t.Errorf("registered worktrees = %v, want the main one and w", got)
				}
			})
		}
	}
}

// TestAddSignalDuringTheListThroughALink signals git-coworktree alone while it
// lists the worktrees, when the path the user gave is a symlink to an empty
// directory. Native git empties the directory through the link and keeps both
// the link and the directory.
func TestAddSignalDuringTheListThroughALink(t *testing.T) {
	t.Parallel()

	scen := addScenario("signalled", setupSymlinkTarget, "../lnk").creating("lnk").withEnv(slowSmudgeEnv)

	compareRuns(t, scen, false, func(t *testing.T, scen scenario, sbx *sandbox, sub string) result {
		t.Helper()

		if sub == subOurs {
			return normalizeSignal(scen.runWrapped(t, sbx, "worktree list", syscall.SIGTERM))
		}

		return normalizeSignal(scen.runSignalled(t, sbx, sub, syscall.SIGTERM))
	})
}

// setupLinkedRepo builds the repository phys/repo, which the symlink
// logical/repo leads to, and the worktree "victim" at logical/w, with a file that
// is not committed. From logical/repo, "../w" names phys/w to the kernel and to
// git, but logical/w to a program that drops ".." from the logical working
// directory that the shell passes in $PWD.
func setupLinkedRepo(t *testing.T, sbx *sandbox) {
	t.Helper()

	sbx.git(t, ".", "init", "-q", "-b", "main", "phys/repo")
	sbx.write(t, "phys/repo/a.txt", "a\n", perm644)
	sbx.git(t, "phys/repo", "add", "a.txt")
	sbx.git(t, "phys/repo", "commit", "-q", "-m", "main")
	sbx.symlink(t, "logical/repo", sbx.path("phys/repo"))
	sbx.git(t, "phys/repo", "worktree", "add", "-q", "-b", "victim", sbx.path("logical/w"))
	sbx.write(t, "logical/w/precious.txt", "not committed\n", perm644)
}

// TestAddSignalKeepsWorktreeAtTheLogicalPath signals git-coworktree alone after
// it has made a worktree, in a working directory that is reached through a
// symlink. The cleanup must remove the worktree that git registered at phys/w,
// and leave the one that exists at logical/w, which the path "../w" does not
// name.
func TestAddSignalKeepsWorktreeAtTheLogicalPath(t *testing.T) {
	t.Parallel()

	scen := newScenario("linked", setupLinkedRepo, "add", "-b", "kept", "../w").
		in("logical/repo").
		withEnv(func(sbx *sandbox) []string { return []string{"PWD=" + sbx.path("logical/repo")} })

	for _, site := range []struct {
		name    string
		wrapper []string
	}{
		{"after the add", afterAdd()},
		{"during the list", []string{"COWORKTREE_TEST_SLOW_ON=worktree list"}},
	} {
		for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
			t.Run(site.name+"/"+sig.String(), func(t *testing.T) {
				t.Parallel()

				sbx := newSandbox(t, "A")
				scen.setup(t, sbx)

				res := scen.runWrapper(t, sbx, sig, site.wrapper...)
				if res.signal != int(sig) {
					t.Errorf("ended with code %d, signal %d; want signal %d", res.code, res.signal, sig)
				}

				for _, rel := range []string{"logical/w/precious.txt", "phys/repo/.git/worktrees/w/gitdir"} {
					_, err := os.Lstat(sbx.path(rel))
					if err != nil {
						t.Errorf("the worktree at logical/w lost %s: %v", rel, err)
					}
				}

				for _, rel := range []string{"phys/w", "phys/repo/.git/worktrees/w1"} {
					_, err := os.Lstat(sbx.path(rel))
					if err == nil {
						t.Errorf("%s exists after the signal", rel)
					}
				}

				// The branch that -b made stays, as in native git.
				sbx.git(t, "phys/repo", "rev-parse", "--verify", "refs/heads/kept")
			})
		}
	}
}

// TestAddSignalKeepsWorktreeOfAnotherRun signals git-coworktree alone after
// another run made a worktree at the path, before this run's git: git refuses
// the path and exits 128. The worktree of the other run, and the file in it that
// is not committed, must stay.
func TestAddSignalKeepsWorktreeOfAnotherRun(t *testing.T) {
	t.Parallel()

	scen := addScenario("raced", setupBasic, "-b", "kept", "../w")

	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			t.Parallel()

			sbx := newSandbox(t, "A")
			scen.setup(t, sbx)

			wrapper := append(afterAdd(), "COWORKTREE_TEST_RACE_PATH="+sbx.path("w"))

			res := scen.runWrapper(t, sbx, sig, wrapper...)
			if res.signal != int(sig) {
				t.Errorf("ended with code %d, signal %d; want signal %d", res.code, res.signal, sig)
			}

			for _, rel := range []string{"w/precious.txt", "w/.git", "repo/.git/worktrees/w/gitdir"} {
				_, err := os.Lstat(sbx.path(rel))
				if err != nil {
					t.Errorf("the worktree of the other run lost %s: %v", rel, err)
				}
			}
		})
	}
}

// TestAddSignalKeepsWorktreeRacedBeforeGit signals git-coworktree after another
// run made a worktree at the path and before this run's git looked at the path.
// The signal goes to the whole process group, as a terminal sends it, so that it
// kills the git before it can refuse the path, or to git-coworktree alone, so
// that git runs on and refuses. Either way the git made nothing, and the
// worktree of the other run, its admin directory and the file in it that is not
// committed must stay.
func TestAddSignalKeepsWorktreeRacedBeforeGit(t *testing.T) {
	t.Parallel()

	scen := addScenario("raced", setupBasic, "-b", "kept", "../w")

	for _, target := range []string{"group", "alone"} {
		for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
			t.Run(target+"/"+sig.String(), func(t *testing.T) {
				t.Parallel()

				sbx := newSandbox(t, "A")
				scen.setup(t, sbx)

				// Real git re-raises the signal, so the wrapper must die by it too.
				wrapper := []string{
					"COWORKTREE_TEST_SLOW_ON=worktree add",
					"COWORKTREE_TEST_TRAP_EXIT=signal",
					"COWORKTREE_TEST_RACE_PATH=" + sbx.path("w"),
				}

				run := scen.runWrapper
				if target == "group" {
					run = scen.runWrapperGroup
				}

				res := run(t, sbx, sig, wrapper...)
				if res.signal != int(sig) {
					t.Errorf("ended with code %d, signal %d; want signal %d", res.code, res.signal, sig)
				}

				for _, rel := range []string{"w/precious.txt", "w/.git", "repo/.git/worktrees/w/gitdir"} {
					_, err := os.Lstat(sbx.path(rel))
					if err != nil {
						t.Errorf("the worktree of the other run lost %s: %v", rel, err)
					}
				}
			})
		}
	}
}
