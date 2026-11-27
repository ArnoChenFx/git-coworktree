package main_test

import (
	"fmt"
	"os"
	"testing"
)

// A setup builds one deterministic repository state in a sandbox. Identity and
// dates are fixed, so two sandboxes get the same OIDs.

const (
	perm644 os.FileMode = 0o644
	perm755 os.FileMode = 0o755
)

// setupBasic creates "repo" with a commit on main, and a branch "other" that
// differs from it in every way a checkout has to reproduce: modified, added and
// removed files, flipped exec bits, and file/symlink and file/directory swaps.
func setupBasic(t *testing.T, sbx *sandbox) {
	t.Helper()

	sbx.git(t, ".", "init", "-q", "-b", "main", "repo")
	sbx.write(t, "repo/a.txt", "a\n", perm644)
	sbx.write(t, "repo/dir/b.txt", "b\n", perm644)
	sbx.write(t, "repo/bin/run.sh", "#!/bin/sh\n", perm755)
	sbx.symlink(t, "repo/link", "a.txt")
	sbx.write(t, "repo/swap", "regular, then symlink\n", perm644)
	sbx.symlink(t, "repo/sym2", "a.txt")
	sbx.write(t, "repo/thing", "file, then directory\n", perm644)
	sbx.write(t, "repo/dir2/x", "directory, then file\n", perm644)
	sbx.write(t, "repo/flip.txt", "gains exec\n", perm644)
	sbx.write(t, "repo/flip.sh", "#!/bin/sh\n", perm755)
	sbx.write(t, "repo/gone.txt", "removed\n", perm644)
	sbx.write(t, "repo/café/ünï.txt", "unicode\n", perm644)
	sbx.write(t, "repo/.gitignore", "ignored.log\nbuild/\n", perm644)
	sbx.git(t, "repo", "add", "-A")
	sbx.git(t, "repo", "commit", "-q", "-m", "main")

	sbx.git(t, "repo", "checkout", "-q", "-b", "other")
	sbx.write(t, "repo/a.txt", "a, modified\n", perm644)
	sbx.remove(t, "repo/dir/b.txt")
	sbx.write(t, "repo/new/c.txt", "added\n", perm644)
	sbx.remove(t, "repo/swap")
	sbx.symlink(t, "repo/swap", "a.txt")
	sbx.remove(t, "repo/sym2")
	sbx.write(t, "repo/sym2", "now a regular file\n", perm644)
	sbx.remove(t, "repo/thing")
	sbx.write(t, "repo/thing/x", "inside\n", perm644)
	sbx.remove(t, "repo/dir2")
	sbx.write(t, "repo/dir2", "now a file\n", perm644)
	sbx.write(t, "repo/flip.txt", "gains exec\n", perm755)
	sbx.write(t, "repo/flip.sh", "#!/bin/sh\n", perm644)
	sbx.remove(t, "repo/gone.txt")
	sbx.git(t, "repo", "add", "-A")
	sbx.git(t, "repo", "commit", "-q", "-m", "other")
	sbx.git(t, "repo", "checkout", "-q", "main")
}

// setupDirty adds to setupBasic everything a worktree must not inherit: an
// unstaged change, a staged change, a staged new file, an untracked file and
// ignored files.
func setupDirty(t *testing.T, sbx *sandbox) {
	t.Helper()

	setupBasic(t, sbx)

	sbx.write(t, "repo/a.txt", "unstaged\n", perm644)
	sbx.write(t, "repo/dir/b.txt", "staged\n", perm644)
	sbx.git(t, "repo", "add", "dir/b.txt")
	sbx.write(t, "repo/staged-new.txt", "new\n", perm644)
	sbx.git(t, "repo", "add", "staged-new.txt")
	sbx.write(t, "repo/untracked.txt", "untracked\n", perm644)
	sbx.write(t, "repo/ignored.log", "ignored\n", perm644)
	sbx.write(t, "repo/build/out.o", "ignored\n", perm644)
}

// setupLinked adds to setupBasic a linked worktree "w", and a registered one,
// "gone", whose directory is deleted.
func setupLinked(t *testing.T, sbx *sandbox) {
	t.Helper()

	setupBasic(t, sbx)
	sbx.git(t, "repo", "worktree", "add", "-q", "-b", "wb", "../w")
	sbx.git(t, "repo", "worktree", "add", "-q", "-b", "gb", "../gone")
	sbx.remove(t, "gone")
}

// setupBare clones setupBasic's repository bare, as "bare", and links a
// worktree "lw" to it. The clone has no hooks of its own.
func setupBare(t *testing.T, sbx *sandbox) {
	t.Helper()

	setupBasic(t, sbx)
	sbx.git(t, ".", "clone", "-q", "--bare", "repo", "bare")
	sbx.git(t, "bare", "worktree", "add", "-q", "-b", "lwb", "../lw")
}

// setupRemote adds to setupBasic a remote "origin" with fetched branches,
// including "origin/remoteonly", which has no local branch.
func setupRemote(t *testing.T, sbx *sandbox) {
	t.Helper()

	setupBasic(t, sbx)
	sbx.git(t, "repo", "branch", "remoteonly", "main")
	sbx.git(t, ".", "clone", "-q", "--bare", "repo", "origin.git")
	sbx.git(t, "repo", "remote", "add", "origin", "../origin.git")
	sbx.git(t, "repo", "fetch", "-q", "origin")
	sbx.git(t, "repo", "branch", "-q", "-D", "remoteonly")
}

// setupEmpty creates an empty repository: no commit, no branch.
func setupEmpty(t *testing.T, sbx *sandbox) {
	t.Helper()

	sbx.git(t, ".", "init", "-q", "-b", "main", "repo")
}

// setupBadFilter adds to setupBasic a required smudge filter that fails, so that
// the checkout of any worktree fails. The filter itself is configured per
// command, with -c, so the source is unaffected.
func setupBadFilter(t *testing.T, sbx *sandbox) {
	t.Helper()

	setupBasic(t, sbx)
	sbx.write(t, "repo/.gitattributes", "a.txt filter=bad\n", perm644)
	sbx.git(t, "repo", "add", ".gitattributes")
	sbx.git(t, "repo", "commit", "-q", "-m", "attributes")
}

// hookScript returns a post-checkout hook that logs its working directory,
// arguments and tag to hook.log, its environment to hook-env.log, prints a line,
// and exits with code. The tag tells hooks of different checkouts apart. The
// logs go to logDir. A hook that a commit contains must not name the sandbox, or
// the two sandboxes would commit different blobs, so it passes "..", which is
// the sandbox when the hook runs in a worktree directly below it.
func hookScript(logDir, tag string, code int) string {
	return fmt.Sprintf(`#!/bin/sh
{ echo "hook=%[3]s"; echo "cwd=$(pwd -P)"; echo "argv=$*"; } >> %[1]s/hook.log
env | grep '^GIT_' | grep -v '^GIT_\(AUTHOR\|COMMITTER\|TERMINAL\|EXEC\)' |
  grep -v '^GIT_CONFIG_\(GLOBAL\|NOSYSTEM\)' | sort > %[1]s/hook-env.log
echo "post-checkout %[3]s ran"
exit %[2]d
`, logDir, code, tag)
}

// installHook writes an executable hook at path, relative to the sandbox root.
func installHook(t *testing.T, sbx *sandbox, rel, script string) {
	t.Helper()

	sbx.write(t, rel, script, perm755)
}

// withHook returns a setup that runs setup, then installs a post-checkout hook
// in "repo" that exits with code.
func withHook(setup func(*testing.T, *sandbox), code int) func(*testing.T, *sandbox) {
	return func(t *testing.T, sbx *sandbox) {
		t.Helper()

		setup(t, sbx)
		installHook(t, sbx, "repo/.git/hooks/post-checkout", hookScript(sbx.root, "git", code))
	}
}

// setupHusky is setupBasic with core.hooksPath set to a relative, ignored
// directory that holds the hook, the way husky v9 sets up its hooks. The
// directory is not part of any commit, so a new worktree doesn't have it.
func setupHusky(t *testing.T, sbx *sandbox) {
	t.Helper()

	setupHuskyDir(t, sbx)
	sbx.git(t, "repo", "config", "core.hooksPath", ".husky/_")
}

// setupHuskyDir is setupBasic with the ignored hook directory of setupHusky, but
// without core.hooksPath.
func setupHuskyDir(t *testing.T, sbx *sandbox) {
	t.Helper()

	setupBasic(t, sbx)
	sbx.write(t, "repo/.husky/_/.gitignore", "*\n", perm644)
	installHook(t, sbx, "repo/.husky/_/post-checkout", hookScript(sbx.root, "husky", 0))
}

// setupTrackedHooks is setupBasic with core.hooksPath set to ".githooks", a
// tracked directory whose post-checkout hook differs between main and other.
func setupTrackedHooks(t *testing.T, sbx *sandbox) {
	t.Helper()

	setupBasic(t, sbx)

	for _, branch := range []string{"other", "main"} {
		sbx.git(t, "repo", "checkout", "-q", branch)
		installHook(t, sbx, "repo/.githooks/post-checkout", hookScript("..", "tracked-"+branch, 0))
		sbx.git(t, "repo", "add", ".githooks")
		sbx.git(t, "repo", "commit", "-q", "-m", "hook on "+branch)
	}

	sbx.git(t, "repo", "config", "core.hooksPath", ".githooks")
}

// setupSparse is setupBasic with a cone-mode sparse checkout of "dir".
func setupSparse(t *testing.T, sbx *sandbox) {
	t.Helper()

	setupBasic(t, sbx)
	sbx.git(t, "repo", "sparse-checkout", "set", "--cone", "dir")
}

// setupSubmodule is setupBasic with a submodule at vendor/sub.
func setupSubmodule(t *testing.T, sbx *sandbox) {
	t.Helper()

	setupBasic(t, sbx)
	sbx.git(t, ".", "init", "-q", "-b", "main", "sub")
	sbx.write(t, "sub/s.txt", "s\n", perm644)
	sbx.git(t, "sub", "add", "s.txt")
	sbx.git(t, "sub", "commit", "-q", "-m", "sub")
	sbx.git(t, "repo", "-c", "protocol.file.allow=always", "submodule", "add", "-q", "../sub", "vendor/sub")
	sbx.git(t, "repo", "commit", "-q", "-m", "add submodule")
}

// setupSymlinkTarget is setupBadFilter plus "lnk", a symlink to an existing
// empty directory "target", both beside the repository.
func setupSymlinkTarget(t *testing.T, sbx *sandbox) {
	t.Helper()

	setupBadFilter(t, sbx)

	err := os.MkdirAll(sbx.path("target"), 0o750)
	if err != nil {
		t.Fatal(err)
	}

	sbx.symlink(t, "lnk", "target")
}
