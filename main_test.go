//go:build !windows

package main_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// binDirEnv names the variable that passes the directory holding the
// git-coworktree binary under test from TestMain to the tests.
const binDirEnv = "GIT_COWORKTREE_TEST_BIN"

func TestMain(m *testing.M) {
	if os.Getenv(defaultSignalsEnv) != "" {
		execWithDefaultSignals()
	}

	// A helper process runs one test of this binary, which needs no
	// git-coworktree binary.
	if os.Getenv(seedHelperEnv) != "" || os.Getenv(includeHelperEnv) != "" {
		os.Exit(m.Run())
	}

	os.Exit(runTests(m))
}

// defaultSignalsEnv makes this test binary act as a launcher: it runs the
// command in its arguments with every signal at its default action, however
// this test process was started.
const defaultSignalsEnv = "GIT_COWORKTREE_TEST_DEFAULT_SIGNALS"

// execWithDefaultSignals replaces this process with os.Args[1:]. A process
// inherits signals that its parent ignores, such as SIGINT in a job that a
// non-interactive shell put in the background, and ignoring is not what the
// tests of signal handling want. Catching a signal installs a handler, and
// exec turns every caught signal back into its default action, so catching the
// five that git cleans up on first undoes an inherited ignore. It exits if it
// cannot exec.
func execWithDefaultSignals() {
	signal.Notify(make(chan os.Signal, 1),
		syscall.SIGINT, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGQUIT, syscall.SIGPIPE)

	path, err := exec.LookPath(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, defaultSignalsEnv+"=") })

	err = syscall.Exec(path, os.Args[1:], env) //nolint:gosec // The launcher runs what the test asked for.
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

// runTests builds git-coworktree once. Prepended to PATH, the binary makes
// "git coworktree" run the code under test.
func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "git-coworktree-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "create bin dir:", err)

		return 1
	}

	defer func() { _ = os.RemoveAll(dir) }()

	//nolint:gosec // The arguments are constants and a directory this test created.
	build := exec.CommandContext(context.Background(), "go", "build", "-o", filepath.Join(dir, "git-coworktree"), ".")
	build.Stdout = os.Stdout
	build.Stderr = os.Stderr

	err = build.Run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "build git-coworktree:", err)

		return 1
	}

	err = os.Setenv(binDirEnv, dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "set", binDirEnv+":", err)

		return 1
	}

	return m.Run()
}

// TestMainResolvesGitFromExecPath checks that $GIT_EXEC_PATH/git wins over
// PATH, and that a GIT_EXEC_PATH without a git in it falls back to PATH.
func TestMainResolvesGitFromExecPath(t *testing.T) {
	t.Parallel()

	fakeDir := t.TempDir()
	fake := "#!/bin/sh\necho \"fake git: $*\"\nexit 7\n"

	//nolint:gosec // The stand-in git must be executable.
	err := os.WriteFile(filepath.Join(fakeDir, "git"), []byte(fake), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	env := baseEnv(t.TempDir())
	bin := filepath.Join(os.Getenv(binDirEnv), "git-coworktree")

	got := execIn(t, "", append(env, "GIT_EXEC_PATH="+fakeDir), bin, "list", "-v")
	if got.code != 7 || got.stdout != "fake git: worktree list -v\n" {
		t.Errorf("GIT_EXEC_PATH git not used: %+v", got)
	}

	dir := t.TempDir()
	want := execIn(t, dir, env, "git", "worktree", "frobnicate")

	got = execIn(t, dir, append(env, "GIT_EXEC_PATH="+t.TempDir()), bin, "frobnicate")
	if got != want {
		t.Errorf("fallback to git on PATH: got %+v, want native %+v", got, want)
	}
}
