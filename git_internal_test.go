//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNewGit(t *testing.T) {
	t.Parallel()

	pathGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}

	withGit := t.TempDir()

	err = os.WriteFile(filepath.Join(withGit, "git"), []byte("#!/bin/sh\n"), 0o755) //nolint:gosec // executable stand-in
	if err != nil {
		t.Fatal(err)
	}

	for _, tcase := range []struct {
		name     string
		execPath string
		want     string
	}{
		{name: "exec path holds git", execPath: withGit, want: filepath.Join(withGit, "git")},
		{name: "exec path has no git", execPath: t.TempDir(), want: pathGit},
		{name: "exec path unset", execPath: "", want: pathGit},
	} {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			got, err := newGit(tcase.execPath)
			if err != nil {
				t.Fatal(err)
			}

			if got.bin != tcase.want {
				t.Errorf("bin = %q, want %q", got.bin, tcase.want)
			}
		})
	}
}

func TestWorktreeEnv(t *testing.T) {
	t.Parallel()

	environ := []string{
		"PATH=/bin",
		"GIT_DIR=/elsewhere/.git",
		"GIT_WORK_TREE=/elsewhere",
		"GIT_INDEX_FILE=/elsewhere/alt",
		"GIT_DIRECTORY=kept",
		"HOME=/home",
	}
	want := []string{
		"PATH=/bin",
		"GIT_DIRECTORY=kept",
		"HOME=/home",
		"GIT_DIR=/w/.git",
		"GIT_WORK_TREE=/w",
	}

	got := worktreeEnv(environ, "/w")
	if !slices.Equal(got, want) {
		t.Errorf("worktreeEnv = %q, want %q", got, want)
	}
}

func TestInWorktree(t *testing.T) {
	t.Parallel()

	runner, err := newGit("")
	if err != nil {
		t.Fatal(err)
	}

	got := runner.inWorktree("/w")
	if got.dir != "/w" || got.bin != runner.bin {
		t.Errorf("inWorktree(/w) = dir %q bin %q", got.dir, got.bin)
	}

	for _, want := range []string{"GIT_DIR=/w/.git", "GIT_WORK_TREE=/w"} {
		if !slices.Contains(got.env, want) {
			t.Errorf("env lacks %s", want)
		}
	}

	if runner.dir != "" || runner.env != nil {
		t.Errorf("inWorktree changed its receiver: %+v", runner)
	}
}

func TestSplitNUL(t *testing.T) {
	t.Parallel()

	for _, tcase := range []struct {
		name string
		in   string
		want []string
	}{
		{name: "empty", in: "", want: nil},
		{name: "one record", in: "a\x00", want: []string{"a"}},
		{name: "two records", in: "a\x00b\x00", want: []string{"a", "b"}},
		{name: "missing final terminator", in: "a\x00b", want: []string{"a", "b"}},
		{name: "empty record separates blocks", in: "a\x00b\x00\x00c\x00\x00", want: []string{"a", "b", "", "c", ""}},
	} {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			var got []string

			for rec := range splitNUL([]byte(tcase.in)) {
				got = append(got, string(rec))
			}

			if !slices.Equal(got, tcase.want) {
				t.Errorf("splitNUL(%q) = %q, want %q", tcase.in, got, tcase.want)
			}
		})
	}
}

func TestQueryFoldsStderrIntoError(t *testing.T) {
	t.Parallel()

	runner, err := newGit("")
	if err != nil {
		t.Fatal(err)
	}

	runner.dir = t.TempDir()
	runner.env = []string{
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(runner.dir),
		"HOME=" + runner.dir,
		"GIT_CONFIG_NOSYSTEM=1",
	}

	_, err = runner.query(t.Context(), "rev-parse", "--show-toplevel")
	if err == nil {
		t.Fatal("rev-parse outside a repository succeeded")
	}

	if !strings.Contains(err.Error(), "not a git repository") {
		t.Errorf("error does not carry git's stderr: %v", err)
	}
}

func TestQueryReturnsStdout(t *testing.T) {
	t.Parallel()

	runner, err := newGit("")
	if err != nil {
		t.Fatal(err)
	}

	out, err := runner.query(t.Context(), "--version")
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(string(out), "git version ") {
		t.Errorf("stdout = %q", out)
	}
}

func TestRunReportsExitStatus(t *testing.T) {
	t.Parallel()

	runner, err := newGit("")
	if err != nil {
		t.Fatal(err)
	}

	// "config --get" of a missing key exits 1 without output.
	err = runner.run(t.Context(), "config", "--get", "coworktree.missing")

	exit, ok := errors.AsType[*exitError](err)
	if !ok {
		t.Fatalf("err = %v, want *exitError", err)
	}

	if exit.code != 1 {
		t.Errorf("code = %d, want 1", exit.code)
	}
}

// TestRunReportsDeathBySignalAsShellStatus checks that exitError reports a
// child that a signal killed with the status a shell shows: 128 plus the signal
// number.
func TestRunReportsDeathBySignalAsShellStatus(t *testing.T) {
	t.Parallel()

	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}

	runner := git{bin: sh, dir: "", env: nil}

	for _, tcase := range []struct{ name, script string }{
		{"exit", "exit 143"},
		{"signal", "kill -s TERM $$"},
	} {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			exit, ok := errors.AsType[*exitError](runner.run(t.Context(), "-c", tcase.script))
			if !ok {
				t.Fatal("err is not an *exitError")
			}

			if exit.code != 143 {
				t.Errorf("code = %d, want 143", exit.code)
			}
		})
	}
}
