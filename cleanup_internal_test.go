//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testRepo creates a repository with one commit in a temp dir and returns a git
// that runs in it with a hermetic environment: no user config, a fixed identity.
func testRepo(t *testing.T) (git, string) {
	t.Helper()

	return testRepoWith(t)
}

// testRepoWith is testRepo with more arguments for "git init", such as
// "--object-format=sha256".
func testRepoWith(t *testing.T, initArgs ...string) (git, string) {
	t.Helper()

	root := t.TempDir()

	runner, err := newGit("")
	if err != nil {
		t.Fatal(err)
	}

	runner.dir = filepath.Join(root, "repo")
	runner.env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + root,
		"GIT_CONFIG_GLOBAL=" + filepath.Join(root, "gitconfig"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com",
		"GIT_COMMITTER_NAME=c", "GIT_COMMITTER_EMAIL=c@example.com",
	}

	err = os.MkdirAll(runner.dir, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{
		append([]string{"init", "-q", "-b", "main"}, initArgs...),
		{"commit", "-q", "--allow-empty", "-m", "first"},
	} {
		_, err = runner.query(t.Context(), args...)
		if err != nil {
			t.Fatal(err)
		}
	}

	return runner, root
}

// addJunk adds the worktree "w" on a new branch "w", without a checkout, as the
// first step of "add" does, and returns its path.
func addJunk(t *testing.T, runner git, root string) string {
	t.Helper()

	path := filepath.Join(root, "w")

	_, err := runner.query(t.Context(), "worktree", "add", "-q", "--no-checkout", "-b", "w", path)
	if err != nil {
		t.Fatal(err)
	}

	return path
}

func exists(path string) bool {
	_, err := os.Lstat(path)

	return err == nil
}

// plantLink puts a symlink in the directory path that points at a directory with
// a file in it, and returns that file. Removing path must not follow the link.
func plantLink(t *testing.T, root, path string) string {
	t.Helper()

	outside := filepath.Join(root, "outside")

	err := os.MkdirAll(outside, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	keep := filepath.Join(outside, "keep")

	err = os.WriteFile(keep, nil, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	err = os.Symlink(outside, filepath.Join(path, "link"))
	if err != nil {
		t.Fatal(err)
	}

	return keep
}

func TestRemoveWorktreeEmulatesGitCleanup(t *testing.T) {
	t.Parallel()

	runner, root := testRepo(t)
	path := addJunk(t, runner, root)

	keep := plantLink(t, root, path)

	removeWorktree(runner, path, false)

	if exists(path) {
		t.Error("worktree directory still exists")
	}

	if exists(filepath.Join(runner.dir, ".git", "worktrees", "w")) {
		t.Error("admin directory still exists")
	}

	// Git's own cleanup leaves the emptied registry behind; "git worktree
	// remove" would delete it. Its presence shows which one ran.
	entries, err := os.ReadDir(filepath.Join(runner.dir, ".git", "worktrees"))
	if err != nil || len(entries) != 0 {
		t.Errorf("worktrees directory: entries %v, err %v; want present and empty", entries, err)
	}

	if !exists(keep) {
		t.Error("removal followed a symlink out of the worktree")
	}

	out, err := runner.query(t.Context(), "branch", "--list", "w")
	if err != nil || !strings.Contains(string(out), "w") {
		t.Errorf("branch w was not kept: %q, %v", out, err)
	}
}

func TestRemoveWorktreeFallsBackToGit(t *testing.T) {
	t.Parallel()

	runner, root := testRepo(t)
	path := addJunk(t, runner, root)

	// The worktree path the caller holds is a symlink to the real directory, so
	// it is not a directory this run created.
	link := filepath.Join(root, "link")

	err := os.Symlink(path, link)
	if err != nil {
		t.Fatal(err)
	}

	removeWorktree(runner, link, false)

	if exists(path) {
		t.Error("worktree directory still exists after the fallback")
	}

	// "git worktree remove" deletes the registry once it is empty.
	if exists(filepath.Join(runner.dir, ".git", "worktrees")) {
		t.Error("the fallback did not run git worktree remove")
	}

	out, err := runner.query(t.Context(), "worktree", "list", "--porcelain")
	if err != nil || strings.Contains(string(out), "w\n") {
		t.Errorf("worktree is still registered: %q, %v", out, err)
	}
}

func TestCheckJunk(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	common := filepath.Join(root, "common")
	admin := filepath.Join(common, "worktrees", "w")
	path := filepath.Join(root, "w")
	elsewhere := filepath.Join(root, "elsewhere", "w")
	nested := filepath.Join(common, "worktrees", "w", "x")
	file := filepath.Join(root, "file")
	adminLink := filepath.Join(common, "worktrees", "link")
	pathLink := filepath.Join(root, "link")

	for _, dir := range []string{admin, path, elsewhere, nested} {
		err := os.MkdirAll(dir, 0o750)
		if err != nil {
			t.Fatal(err)
		}
	}

	err := os.WriteFile(file, nil, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	for link, target := range map[string]string{adminLink: admin, pathLink: path} {
		err = os.Symlink(target, link)
		if err != nil {
			t.Fatal(err)
		}
	}

	for _, tcase := range []struct {
		name  string
		admin string
		path  string
		ok    bool
	}{
		{name: "both directories are what add made", admin: admin, path: path, ok: true},
		{name: "admin directory outside worktrees", admin: elsewhere, path: path, ok: false},
		{name: "admin directory below another directory", admin: nested, path: path, ok: false},
		{name: "admin directory is a symlink", admin: adminLink, path: path, ok: false},
		{name: "admin directory is a file", admin: file, path: path, ok: false},
		{name: "admin directory is missing", admin: filepath.Join(common, "worktrees", "none"), path: path, ok: false},
		{name: "worktree directory is a symlink", admin: admin, path: pathLink, ok: false},
		{name: "worktree directory is a file", admin: admin, path: file, ok: false},
		{name: "worktree directory is missing", admin: admin, path: filepath.Join(root, "none"), ok: false},
	} {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			err := checkJunk(tcase.admin, common, tcase.path)
			if (err == nil) != tcase.ok {
				t.Errorf("checkJunk error = %v, want ok = %v", err, tcase.ok)
			}
		})
	}
}

func TestRemoveWorktreeKeepsDirectoryReachedThroughLink(t *testing.T) {
	t.Parallel()

	runner, root := testRepo(t)
	path := addJunk(t, runner, root)
	keep := plantLink(t, root, path)

	err := os.WriteFile(filepath.Join(path, "file"), nil, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	removeWorktree(runner, path, true)

	entries, err := os.ReadDir(path)
	if err != nil || len(entries) != 0 {
		t.Errorf("worktree directory: entries %v, err %v; want present and empty", entries, err)
	}

	if exists(filepath.Join(runner.dir, ".git", "worktrees", "w")) {
		t.Error("admin directory still exists")
	}

	if !exists(keep) {
		t.Error("removal followed a symlink out of the worktree")
	}
}
