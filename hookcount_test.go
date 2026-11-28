package main_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"testing"
)

// indexHookLog is the file below the sandbox root where the post-index-change hook
// of withIndexHook logs its calls, one line each.
const indexHookLog = "index-hook.log"

// withIndexHook returns a setup that runs setup, then installs an executable
// post-index-change hook in "repo".
func withIndexHook(setup func(*testing.T, *sandbox)) func(*testing.T, *sandbox) {
	return func(t *testing.T, sbx *sandbox) {
		t.Helper()

		setup(t, sbx)
		installHook(t, sbx, "repo/.git/hooks/post-index-change",
			fmt.Sprintf("#!/bin/sh\necho \"post-index-change $*\" >> %s/%s\n", sbx.root, indexHookLog))
	}
}

// indexHookRuns returns how many times the hook of withIndexHook ran in the sandbox.
func indexHookRuns(t *testing.T, sbx *sandbox) int {
	t.Helper()

	log, err := os.ReadFile(sbx.path(indexHookLog))
	if errors.Is(err, fs.ErrNotExist) {
		return 0
	}

	if err != nil {
		t.Fatal(err)
	}

	return strings.Count(string(log), "\n")
}

// changedBranch is the branch of setupNoOverlap whose files all differ from main's.
const changedBranch = "changed"

// setupNoOverlap makes changedBranch a commit that changes every file of main, so
// that no file of the source is one that changedBranch has unchanged.
func setupNoOverlap(t *testing.T, sbx *sandbox) {
	t.Helper()

	sbx.git(t, ".", "init", "-q", "-b", "main", "repo")
	sbx.write(t, "repo/a.txt", "a\n", perm644)
	sbx.write(t, "repo/dir/b.txt", "b\n", perm644)
	commitAll(t, sbx, "main")

	sbx.git(t, "repo", "checkout", "-q", "-b", changedBranch)
	sbx.write(t, "repo/a.txt", "a, changed\n", perm644)
	sbx.write(t, "repo/dir/b.txt", "b, changed\n", perm644)
	commitAll(t, sbx, changedBranch)
	sbx.git(t, "repo", "checkout", "-q", "main")
}

// nativeIndexHookRuns is how often "git worktree add" runs the post-index-change
// hook in every case below: the "reset --hard" that ends it writes the index once.
const nativeIndexHookRuns = 1

// TestAddRunsThePostIndexChangeHook counts the runs of a post-index-change hook
// for "git worktree add" and for "git coworktree add" in identical repositories,
// and requires the counts that the README gives under "Differences from `git
// worktree add`". Each command runs in a sandbox of its own, so each hook log
// counts one command.
func TestAddRunsThePostIndexChangeHook(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		setup func(*testing.T, *sandbox)
		args  []string
		pre   []string
		// want is how often coworktree runs the hook.
		want int
	}{
		// read-tree, update-index and reset.
		{"clones recorded by update-index", setupBasic, []string{pathW}, nil, 3},
		// check-attr finds a conversion on every file, so nothing is cloned and
		// update-index doesn't run: read-tree and reset.
		{"files found, none cloned", withAttributes("* text eol=crlf", nil), []string{pathW}, nil, 2},
		// No file of the source is one that the commit has, and read-tree still runs
		// before that is known: read-tree and reset.
		{"no file to clone", setupNoOverlap, []string{"-d", pathW, changedBranch}, nil, 2},
		// A checkout that converts to CRLF isn't seeded: reset only.
		{"not seeded", setupBasic, []string{pathW}, []string{"-c", "core.autocrlf=true"}, 1},
	}

	for _, tcase := range cases {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			scen := addScenario(tcase.name, withIndexHook(tcase.setup), tcase.args...).withPre(tcase.pre...)
			native, ours := newSandbox(t, "A"), newSandbox(t, "B")

			scen.setup(t, native)
			scen.setup(t, ours)

			if !canClone(t, ours.root) {
				t.Skipf("%s can't clone files, so add seeds nothing", ours.root)
			}

			for _, run := range []struct {
				sbx  *sandbox
				sub  string
				want int
			}{{native, subWorktree, nativeIndexHookRuns}, {ours, "coworktree", tcase.want}} {
				got := scen.run(t, run.sbx, run.sub)
				if got.code != 0 {
					t.Fatalf("git %s add failed: %+v", run.sub, got)
				}

				if runs := indexHookRuns(t, run.sbx); runs != run.want {
					t.Errorf("git %s add ran the post-index-change hook %d times, want %d", run.sub, runs, run.want)
				}
			}
		})
	}
}
