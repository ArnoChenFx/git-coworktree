//go:build !windows

package main_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix" //nolint:depguard // x/sys is a declared dependency; the tests create a FIFO.
)

// includeHelperEnv and includeModeEnv mirror the constants of
// include_helper_internal_test.go, which runs this test binary as a helper.
const (
	includeHelperEnv = "GIT_COWORKTREE_TEST_INCLUDE_HELPER"
	includeModeEnv   = "GIT_COWORKTREE_TEST_INCLUDE_MODE"
)

// Strings that the tests below write more than once.
const (
	incEnv        = ".env"
	incCmd        = "coworktree"
	incAdd        = "add"
	incInclude    = "include"
	incUsage      = "usage: git coworktree include [-h] <path>"
	incIsTarget   = "the source worktree is the target"
	incSkipEnv    = "notice: .worktreeinclude: skipped .env: destination exists"
	incTrackedEnv = "tracked env\n"
	incTempPrefix = ".coworktree-"
	incModulePath = "node_modules/pkg/index.js"
)

// The files of setupInclude's source, with the content that the tests expect.
const (
	envContent    = "secret\n"
	keepContent   = "keep\n"
	localContent  = "local\n"
	moduleContent = "module\n"
	cacheBinBytes = "cache\n"
	secretContent = "top secret\n"
)

// setupInclude builds a repository whose source worktree has ignored files, and
// an include file. The git listings of it match the test repository of the plan
// (the selection matrix):
//
//	ignored:  .env .env.local build/ cache/keep.dat config/local.json node_modules/ vendor/
//	listed:   .env cache/ config/local.json node_modules/ notignored.txt vendor/
//	selected: .env cache/keep.dat config/local.json node_modules/ vendor/
//
// Branch "other" tracks .env and vendor/README, which the source ignores, so
// that adding a worktree at "other" meets destinations that exist.
func setupInclude(t *testing.T, sbx *sandbox) {
	t.Helper()

	setupBasic(t, sbx)

	sbx.git(t, repoDir, "checkout", "-q", "other")
	sbx.write(t, "repo/vendor/README", "tracked by other\n", perm644)
	sbx.write(t, "repo/.env", incTrackedEnv, perm644)
	sbx.git(t, repoDir, "add", "-f", "vendor/README", incEnv)
	sbx.git(t, repoDir, "commit", "-q", "-m", "other tracks ignored paths")
	sbx.git(t, repoDir, "checkout", "-q", "main")

	sbx.write(t, "repo/.gitignore",
		"ignored.log\nbuild/\n.env*\ncache/keep.dat\nconfig/local.json\nnode_modules/\nvendor/\n", perm644)
	sbx.write(t, "repo/config/base.json", "base\n", perm644)
	sbx.git(t, repoDir, "add", ".gitignore", "config/base.json")
	sbx.git(t, repoDir, "commit", "-q", "-m", "include")

	sbx.write(t, "repo/.env", envContent, 0o600)
	sbx.write(t, "repo/.env.local", "not listed\n", perm644)
	sbx.write(t, "repo/build/out.o", "not listed\n", perm644)
	sbx.write(t, "repo/cache/keep.dat", keepContent, perm644)
	sbx.write(t, "repo/cache/skip.tmp", "listed, not ignored\n", perm644)
	sbx.write(t, "repo/config/local.json", localContent, perm644)
	sbx.write(t, "repo/node_modules/pkg/index.js", moduleContent, perm755)
	sbx.write(t, "repo/vendor/cache.bin", cacheBinBytes, perm644)
	sbx.write(t, "repo/notignored.txt", "listed, not ignored\n", perm644)
	sbx.write(t, "outside/secret", secretContent, perm644)

	// A clone keeps a symlink as a symlink, whatever it points to.
	sbx.symlink(t, "repo/node_modules/pkg/link", sbx.path("outside/secret"))
	sbx.symlink(t, "repo/node_modules/pkg/dangling", "nowhere")

	sbx.write(t, "repo/.worktreeinclude",
		".env\ncache/\nconfig/local.json\nnode_modules/\nnotignored.txt\nvendor/\n", perm644)

	// An old file makes a copy's preserved mtime visible.
	old := time.Date(2001, time.February, 3, 4, 5, 6, 0, time.UTC)

	err := os.Chtimes(sbx.path("repo/.env"), old, old)
	if err != nil {
		t.Fatal(err)
	}
}

// includedPaths are what "git coworktree add" and "include" place from
// setupInclude's source when nothing is in the way, with their content.
func includedPaths() map[string]string {
	return map[string]string{
		incEnv:              envContent,
		"cache/keep.dat":    keepContent,
		"config/local.json": localContent,
		incModulePath:       moduleContent,
		"vendor/cache.bin":  cacheBinBytes,
	}
}

// includedBytes is the number of data bytes in includedPaths.
func includedBytes() int {
	var size int

	for _, content := range includedPaths() {
		size += len(content)
	}

	return size
}

// notIncluded are paths of the source that no include places.
func notIncluded() []string {
	return []string{".env.local", "build", "cache/skip.tmp", "notignored.txt", "ignored.log"}
}

// sbxRun runs "git <args>" in dir below the sandbox and returns the result.
func sbxRun(t *testing.T, sbx *sandbox, dir string, args ...string) result {
	t.Helper()

	return execIn(t, sbx.path(dir), sbx.env, "git", args...)
}

// coworktree runs "git coworktree <args>" in dir below the sandbox.
func coworktree(t *testing.T, sbx *sandbox, dir string, args ...string) result {
	t.Helper()

	return sbxRun(t, sbx, dir, slices.Concat([]string{incCmd}, args)...)
}

// noticeLines returns the lines of stderr that the include step printed, in
// order.
func noticeLines(stderr string) []string {
	var lines []string

	for line := range strings.Lines(stderr) {
		line = strings.TrimSuffix(line, "\n")
		if strings.HasPrefix(line, "notice: .worktreeinclude:") || strings.HasPrefix(line, "warning: .worktreeinclude:") {
			lines = append(lines, line)
		}
	}

	return lines
}

// fileAt returns the content of rel below the sandbox, or the error text.
func fileAt(sbx *sandbox, rel string) string {
	data, err := os.ReadFile(sbx.path(rel))
	if err != nil {
		return err.Error()
	}

	return string(data)
}

// requireOK fails the test unless the command exited with status 0.
func requireOK(t *testing.T, what string, res result) {
	t.Helper()

	if res.status() != 0 {
		t.Fatalf("%s: status %d\nstdout: %s\nstderr: %s", what, res.status(), res.stdout, res.stderr)
	}
}

// exists reports whether rel below the sandbox exists, without following a
// symlink.
func exists(sbx *sandbox, rel string) bool {
	_, err := os.Lstat(sbx.path(rel))

	return !errors.Is(err, fs.ErrNotExist)
}

// leftovers returns the temporary entries below the sandbox's rel.
func leftovers(t *testing.T, sbx *sandbox, rel string) []string {
	t.Helper()

	var found []string

	err := filepath.WalkDir(sbx.path(rel), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if strings.HasPrefix(entry.Name(), incTempPrefix) {
			found = append(found, path)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return found
}

func TestIncludeSelectionMatrix(t *testing.T) {
	t.Parallel()

	sbx := newSandbox(t, "A")
	setupInclude(t, sbx)

	res := coworktree(t, sbx, repoDir, incAdd, "-b", "w", pathW)
	requireOK(t, incAdd, res)

	for rel, want := range includedPaths() {
		if got := fileAt(sbx, "w/"+rel); got != want {
			t.Errorf("w/%s = %q, want %q", rel, got, want)
		}
	}

	for _, rel := range notIncluded() {
		if exists(sbx, "w/"+rel) {
			t.Errorf("w/%s was placed", rel)
		}
	}

	// A clone and a copy keep the source's mode.
	info, err := os.Lstat(sbx.path("w/.env"))
	if err != nil {
		t.Fatal(err)
	}

	if info.Mode().Perm() != 0o600 {
		t.Errorf(".env mode = %v, want 0600", info.Mode().Perm())
	}

	want := copyNoticesOf(t, sbx, len(includedPaths()), includedBytes())
	if lines := noticeLines(res.stderr); !slices.Equal(lines, want) {
		t.Errorf("a plain placement printed %q, want %q", lines, want)
	}

	// The source stays as it was.
	if got := fileAt(sbx, "repo/.env"); got != envContent {
		t.Errorf("source .env = %q", got)
	}
}

func TestIncludeKeepsSymlinksInsideDirectories(t *testing.T) {
	t.Parallel()

	sbx := newSandbox(t, "A")
	setupInclude(t, sbx)

	requireOK(t, incAdd, coworktree(t, sbx, repoDir, incAdd, "-b", "w", pathW))

	for rel, want := range map[string]string{
		"node_modules/pkg/link":     sbx.path("outside/secret"),
		"node_modules/pkg/dangling": "nowhere",
	} {
		got, err := os.Readlink(sbx.path("w/" + rel))
		if err != nil || got != want {
			t.Errorf("w/%s -> %q, %v; want a symlink to %q", rel, got, err, want)
		}
	}

	// The link's target isn't copied next to it, or anywhere in the worktree.
	for _, rel := range []string{"secret", "node_modules/secret", "node_modules/pkg/secret"} {
		if exists(sbx, "w/"+rel) {
			t.Errorf("w/%s exists: a symlink was followed", rel)
		}
	}
}

// includeParityCases are the commands whose includes must be the same whether
// "add" or "include" applies them.
func includeParityCases() map[string][]string {
	return map[string][]string{
		"new branch":                {"-b", "w", pathW},
		"a commit that tracks some": {pathW, "other"},
		"detached":                  {"--detach", pathW},
	}
}

func TestIncludeParityWithAdd(t *testing.T) {
	t.Parallel()

	for name, args := range includeParityCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			viaAdd := newSandbox(t, "A")
			viaInclude := newSandbox(t, "B")

			setupInclude(t, viaAdd)
			setupInclude(t, viaInclude)

			added := coworktree(t, viaAdd, repoDir, slices.Concat([]string{incAdd}, args)...)
			requireOK(t, "coworktree add", added)

			requireOK(t, "worktree add", sbxRun(t, viaInclude, repoDir, slices.Concat([]string{"worktree", incAdd}, args)...))

			included := coworktree(t, viaInclude, repoDir, incInclude, pathW)
			requireOK(t, "coworktree include", included)

			toA := viaInclude.rewriteTo(viaAdd)

			diff(t, "worktree files",
				walk(t, viaAdd.path("w"), func(s string) string { return s }, ".git"),
				walk(t, viaInclude.path("w"), toA, ".git"))

			diff(t, "notices", strings.Join(noticeLines(added.stderr), "\n"),
				toA(strings.Join(noticeLines(included.stderr), "\n")))
		})
	}
}

func TestIncludeSkipsExistingDestinations(t *testing.T) {
	t.Parallel()

	sbx := newSandbox(t, "A")
	setupInclude(t, sbx)

	// "other" tracks .env and vendor/README: both destinations exist. It predates
	// config/, which the source tracks, so that directory has no home in it.
	res := coworktree(t, sbx, repoDir, incAdd, pathW, "other")
	requireOK(t, incAdd, res)

	want := []string{
		incSkipEnv,
		"notice: .worktreeinclude: skipped config/local.json: config/ is tracked",
		"notice: .worktreeinclude: skipped vendor/: destination exists",
	}

	// cache/keep.dat and node_modules/ are placed.
	want = slices.Concat(want, copyNoticesOf(t, sbx, 2, len(keepContent)+len(moduleContent)))
	if got := noticeLines(res.stderr); !slices.Equal(got, want) {
		t.Errorf("notices = %q, want %q", got, want)
	}

	if got := fileAt(sbx, "w/.env"); got != incTrackedEnv {
		t.Errorf("w/.env = %q: an existing file was overwritten", got)
	}

	// The directory is skipped whole: nothing merges into it.
	if exists(sbx, "w/vendor/cache.bin") {
		t.Error("vendor/cache.bin was merged into a directory that exists")
	}

	if got := fileAt(sbx, "w/vendor/README"); got != "tracked by other\n" {
		t.Errorf("w/vendor/README = %q", got)
	}

	// Everything else is placed.
	if got := fileAt(sbx, "w/node_modules/pkg/index.js"); got != moduleContent {
		t.Errorf("w/node_modules/pkg/index.js = %q", got)
	}
}

func TestIncludeSecondRunPlacesNothingNew(t *testing.T) {
	t.Parallel()

	sbx := newSandbox(t, "A")
	setupInclude(t, sbx)

	requireOK(t, incAdd, coworktree(t, sbx, repoDir, incAdd, "-b", "w", pathW))

	same := func(s string) string { return s }
	before := walk(t, sbx.path("w"), same, ".git")

	// From a subdirectory, with the path relative to it: the source is still the
	// worktree the command runs in.
	res := coworktree(t, sbx, "repo/dir", incInclude, "../../w")
	requireOK(t, incInclude, res)

	want := []string{
		incSkipEnv,
		"notice: .worktreeinclude: skipped cache/keep.dat: destination exists",
		"notice: .worktreeinclude: skipped config/local.json: destination exists",
		"notice: .worktreeinclude: skipped node_modules/: destination exists",
		"notice: .worktreeinclude: skipped vendor/: destination exists",
	}
	if got := noticeLines(res.stderr); !slices.Equal(got, want) {
		t.Errorf("notices = %q, want %q", got, want)
	}

	diff(t, "worktree files", before, walk(t, sbx.path("w"), same, ".git"))
}

func TestIncludeErrors(t *testing.T) {
	t.Parallel()

	sbx := newSandbox(t, "A")
	setupInclude(t, sbx)

	sbx.git(t, repoDir, "worktree", incAdd, "-q", "-b", "w", pathW)
	sbx.write(t, "plain/file", "not a worktree\n", perm644)

	tests := []struct {
		name string
		dir  string
		args []string
		want string
	}{
		{"not a registered worktree", repoDir, []string{"../plain"}, "not a registered worktree"},
		{"the source itself", repoDir, []string{"."}, incIsTarget},
		{"the source from a subdirectory", "repo/dir", []string{".."}, incIsTarget},
		{"the target itself", "w", []string{"."}, incIsTarget},
		{"a path that doesn't exist", repoDir, []string{"../nonexistent"}, "no such file or directory"},
		{"no path", repoDir, nil, incUsage},
		{"two paths", repoDir, []string{pathW, pathW}, incUsage},
		{"an unknown option", repoDir, []string{"--frobnicate", pathW}, incUsage},
	}

	for _, tcase := range tests {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			res := coworktree(t, sbx, tcase.dir, slices.Concat([]string{incInclude}, tcase.args)...)
			if res.status() == 0 {
				t.Errorf("status 0, want an error\nstderr: %s", res.stderr)
			}

			if !strings.Contains(res.stderr, tcase.want) {
				t.Errorf("stderr = %q, want it to contain %q", res.stderr, tcase.want)
			}

			if res.stdout != "" {
				t.Errorf("stdout = %q, want nothing", res.stdout)
			}
		})
	}

	// The subtests run in parallel and finish before the test does: nothing they
	// ran placed a file.
	t.Cleanup(func() {
		if exists(sbx, "w/.env") || exists(sbx, "plain/.env") {
			t.Error("a failed include placed files")
		}
	})
}

func TestIncludeHelp(t *testing.T) {
	t.Parallel()

	sbx := newSandbox(t, "A")
	setupInclude(t, sbx)

	for _, flag := range []string{"-h", "--help"} {
		res := coworktree(t, sbx, repoDir, incInclude, flag)
		requireOK(t, flag, res)

		if !strings.HasPrefix(res.stdout, incUsage+"\n") || res.stderr != "" {
			t.Errorf("%s: stdout %q, stderr %q", flag, res.stdout, res.stderr)
		}
	}
}

func TestIncludeIsOptIn(t *testing.T) {
	t.Parallel()

	sbx := newSandbox(t, "A")
	setupInclude(t, sbx)
	sbx.remove(t, "repo/.worktreeinclude")

	res := coworktree(t, sbx, repoDir, incAdd, "-b", "w", pathW)
	requireOK(t, incAdd, res)

	if exists(sbx, "w/.env") || len(noticeLines(res.stderr)) != 0 {
		t.Errorf("without an include file, w/.env exists %v and the notices are %q",
			exists(sbx, "w/.env"), noticeLines(res.stderr))
	}

	requireOK(t, "worktree add", sbxRun(t, sbx, repoDir, "worktree", incAdd, "-q", "-b", "w2", "../w2"))

	res = coworktree(t, sbx, repoDir, incInclude, "../w2")
	requireOK(t, incInclude, res)

	if exists(sbx, "w2/.env") || res.stderr != "" {
		t.Errorf("include without an include file placed %v, stderr %q", exists(sbx, "w2/.env"), res.stderr)
	}
}

// setupIncludeNested adds to setupInclude a linked worktree inside an ignored
// directory of the source, which the include file lists.
func setupIncludeNested(t *testing.T, sbx *sandbox) {
	t.Helper()

	setupInclude(t, sbx)

	sbx.write(t, "repo/.gitignore",
		"ignored.log\nbuild/\n.env*\ncache/keep.dat\nconfig/local.json\nnode_modules/\nvendor/\n.claude/\n", perm644)
	sbx.git(t, repoDir, "add", ".gitignore")
	sbx.git(t, repoDir, "commit", "-q", "-m", "ignore .claude")
	sbx.git(t, repoDir, "worktree", incAdd, "-q", "-b", "x", ".claude/worktrees/x")
	sbx.write(t, "repo/.claude/settings.local.json", "{}\n", perm644)
	sbx.write(t, "repo/.worktreeinclude", ".env\n.claude/\nnode_modules/\n", perm644)
}

func TestIncludeExcludesDirectoriesHoldingWorktrees(t *testing.T) {
	t.Parallel()

	sbx := newSandbox(t, "A")
	setupIncludeNested(t, sbx)

	requireOK(t, incAdd, coworktree(t, sbx, repoDir, incAdd, "-b", "w", pathW))

	if exists(sbx, "w/.claude") {
		t.Error(".claude/ holds worktrees and was copied into a new one")
	}

	if got := fileAt(sbx, "w/.env"); got != envContent {
		t.Errorf("w/.env = %q", got)
	}

	// The target inside the ignored directory: the entry that contains it is
	// dropped too, and the rest is placed.
	requireOK(t, incInclude, coworktree(t, sbx, repoDir, incInclude, ".claude/worktrees/x"))

	if exists(sbx, "repo/.claude/worktrees/x/.claude") {
		t.Error(".claude/ was copied into a worktree that lies inside it")
	}

	if got := fileAt(sbx, "repo/.claude/worktrees/x/.env"); got != envContent {
		t.Errorf(".env in the nested worktree = %q", got)
	}
}

func TestIncludeFromAWorktreeNestedInTheMainOne(t *testing.T) {
	t.Parallel()

	sbx := newSandbox(t, "A")
	setupInclude(t, sbx)

	const (
		source = "repo/.claude/worktrees/x"
		peer   = "repo/.claude/worktrees/y"
	)

	sbx.git(t, repoDir, "worktree", incAdd, "-q", "-b", "x", ".claude/worktrees/x")
	sbx.git(t, repoDir, "worktree", incAdd, "-q", "-b", "y", ".claude/worktrees/y")
	sbx.write(t, source+"/.worktreeinclude", ".env\nnode_modules/\n", perm644)
	sbx.write(t, source+"/.env", envContent, perm644)
	sbx.write(t, source+"/node_modules/pkg/index.js", moduleContent, perm755)

	// The main worktree encloses the source, but it holds none of the source's
	// entries: both commands place them.
	requireOK(t, incInclude, coworktree(t, sbx, source, incInclude, sbx.path(peer)))

	for rel, want := range map[string]string{incEnv: envContent, incModulePath: moduleContent} {
		if got := fileAt(sbx, peer+"/"+rel); got != want {
			t.Errorf("include: %s = %q, want %q", rel, got, want)
		}
	}

	requireOK(t, incAdd, coworktree(t, sbx, source, incAdd, "-b", "w", sbx.path(pathW)))

	for rel, want := range map[string]string{incEnv: envContent, incModulePath: moduleContent} {
		if got := fileAt(sbx, pathW+"/"+rel); got != want {
			t.Errorf("add: %s = %q, want %q", rel, got, want)
		}
	}
}

func TestIncludeExcludesAWorktreeAddedUnderAnotherSpelling(t *testing.T) {
	t.Parallel()

	sbx := newSandbox(t, "A")
	setupInclude(t, sbx)

	sbx.write(t, "repo/.gitignore",
		"ignored.log\nbuild/\n.env*\ncache/keep.dat\nconfig/local.json\nnode_modules/\nvendor/\n.claude/\n", perm644)
	sbx.git(t, repoDir, "add", ".gitignore")
	sbx.git(t, repoDir, "commit", "-q", "-m", "ignore .claude")
	sbx.write(t, "repo/.claude/settings.local.json", "{}\n", perm644)
	sbx.write(t, "repo/.worktreeinclude", ".env\n.claude/\n", perm644)

	// "git worktree add .Claude/..." keeps the typed spelling in "worktree list",
	// which on a case-insensitive file system names the directory .claude/ that
	// the include file lists. No other worktree is in it.
	_, err := os.Stat(sbx.path("repo/.CLAUDE"))
	if err != nil {
		t.Skip("the file system tells .claude from .CLAUDE")
	}

	sbx.git(t, repoDir, "worktree", incAdd, "-q", "-b", "y", ".Claude/worktrees/y")

	requireOK(t, incAdd, coworktree(t, sbx, repoDir, incAdd, "-b", "w", pathW))

	if exists(sbx, "w/.claude") {
		t.Error(".claude/ holds a worktree under another spelling and was copied into a new one")
	}

	if got := fileAt(sbx, "w/.env"); got != envContent {
		t.Errorf("w/.env = %q", got)
	}
}

func TestIncludeWarnsWhenAWorktreePathCantBeRead(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("root can stat what a mode hides")
	}

	sbx := newSandbox(t, "A")
	setupInclude(t, sbx)

	sbx.git(t, repoDir, "worktree", incAdd, "-q", "-b", "x", sbx.path("locked/x"))
	sbx.git(t, repoDir, "worktree", incAdd, "-q", "-b", "y", sbx.path("y"))

	// Whether the unreadable worktree overlaps an entry can't be told, so no
	// entry is placed, and the run says so.
	locked := sbx.path("locked")

	err := os.Chmod(locked, 0)
	if err != nil {
		t.Fatal(err)
	}

	// Removing the sandbox needs the directory's mode back.
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) }) //nolint:gosec // The test's own directory.

	res := coworktree(t, sbx, repoDir, incAdd, "-b", "w", sbx.path(pathW))
	requireOK(t, incAdd, res)

	assertOneWarning(t, res.stderr, "compare worktree paths")

	if exists(sbx, "w/.env") || exists(sbx, "w/node_modules") {
		t.Error("add placed entries although a worktree path couldn't be read")
	}

	res = coworktree(t, sbx, repoDir, incInclude, sbx.path("y"))
	if res.status() == 0 {
		t.Errorf("include: status 0, want an error\nstderr: %s", res.stderr)
	}

	if !strings.Contains(res.stderr, "compare worktree paths") {
		t.Errorf("include: stderr = %q, want it to name the failed comparison", res.stderr)
	}

	if exists(sbx, "y/.env") || exists(sbx, "y/node_modules") {
		t.Error("include placed entries although a worktree path couldn't be read")
	}
}

// assertOneWarning fails the test unless stderr has exactly one include
// warning, and that one contains want.
func assertOneWarning(t *testing.T, stderr, want string) {
	t.Helper()

	const prefix = "warning: .worktreeinclude: "

	lines := noticeLines(stderr)
	if len(lines) != 1 || !strings.HasPrefix(lines[0], prefix) || !strings.Contains(lines[0], want) {
		t.Errorf("include lines = %q, want one warning containing %q", lines, want)
	}
}

// setupIncludeSparse adds to setupInclude the branch "feature", whose commit has
// directories that the source's commit lacks and lacks one that it has, and
// leftovers of the source that sit in them.
//
//	main:    docs/, srconly/
//	feature: docs/, targetonly/
//	source leftovers, ignored node_modules/ in untracked or tracked directories:
//	  srconly/ (source tracks it), targetonly/ (feature tracks it),
//	  old/ (no commit tracks it)
func setupIncludeSparse(t *testing.T, sbx *sandbox) {
	t.Helper()

	setupInclude(t, sbx)

	sbx.write(t, "repo/docs/readme.md", "docs\n", perm644)
	sbx.write(t, "repo/srconly/a.js", "a\n", perm644)
	sbx.git(t, repoDir, "add", "docs", "srconly")
	sbx.git(t, repoDir, "commit", "-q", "-m", "docs and srconly")

	sbx.git(t, repoDir, "checkout", "-q", "-b", "feature")
	sbx.git(t, repoDir, "rm", "-q", "-r", "srconly")
	sbx.write(t, "repo/targetonly/b.js", "b\n", perm644)
	sbx.git(t, repoDir, "add", "targetonly")
	sbx.git(t, repoDir, "commit", "-q", "-m", "feature")
	sbx.git(t, repoDir, "checkout", "-q", "main")

	sbx.write(t, "repo/srconly/node_modules/m.js", "m\n", perm644)
	sbx.write(t, "repo/targetonly/note.txt", "untracked on main\n", perm644)
	sbx.write(t, "repo/targetonly/node_modules/m.js", "m\n", perm644)
	sbx.write(t, "repo/old/note.txt", "untracked everywhere\n", perm644)
	sbx.write(t, "repo/old/node_modules/m.js", "m\n", perm644)
}

func TestIncludePlacementWithASparseCone(t *testing.T) {
	t.Parallel()

	sbx := newSandbox(t, "A")
	setupIncludeSparse(t, sbx)

	// The adapter's flow for a sparse worktree: git checks out the cone, and the
	// includes come after.
	res := coworktree(t, sbx, repoDir, incAdd, "--no-checkout", pathW, "feature")
	requireOK(t, "add --no-checkout", res)

	if exists(sbx, "w/.env") || len(noticeLines(res.stderr)) != 0 {
		t.Error("a passthrough add applied includes")
	}

	sbx.git(t, "w", "sparse-checkout", "set", "--cone", "docs")
	sbx.git(t, "w", "reset", "-q", "--hard")

	res = coworktree(t, sbx, repoDir, incInclude, pathW)
	requireOK(t, incInclude, res)

	// The source tracks srconly/, which the target's commit lacks. Only the
	// target's index tracks targetonly/, which the cone leaves out, and both
	// index config/, which the cone leaves out too. None of them gets a directory
	// skeleton. old/ is tracked by no one, so its leftover is placed with its
	// parent.
	for rel, want := range map[string]bool{
		incEnv: true, "old/node_modules/m.js": true, "srconly": false, "targetonly": false, "old/note.txt": false,
	} {
		if exists(sbx, "w/"+rel) != want {
			t.Errorf("w/%s exists = %v, want %v", rel, !want, want)
		}
	}

	wantNotices := []string{
		"notice: .worktreeinclude: skipped config/local.json: config/ is tracked",
		"notice: .worktreeinclude: skipped srconly/node_modules/: srconly/ is tracked",
		"notice: .worktreeinclude: skipped targetonly/node_modules/: targetonly/ is tracked",
	}

	// .env, cache/keep.dat, node_modules/, vendor/ and old/node_modules/ are placed.
	copied := len(envContent) + len(keepContent) + len(moduleContent) + len(cacheBinBytes) + len("m\n")
	wantNotices = slices.Concat(wantNotices, copyNoticesOf(t, sbx, 5, copied))

	if got := noticeLines(res.stderr); !slices.Equal(got, wantNotices) {
		t.Errorf("notices = %q, want %q", got, wantNotices)
	}
}

func TestIncludeRunsBeforeThePostCheckoutHook(t *testing.T) {
	t.Parallel()

	sbx := newSandbox(t, "A")
	setupInclude(t, sbx)

	hook := "#!/bin/sh\ncat .env > " + sbx.path("seen-by-hook") + "\n"
	sbx.write(t, "repo/.git/hooks/post-checkout", hook, perm755)

	requireOK(t, incAdd, coworktree(t, sbx, repoDir, incAdd, "-b", "w", pathW))

	if got := fileAt(sbx, "seen-by-hook"); got != envContent {
		t.Errorf("the hook saw .env = %q, want %q", got, envContent)
	}
}

func TestPassthroughAddAppliesNoIncludes(t *testing.T) {
	t.Parallel()

	for name, args := range map[string][]string{
		"no-checkout":              {"--no-checkout", pathW},
		"orphan":                   {"--orphan", "-b", "orphaned", pathW},
		"an abbreviation git does": {"--det", pathW},
		"a parse failure":          {"--frobnicate", pathW},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			sbx := newSandbox(t, "A")
			setupInclude(t, sbx)

			res := coworktree(t, sbx, repoDir, slices.Concat([]string{incAdd}, args)...)

			if len(noticeLines(res.stderr)) != 0 || exists(sbx, "w/.env") || exists(sbx, "w/node_modules") {
				t.Errorf("includes ran on a passthrough path: status %d, stderr %q", res.status(), res.stderr)
			}
		})
	}
}

func TestIncludeSkipsFIFOs(t *testing.T) {
	t.Parallel()

	sbx := newSandbox(t, "A")
	setupInclude(t, sbx)

	err := unix.Mkfifo(sbx.path("repo/node_modules/pipe"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	res := coworktree(t, sbx, repoDir, incAdd, "-b", "w", pathW)
	requireOK(t, incAdd, res)

	if got := fileAt(sbx, "w/node_modules/pkg/index.js"); got != moduleContent {
		t.Errorf("the rest of the directory = %q", got)
	}

	info, err := os.Lstat(sbx.path("w/node_modules/pipe"))

	if runtime.GOOS != "linux" && canClone(t, sbx.root) {
		// clonefile clones the whole directory, FIFO included.
		if err != nil || info.Mode().Type() != os.ModeNamedPipe {
			t.Errorf("node_modules/pipe = %v, %v; want a FIFO", info, err)
		}

		return
	}

	// The Linux tree clone has no way to clone a FIFO, and neither has the copy,
	// so both skip it.
	want := slices.Concat(
		[]string{"warning: .worktreeinclude: skipped node_modules/pipe: not a regular file, directory or symlink"},
		copyNoticesOf(t, sbx, len(includedPaths()), includedBytes()),
	)
	if got := noticeLines(res.stderr); !slices.Equal(got, want) {
		t.Errorf("notices = %q, want %q", got, want)
	}

	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the FIFO was placed: %v", err)
	}
}

// helperArgs returns the command line that runs TestIncludeHelper with "include
// ../w" and the environment that selects its mode.
func helperArgs(t *testing.T, sbx *sandbox, mode string) ([]string, []string) {
	t.Helper()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	argv := []string{exe, "-test.run=^TestIncludeHelper$", "--", incInclude, pathW}

	env := append(slices.Clip(sbx.env), includeHelperEnv+"="+sbx.path("log"), includeModeEnv+"="+mode)

	return argv, env
}

// copyNotice is the one line that a step prints when it had to copy the five
// entries of includedPaths.
func copyNotice() string {
	return copyNoticeOf(len(includedPaths()), includedBytes())
}

// copyNoticeOf is the notice for a step that copied the given number of entries,
// with the given number of data bytes in all.
func copyNoticeOf(entries, size int) string {
	return "notice: .worktreeinclude: copy-on-write unsupported here; copied " + strconv.Itoa(entries) +
		" entries (" + strconv.Itoa(size) + " bytes)"
}

// copyNoticesOf returns the notices that a step prints for the entries that it
// placed, which are cloned where sbx's file system clones, and copied, with one
// notice for the step, where it doesn't.
func copyNoticesOf(t *testing.T, sbx *sandbox, entries, size int) []string {
	t.Helper()

	if canClone(t, sbx.root) {
		return nil
	}

	return []string{copyNoticeOf(entries, size)}
}

func TestIncludeCopyFallbackThroughTheCommand(t *testing.T) {
	t.Parallel()

	sbx := newSandbox(t, "A")
	setupInclude(t, sbx)
	sbx.git(t, repoDir, "worktree", incAdd, "-q", "-b", "w", pathW)

	argv, env := helperArgs(t, sbx, "unsupported")
	res := execIn(t, sbx.path(repoDir), env, argv[0], argv[1:]...)
	requireOK(t, incInclude, res)

	if got := noticeLines(res.stderr); !slices.Equal(got, []string{copyNotice()}) {
		t.Errorf("notices = %q, want the one copy notice", got)
	}

	for rel, content := range includedPaths() {
		if got := fileAt(sbx, "w/"+rel); got != content {
			t.Errorf("w/%s = %q, want %q", rel, got, content)
		}
	}

	same := func(s string) string { return s }

	diff(t, "modes, mtimes and symlinks of the node_modules copy",
		walkWithTimes(t, sbx.path("repo/node_modules"), same),
		walkWithTimes(t, sbx.path("w/node_modules"), same))

	for _, rel := range []string{incEnv, "cache/keep.dat"} {
		src, srcErr := os.Lstat(sbx.path("repo/" + rel))
		dst, dstErr := os.Lstat(sbx.path("w/" + rel))

		if srcErr != nil || dstErr != nil {
			t.Fatalf("%s: %v, %v", rel, srcErr, dstErr)
		}

		if dst.Mode() != src.Mode() || !dst.ModTime().Equal(src.ModTime()) {
			t.Errorf("%s: mode %v mtime %v, want the source's %v %v",
				rel, dst.Mode(), dst.ModTime(), src.Mode(), src.ModTime())
		}
	}

	if left := leftovers(t, sbx, "w"); len(left) != 0 {
		t.Errorf("temporary entries are left: %q", left)
	}
}

// walkWithTimes describes the tree at root as walk does, with the modification
// time of each entry that is not a directory. A directory's time can't be
// compared: the test's own setup wrote below it.
func walkWithTimes(t *testing.T, root string, rewrite func(string) string) string {
	t.Helper()

	var lines []string

	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		info, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("stat: %w", err)
		}

		rel, _ := filepath.Rel(root, path)
		line := rel + " " + info.Mode().String()

		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, linkErr := os.Readlink(path)
			if linkErr != nil {
				return fmt.Errorf("read link: %w", linkErr)
			}

			line += " -> " + rewrite(target)
		case !entry.IsDir():
			line += " " + info.ModTime().UTC().String()
		}

		lines = append(lines, line)

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return strings.Join(lines, "\n")
}

func TestIncludeAcrossFilesystems(t *testing.T) {
	t.Parallel()

	sbx := newSandbox(t, "A")
	setupInclude(t, sbx)
	sbx.linkXdev(t)

	res := coworktree(t, sbx, repoDir, incAdd, "-b", "w", "../xdev/w")
	requireOK(t, incAdd, res)

	if got := noticeLines(res.stderr); !slices.Equal(got, []string{copyNotice()}) {
		t.Errorf("notices = %q, want the one copy notice", got)
	}

	for rel, content := range includedPaths() {
		if got := fileAt(sbx, "xdev/w/"+rel); got != content {
			t.Errorf("xdev/w/%s = %q, want %q", rel, got, content)
		}
	}
}

func TestInterruptedIncludeLeavesNoPartialEntry(t *testing.T) {
	t.Parallel()

	sbx := newSandbox(t, "A")
	setupInclude(t, sbx)
	sbx.git(t, repoDir, "worktree", incAdd, "-q", "-b", "w", pathW)

	// The helper writes node_modules/ to its temporary name, by clone or by copy
	// where the file system can't clone, and waits there. Entries come in sorted
	// order, so the ones before it are placed by then.
	argv, env := helperArgs(t, sbx, "stall:node_modules")

	res := runUntilMarker(t, sbx.path(repoDir), env, argv, sbx.path("log"), syscall.SIGINT)
	if res.status() == 0 {
		t.Fatalf("the helper exited normally: %+v", res)
	}

	if exists(sbx, "w/node_modules") {
		t.Fatal("w/node_modules exists after the interrupt: an entry was renamed before it was complete")
	}

	left := leftovers(t, sbx, "w")
	if len(left) != 1 || filepath.Dir(left[0]) != sbx.path("w") {
		t.Fatalf("temporary entries = %q, want exactly one in the worktree's root", left)
	}

	if got := fileAt(sbx, strings.TrimPrefix(left[0], sbx.root+"/")+"/pkg/index.js"); got != moduleContent {
		t.Errorf("the interrupted entry holds %q", got)
	}

	// A plain run completes the worktree: it removes the leftover, places the
	// entry, and skips what the first run placed.
	res = coworktree(t, sbx, repoDir, incInclude, pathW)
	requireOK(t, incInclude, res)

	for rel, content := range includedPaths() {
		if got := fileAt(sbx, "w/"+rel); got != content {
			t.Errorf("w/%s = %q, want %q", rel, got, content)
		}
	}

	if left = leftovers(t, sbx, "w"); len(left) != 0 {
		t.Errorf("temporary entries are left: %q", left)
	}

	wantNotices := []string{
		incSkipEnv,
		"notice: .worktreeinclude: skipped cache/keep.dat: destination exists",
		"notice: .worktreeinclude: skipped config/local.json: destination exists",
	}

	// The run places node_modules/ and vendor/.
	wantNotices = slices.Concat(wantNotices, copyNoticesOf(t, sbx, 2, len(moduleContent)+len(cacheBinBytes)))

	if got := noticeLines(res.stderr); !slices.Equal(got, wantNotices) {
		t.Errorf("notices = %q, want %q", got, wantNotices)
	}
}
