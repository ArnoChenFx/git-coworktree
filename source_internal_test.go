//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const gitBin = "git"

// inherit returns a git that inherits the working directory and environment.
func inherit() git {
	return git{bin: gitBin, dir: "", env: nil}
}

// recordedIn returns recorded with /p rewritten to root, after creating the
// directories of the named worktrees.
func recordedIn(t *testing.T, recorded, root string, existing ...string) string {
	t.Helper()

	for _, name := range existing {
		err := os.MkdirAll(filepath.Join(root, name), 0o750)
		if err != nil {
			t.Fatal(err)
		}
	}

	return strings.ReplaceAll(recorded, "/p/", root+"/")
}

// sourceCase is one selectSource call over recorded output. existing names the
// directories that exist, created the new worktree (the last one listed), and
// want the expected source, empty for none.
type sourceCase struct {
	name     string
	recorded string
	existing []string
	created  string
	head     string
	want     string
}

func sourceCases() []sourceCase {
	all := []string{"r", "w1", "w2", "w3"}
	bare := []string{"bare.git", "bw"}

	return []sourceCase{
		{"same HEAD wins over listing order", recordedLinked, all, "w3", headOlder, "w1"},
		{"same HEAD skips earlier worktrees", recordedLinked, all, "w3", headNew, "r"},
		{"first listed when no HEAD matches", recordedLinked, all, "w3", "0123", "r"},
		{"prunable and missing worktrees are skipped", recordedLinked, []string{"gone", "w2", "w3"}, "w3", "0123", "w2"},
		{"bare repository falls back to a linked worktree", recordedBare, bare, "new", headNew, "bw"},
		{"the new worktree is never its own source", recordedBare, bare, "bw", headNew, ""},
		{"nothing usable", recordedLinked, []string{"w3"}, "w3", headNew, ""},
	}
}

func TestSelectSource(t *testing.T) {
	t.Parallel()

	for _, tcase := range sourceCases() {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			list := parseWorktrees([]byte(recordedIn(t, tcase.recorded, root, tcase.existing...)))

			created := worktree{path: filepath.Join(root, tcase.created), head: tcase.head, bare: false, prunable: false}

			got, ok := selectSource(inherit(), "", list, created)
			if ok != (tcase.want != "") {
				t.Fatalf("selectSource found = %v, want %v", ok, tcase.want != "")
			}

			if want := filepath.Join(root, tcase.want); ok && got.root != want {
				t.Errorf("source root = %q, want %q", got.root, want)
			}
		})
	}
}

func TestSelectSourceTopLevelKeepsUserEnv(t *testing.T) {
	t.Parallel()

	base := git{bin: gitBin, dir: "/cwd", env: nil}

	got, ok := selectSource(base, "/top", nil, worktree{path: "/new", head: "", bare: false, prunable: false})
	if !ok {
		t.Fatal("no source for a toplevel")
	}

	if got.root != "/top" || got.git.dir != "/top" || got.git.env != nil {
		t.Errorf("toplevel source = root %q dir %q env %q; want /top, /top and the inherited env",
			got.root, got.git.dir, got.git.env)
	}
}

func TestSelectSourceTopLevelKeepsARelativeGitDir(t *testing.T) {
	t.Parallel()

	repo := t.TempDir()
	sub := filepath.Join(repo, "sub")

	err := os.Mkdir(sub, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	_, err = inherit().query(t.Context(), "init", "-q", repo)
	if err != nil {
		t.Fatal(err)
	}

	// The user runs in sub, with paths that are relative to sub. The source's
	// commands run in the toplevel and must still find the same repository.
	user := git{bin: gitBin, dir: sub, env: append(os.Environ(), "GIT_DIR=../.git", "GIT_WORK_TREE=..")}

	src, ok := selectSource(user, repo, nil, worktree{path: "", head: "", bare: false, prunable: false})
	if !ok {
		t.Fatal("no source for a toplevel")
	}

	out, err := src.git.query(t.Context(), "rev-parse", "--absolute-git-dir", "--show-toplevel")
	if err != nil {
		t.Fatal(err)
	}

	got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(got) != 2 || !sameDir(got[0], filepath.Join(repo, ".git")) || !sameDir(got[1], repo) {
		t.Errorf("the source's git finds %q, want %s/.git and %s", got, repo, repo)
	}
}

func TestSelectSourceFallbackOverridesUserEnv(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	list := parseWorktrees([]byte(recordedIn(t, recordedBare, root, "bare.git", "bw")))
	created := worktree{path: filepath.Join(root, "new"), head: headNew, bare: false, prunable: false}

	got, ok := selectSource(inherit(), "", list, created)
	if !ok {
		t.Fatal("no source")
	}

	linked := filepath.Join(root, "bw")
	if got.git.dir != linked {
		t.Errorf("dir = %q, want %q", got.git.dir, linked)
	}

	// A GIT_DIR or GIT_WORK_TREE from the user's environment must not survive.
	for key, want := range map[string]string{"GIT_DIR": filepath.Join(linked, ".git"), "GIT_WORK_TREE": linked} {
		var all []string

		for _, kv := range got.git.env {
			if strings.HasPrefix(kv, key+"=") {
				all = append(all, kv)
			}
		}

		if !slices.Equal(all, []string{key + "=" + want}) {
			t.Errorf("env %s = %q, want exactly %q", key, all, want)
		}
	}
}
