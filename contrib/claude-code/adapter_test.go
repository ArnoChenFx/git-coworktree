//go:build !windows

// Package claudecode_test runs the Claude Code adapter scripts against real
// repositories, with the git-coworktree binary built from this module.
package claudecode_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// binDirEnv names the variable that passes the directory holding the
// git-coworktree shim from TestMain to the tests.
const binDirEnv = "GIT_COWORKTREE_ADAPTER_TEST_BIN"

// logEnv names the variable that tells the shim where to log its arguments.
const logEnv = "COWORKTREE_TEST_LOG"

// The values of worktree.baseRef.
const (
	refFresh = "fresh"
	refHead  = "head"
)

// baseRefSettings returns a settings file that sets worktree.baseRef.
func baseRefSettings(ref string) string {
	return fmt.Sprintf(`{"worktree":{"baseRef":%q}}`, ref)
}

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

// runTests builds git-coworktree once, behind a shim that logs each call's
// arguments when logEnv is set. Prepended to PATH, the shim makes
// "git coworktree" run the code under test and lets tests see which commands
// the scripts ran.
func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "git-coworktree-adapter-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "create bin dir:", err)

		return 1
	}

	defer func() { _ = os.RemoveAll(dir) }()

	built := filepath.Join(dir, "real", "git-coworktree")

	// The module root is two directories up.
	//nolint:gosec // The arguments are constants and a directory this test created.
	build := exec.CommandContext(context.Background(), "go", "build", "-o", built, ".")
	build.Dir = filepath.Join("..", "..")
	build.Stdout = os.Stdout
	build.Stderr = os.Stderr

	err = build.Run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "build git-coworktree:", err)

		return 1
	}

	shim := strings.Join([]string{
		"#!/bin/sh",
		fmt.Sprintf(`[ -z "${%[1]s:-}" ] || printf '%%s\n' "$*" >> "$%[1]s"`, logEnv),
		fmt.Sprintf(`exec '%s' "$@"`, built),
		"",
	}, "\n")

	err = os.MkdirAll(filepath.Join(dir, "bin"), 0o750)
	if err != nil {
		fmt.Fprintln(os.Stderr, "create shim dir:", err)

		return 1
	}

	//nolint:gosec // The shim must be executable.
	err = os.WriteFile(filepath.Join(dir, "bin", "git-coworktree"), []byte(shim), 0o700)
	if err != nil {
		fmt.Fprintln(os.Stderr, "write shim:", err)

		return 1
	}

	err = os.Setenv(binDirEnv, filepath.Join(dir, "bin"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "set", binDirEnv+":", err)

		return 1
	}

	return m.Run()
}

// result is the observable outcome of one process.
type result struct {
	code   int
	stdout string
	stderr string
}

// run runs name in dir with exactly env as its environment and stdin as its
// input.
func run(t *testing.T, dir string, env []string, stdin, name string, args ...string) result {
	t.Helper()

	var stdout, stderr bytes.Buffer

	//nolint:gosec // Tests choose the program and arguments.
	cmd := exec.CommandContext(t.Context(), name, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	code := 0

	if err != nil {
		exit, ok := errors.AsType[*exec.ExitError](err)
		if !ok {
			t.Fatalf("run %s %v: %v", name, args, err)
		}

		code = exit.ExitCode()
	}

	return result{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// fixture is one hermetic world: a home directory, a bare origin and a clone
// of it, which is the repo that Claude Code would work in.
type fixture struct {
	t    *testing.T
	root string
	home string
	// repo is the canonical path of the clone.
	repo string
	env  []string
	log  string
}

// newFixture creates the world and one commit on main, pushed to origin with
// origin/HEAD cached. It skips the test when jq or sh is missing.
func newFixture(t *testing.T) *fixture {
	t.Helper()

	for _, tool := range []string{"jq", "sh"} {
		_, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s is required: %v", tool, err)
		}
	}

	// t.TempDir can sit behind a symlink (/var on macOS), and the scripts
	// print canonical paths, so resolve it once here.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	home := filepath.Join(root, "home")
	fix := &fixture{
		t:    t,
		root: root,
		home: home,
		repo: filepath.Join(root, "repo"),
		env:  nil,
		log:  filepath.Join(root, "coworktree.log"),
	}

	fix.env = []string{
		"PATH=" + os.Getenv(binDirEnv) + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + home,
		"TMPDIR=" + os.TempDir(),
		"GIT_CONFIG_GLOBAL=" + filepath.Join(home, "gitconfig"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=A U Thor",
		"GIT_AUTHOR_EMAIL=author@example.com",
		"GIT_AUTHOR_DATE=2000-01-01T00:00:00Z",
		"GIT_COMMITTER_NAME=C O Mitter",
		"GIT_COMMITTER_EMAIL=committer@example.com",
		"GIT_COMMITTER_DATE=2000-01-01T00:00:00Z",
		"GIT_TERMINAL_PROMPT=0",
		"LC_ALL=C",
		// A path that doesn't exist keeps the machine's managed settings out.
		"COWORKTREE_MANAGED_SETTINGS=" + fix.managedPath(),
		logEnv + "=" + fix.log,
	}

	fix.writeFile(filepath.Join(home, "gitconfig"), "")
	fix.git(root, "init", "-q", "--bare", "-b", "main", "origin.git")
	fix.git(root, "clone", "-q", "origin.git", "repo")
	fix.git(fix.repo, "symbolic-ref", "HEAD", "refs/heads/main")

	fix.writeFile(filepath.Join(fix.repo, "README.md"), "readme\n")
	fix.writeFile(filepath.Join(fix.repo, "pkg", "a.txt"), "a\n")
	fix.writeFile(filepath.Join(fix.repo, "other", "b.txt"), "b\n")
	fix.writeFile(filepath.Join(fix.repo, ".gitignore"), "node_modules/\n.env\n.claude/\n")
	fix.git(fix.repo, "add", "-A")
	fix.git(fix.repo, "commit", "-q", "-m", "initial")
	fix.git(fix.repo, "push", "-q", "-u", "origin", "main")
	fix.git(fix.repo, "remote", "set-head", "origin", "main")

	return fix
}

func (fix *fixture) managedPath() string {
	return filepath.Join(fix.home, "managed-settings.json")
}

// writeFile creates path with its parent directories.
func (fix *fixture) writeFile(path, content string) {
	fix.t.Helper()

	err := os.MkdirAll(filepath.Dir(path), 0o750)
	if err != nil {
		fix.t.Fatal(err)
	}

	err = os.WriteFile(path, []byte(content), 0o600)
	if err != nil {
		fix.t.Fatal(err)
	}
}

// git runs git in dir, fails the test on error, and returns trimmed stdout.
func (fix *fixture) git(dir string, args ...string) string {
	fix.t.Helper()

	got := run(fix.t, dir, fix.env, "", "git", args...)
	if got.code != 0 {
		fix.t.Fatalf("git %s: exit %d: %s", strings.Join(args, " "), got.code, got.stderr)
	}

	return strings.TrimSpace(got.stdout)
}

// settings writes a settings file in the scope: managed, local, project or
// user.
func (fix *fixture) settings(scope, content string) {
	fix.t.Helper()

	paths := map[string]string{
		"managed": fix.managedPath(),
		"local":   filepath.Join(fix.repo, ".claude", "settings.local.json"),
		"project": filepath.Join(fix.repo, ".claude", "settings.json"),
		"user":    filepath.Join(fix.home, ".claude", "settings.json"),
	}

	path, ok := paths[scope]
	if !ok {
		fix.t.Fatalf("unknown settings scope %q", scope)
	}

	fix.writeFile(path, content)
}

// script runs one adapter script with stdin and extra environment.
func (fix *fixture) script(name, dir, stdin string, extraEnv ...string) result {
	fix.t.Helper()

	path, err := filepath.Abs(name)
	if err != nil {
		fix.t.Fatal(err)
	}

	return run(fix.t, dir, append(append([]string(nil), fix.env...), extraEnv...), stdin, "sh", path)
}

// createInput returns the WorktreeCreate input for name, run from cwd.
func createInput(t *testing.T, name, cwd string) string {
	t.Helper()

	input, err := json.Marshal(map[string]string{
		"hook_event_name": "WorktreeCreate",
		"session_id":      "test-session",
		"name":            name,
		"cwd":             cwd,
	})
	if err != nil {
		t.Fatal(err)
	}

	return string(input)
}

// create runs worktree-create.sh for name from the repo root.
func (fix *fixture) create(name string) result {
	fix.t.Helper()

	return fix.script("worktree-create.sh", fix.repo, createInput(fix.t, name, fix.repo))
}

// readFile returns the content of a file the test wrote or the scripts made.
func (fix *fixture) readFile(path string) string {
	fix.t.Helper()

	data, err := os.ReadFile(path) //nolint:gosec // Tests read paths they built.
	if err != nil {
		fix.t.Fatal(err)
	}

	return string(data)
}

// remove runs worktree-remove.sh for the worktree at path.
func (fix *fixture) remove(path string) result {
	fix.t.Helper()

	input, err := json.Marshal(map[string]string{"hook_event_name": "WorktreeRemove", "worktree_path": path})
	if err != nil {
		fix.t.Fatal(err)
	}

	return fix.script("worktree-remove.sh", fix.home, string(input))
}

// wt returns the path that worktree-create.sh uses for name.
func (fix *fixture) wt(name string) string {
	return filepath.Join(fix.repo, ".claude", "worktrees", name)
}

// mustCreate runs worktree-create.sh, fails the test unless it succeeds, and
// returns the worktree path it printed.
func (fix *fixture) mustCreate(name string) string {
	fix.t.Helper()

	got := fix.create(name)
	if got.code != 0 {
		fix.t.Fatalf("create %s: exit %d: %s", name, got.code, got.stderr)
	}

	return strings.TrimSpace(got.stdout)
}

// addWorktree creates a worktree at .claude/worktrees/name on a new branch,
// with plain git.
func (fix *fixture) addWorktree(name, branch string) string {
	fix.t.Helper()

	path := fix.wt(name)
	fix.git(fix.repo, "worktree", "add", "-q", "-b", branch, path)

	return path
}

// advanceOrigin pushes a second commit to origin from another clone, fetches
// it, and returns its OID. Afterwards origin/main is ahead of the local HEAD.
func (fix *fixture) advanceOrigin() string {
	fix.t.Helper()

	other := filepath.Join(fix.root, "other-clone")
	fix.git(fix.root, "clone", "-q", "origin.git", "other-clone")
	fix.writeFile(filepath.Join(other, "new.txt"), "new\n")
	fix.git(other, "add", "-A")
	fix.git(other, "commit", "-q", "-m", "second")
	fix.git(other, "push", "-q", "origin", "main")
	fix.git(fix.repo, "fetch", "-q", "origin")

	return fix.git(other, "rev-parse", "HEAD")
}

// coworktreeCalls returns the arguments of every "git coworktree" call so far.
func (fix *fixture) coworktreeCalls() []string {
	fix.t.Helper()

	data, err := os.ReadFile(fix.log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		fix.t.Fatal(err)
	}

	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func exists(path string) bool {
	_, err := os.Lstat(path)

	return err == nil
}

func wantContains(t *testing.T, what, got, want string) {
	t.Helper()

	if !strings.Contains(got, want) {
		t.Errorf("%s: want %q in:\n%s", what, want, got)
	}
}

func wantCode(t *testing.T, got result, want int) {
	t.Helper()

	if got.code != want {
		t.Fatalf("exit code: got %d, want %d\nstdout: %s\nstderr: %s", got.code, want, got.stdout, got.stderr)
	}
}

func TestScriptsAreExecutable(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"worktree-create.sh", "worktree-remove.sh", "worktree-cleanup.sh"} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}

		if info.Mode()&0o111 == 0 {
			t.Errorf("%s is not executable: %v", name, info.Mode())
		}
	}
}

// TestCreateOutput checks the contract with Claude Code: the last stdout line
// is the absolute path, and everything else is on stderr.
func TestCreateOutput(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	got := fix.create("feat")
	wantCode(t, got, 0)

	path := fix.wt("feat")
	if got.stdout != path+"\n" {
		t.Errorf("stdout: got %q, want only %q", got.stdout, path)
	}

	wantContains(t, "stderr", got.stderr, "Preparing worktree")

	if branch := fix.git(path, "symbolic-ref", "--short", "HEAD"); branch != "worktree-feat" {
		t.Errorf("branch: got %q, want worktree-feat", branch)
	}

	if head, want := fix.git(path, "rev-parse", "HEAD"), fix.git(fix.repo, "rev-parse", "origin/main"); head != want {
		t.Errorf("HEAD: got %s, want %s", head, want)
	}

	if !exists(filepath.Join(path, "pkg", "a.txt")) {
		t.Error("tracked file pkg/a.txt is missing")
	}

	wantContains(t, "worktree list", fix.git(fix.repo, "worktree", "list", "--porcelain"), "worktree "+path+"\n")
}

// TestCreateFindsRoot covers the three ways to reach the repo: a subdirectory,
// a symlink to the repo, and CLAUDE_PROJECT_DIR taking priority over cwd.
func TestCreateFindsRoot(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	link := filepath.Join(fix.root, "link")

	err := os.Symlink(fix.repo, link)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		cwd     string
		extra   []string
		wantDir string
	}{
		{name: "subdirectory", cwd: filepath.Join(fix.repo, "pkg"), extra: nil, wantDir: "sub"},
		{name: "symlink", cwd: link, extra: nil, wantDir: "link"},
		{name: "project dir", cwd: fix.home, extra: []string{"CLAUDE_PROJECT_DIR=" + fix.repo}, wantDir: "proj"},
	}

	for _, tcase := range cases {
		got := fix.script("worktree-create.sh", fix.home, createInput(t, tcase.wantDir, tcase.cwd), tcase.extra...)
		wantCode(t, got, 0)

		if want := fix.wt(tcase.wantDir) + "\n"; got.stdout != want {
			t.Errorf("%s: stdout got %q, want %q", tcase.name, got.stdout, want)
		}
	}
}

func TestCreateReusesExistingName(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	first := fix.mustCreate("again")

	fix.writeFile(filepath.Join(first, "scratch.txt"), "mine\n")

	got := fix.create("again")
	wantCode(t, got, 0)

	if got.stdout != first+"\n" {
		t.Errorf("stdout: got %q, want %q", got.stdout, first)
	}

	if !exists(filepath.Join(first, "scratch.txt")) {
		t.Error("the existing worktree was recreated")
	}

	if n := strings.Count(fix.git(fix.repo, "worktree", "list", "--porcelain"), "worktree "); n != 2 {
		t.Errorf("worktrees: got %d, want 2", n)
	}
}

func TestCreateRejectsBadNames(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)

	for _, name := range []string{"", "../x", "a/../b", "/abs", "a//b", "a b", "x.lock"} {
		got := fix.create(name)
		if got.code == 0 || got.stdout != "" || got.stderr == "" {
			t.Errorf("name %q: want failure with a reason on stderr, got %+v", name, got)
		}
	}

	if n := strings.Count(fix.git(fix.repo, "worktree", "list", "--porcelain"), "worktree "); n != 1 {
		t.Errorf("worktrees: got %d, want 1", n)
	}
}

func TestCreateBaseRef(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		// prep changes the fixture after origin moved ahead of the local HEAD.
		prep     func(fix *fixture)
		settings string
		// wantOrigin is whether the worktree starts at origin/main, not at
		// the local HEAD.
		wantOrigin bool
	}{
		{"fresh by default", func(*fixture) {}, `{}`, true},
		{"fresh with cached origin HEAD", func(*fixture) {}, baseRefSettings(refFresh), true},
		{"fresh without cached origin HEAD", func(fix *fixture) {
			fix.git(fix.repo, "remote", "set-head", "origin", "-d")
		}, baseRefSettings(refFresh), false},
		{"fresh with dangling origin HEAD", func(fix *fixture) {
			fix.git(fix.repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/gone")
		}, baseRefSettings(refFresh), false},
		{"fresh without a remote", func(fix *fixture) {
			fix.git(fix.repo, "remote", "remove", "origin")
		}, baseRefSettings(refFresh), false},
		{"head even with a cached origin HEAD", func(*fixture) {}, baseRefSettings(refHead), false},
	}

	for _, tcase := range cases {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			fix := newFixture(t)
			remote := fix.advanceOrigin()
			local := fix.git(fix.repo, "rev-parse", "HEAD")
			tcase.prep(fix)
			fix.settings("project", tcase.settings)

			path := fix.mustCreate("base")
			want := local

			if tcase.wantOrigin {
				want = remote
			}

			if got := fix.git(path, "rev-parse", "HEAD"); got != want {
				t.Errorf("HEAD: got %s, want %s (origin %s, local %s)", got, want, remote, local)
			}
		})
	}
}

// TestSettingsPrecedence adds one scope at a time, from the lowest up, with
// a baseRef that differs from the scope below it. The scope added last must
// win each time.
func TestSettingsPrecedence(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	remote := fix.advanceOrigin()
	local := fix.git(fix.repo, "rev-parse", "HEAD")

	steps := []struct {
		scope    string
		baseRef  string
		wantHEAD string
	}{
		{"user", refHead, local},
		{"project", refFresh, remote},
		{"local", refHead, local},
		{"managed", refFresh, remote},
	}

	for _, step := range steps {
		fix.settings(step.scope, baseRefSettings(step.baseRef))

		path := fix.mustCreate("prec-" + step.scope)
		if got := fix.git(path, "rev-parse", "HEAD"); got != step.wantHEAD {
			t.Errorf("after adding %s=%s: HEAD got %s, want %s", step.scope, step.baseRef, got, step.wantHEAD)
		}
	}
}

// TestSettingsArraysUseHighestScope pins the adapter's choice that the highest
// scope's array replaces the lower ones. Claude Code's own merge is unverified.
func TestSettingsArraysUseHighestScope(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	fix.writeFile(filepath.Join(fix.repo, "user-dir", "x"), "x\n")
	fix.writeFile(filepath.Join(fix.repo, "project-dir", "x"), "x\n")
	fix.settings("user", `{"worktree":{"symlinkDirectories":["user-dir"]}}`)
	fix.settings("project", `{"worktree":{"symlinkDirectories":["project-dir"]}}`)

	path := fix.mustCreate("arrays")

	if !exists(filepath.Join(path, "project-dir")) || exists(filepath.Join(path, "user-dir")) {
		t.Errorf("want only project-dir linked; project-dir=%v user-dir=%v",
			exists(filepath.Join(path, "project-dir")), exists(filepath.Join(path, "user-dir")))
	}
}

func TestSettingsSkipsInvalidFile(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	fix.advanceOrigin()

	local := fix.git(fix.repo, "rev-parse", "HEAD")
	fix.settings("project", `{not json`)
	fix.settings("user", baseRefSettings(refHead))

	got := fix.create("invalid")
	wantCode(t, got, 0)
	wantContains(t, "stderr", got.stderr, "ignoring")

	if head := fix.git(strings.TrimSpace(got.stdout), "rev-parse", "HEAD"); head != local {
		t.Errorf("HEAD: got %s, want the local %s from the user file", head, local)
	}
}

func TestCreateSymlinkDirectories(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	fix.writeFile(filepath.Join(fix.repo, "node_modules", "dep.js"), "dep\n")
	fix.writeFile(filepath.Join(fix.repo, "pkg", "cache", "c"), "c\n")
	fix.writeFile(filepath.Join(fix.repo, "docs", "cache", "c"), "c\n")
	fix.settings("project", `{"worktree":{"symlinkDirectories":
		["node_modules", "missing", "pkg", "pkg/cache", "docs/cache", "../outside", "/abs"]}}`)

	got := fix.create("links")
	wantCode(t, got, 0)

	path := strings.TrimSpace(got.stdout)

	for rel, target := range map[string]string{
		"node_modules": filepath.Join(fix.repo, "node_modules"),
		"pkg/cache":    filepath.Join(fix.repo, "pkg", "cache"),
	} {
		link, err := os.Readlink(filepath.Join(path, rel))
		if err != nil || link != target {
			t.Errorf("%s: got link %q (%v), want %q", rel, link, err, target)
		}
	}

	if exists(filepath.Join(path, "missing")) {
		t.Error("a link was created for a directory that doesn't exist")
	}

	info, err := os.Lstat(filepath.Join(path, "pkg"))
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Errorf("the tracked directory pkg must stay a directory: %v, %v", info, err)
	}

	wantContains(t, "stderr", got.stderr, "notice: symlinkDirectories: skipped pkg: destination exists")
	wantContains(t, "stderr", got.stderr, "notice: symlinkDirectories: skipped docs/cache: parent directory is missing")
	wantContains(t, "stderr", got.stderr, "ignoring worktree.symlinkDirectories entry '../outside'")
	wantContains(t, "stderr", got.stderr, "ignoring worktree.symlinkDirectories entry '/abs'")

	if exists(filepath.Join(path, "docs")) {
		t.Error("a missing parent directory was created")
	}
}

func TestCreateSymlinkDirectoryStartingWithADash(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	fix.writeFile(filepath.Join(fix.repo, "-cache", "c"), "c\n")
	fix.settings("project", `{"worktree":{"symlinkDirectories":["-cache"]}}`)

	got := fix.create("dash")
	wantCode(t, got, 0)

	link, err := os.Readlink(filepath.Join(fix.wt("dash"), "-cache"))
	if want := filepath.Join(fix.repo, "-cache"); err != nil || link != want {
		t.Errorf("-cache: got link %q (%v), want %q", link, err, want)
	}
}

func TestCreateSymlinkSkipsIncludedPath(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	fix.writeFile(filepath.Join(fix.repo, "node_modules", "dep.js"), "dep\n")
	fix.writeFile(filepath.Join(fix.repo, ".worktreeinclude"), "node_modules/\n")
	fix.settings("project", `{"worktree":{"symlinkDirectories":["node_modules"]}}`)

	got := fix.create("included")
	wantCode(t, got, 0)

	path := strings.TrimSpace(got.stdout)

	info, err := os.Lstat(filepath.Join(path, "node_modules"))
	if err != nil {
		t.Fatalf("node_modules was not placed by the include: %v", err)
	}

	if !info.IsDir() {
		t.Errorf("node_modules: got mode %v, want the included directory, not a link", info.Mode())
	}

	wantContains(t, "stderr", got.stderr, "notice: symlinkDirectories: skipped node_modules: destination exists")
}

// installHook writes a post-checkout hook that appends its arguments and
// whether .env exists to a log file, and returns the log's path.
func (fix *fixture) installHook() string {
	fix.t.Helper()

	return fix.installHookAt(filepath.Join(fix.repo, ".git", "hooks", "post-checkout"))
}

// installHookAt is installHook for the hook file at hook.
func (fix *fixture) installHookAt(hook string) string {
	fix.t.Helper()

	log := filepath.Join(fix.root, "hook.log")
	script := strings.Join([]string{
		"#!/bin/sh",
		`{ echo "args: $*"; [ -f .env ] && echo env: present || echo env: missing; } >> '` + log + `'`,
		"",
	}, "\n")

	fix.writeFile(hook, script)

	//nolint:gosec // A hook must be executable.
	err := os.Chmod(hook, 0o700)
	if err != nil {
		fix.t.Fatal(err)
	}

	return log
}

func TestCreateSparse(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	hookLog := fix.installHook()
	fix.settings("project", `{"worktree":{"sparsePaths":["pkg"]}}`)

	got := fix.create("sparse")
	wantCode(t, got, 0)

	path := fix.wt("sparse")
	if got.stdout != path+"\n" {
		t.Errorf("stdout: got %q, want only %q", got.stdout, path)
	}

	if list := fix.git(path, "sparse-checkout", "list"); list != "pkg" {
		t.Errorf("sparse-checkout list: got %q, want pkg", list)
	}

	if !exists(filepath.Join(path, "pkg", "a.txt")) || !exists(filepath.Join(path, "README.md")) {
		t.Error("pkg/a.txt and the root files must be checked out")
	}

	if exists(filepath.Join(path, "other")) {
		t.Error("other/ is outside the cone and must not exist")
	}

	fix.wantNoCoW(path, "worktree-sparse")
	fix.wantHookOnce(hookLog, fix.git(path, "rev-parse", "HEAD"))
}

// wantNoCoW checks that the only "git coworktree add" was the --no-checkout
// one, and that the include followed it.
func (fix *fixture) wantNoCoW(path, branch string) {
	fix.t.Helper()

	calls := fix.coworktreeCalls()
	if len(calls) != 2 ||
		!strings.HasPrefix(calls[0], "add --no-checkout -b "+branch+" -- "+path+" ") ||
		calls[1] != "include "+path {
		fix.t.Errorf("git coworktree calls: got %q", calls)
	}
}

// wantHookOnce checks that the post-checkout hook ran once, with the null OID,
// the new HEAD and the branch flag.
func (fix *fixture) wantHookOnce(hookLog, head string) {
	fix.t.Helper()

	got := fix.readFile(hookLog)
	if want := "args: " + strings.Repeat("0", 40) + " " + head + " 1\n"; !strings.HasPrefix(got, want) {
		fix.t.Errorf("hook log: got %q, want prefix %q", got, want)
	}

	if n := strings.Count(got, "args:"); n != 1 {
		fix.t.Errorf("hook ran %d times, want 1", n)
	}
}

func TestCreateSparseIncludes(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	hookLog := fix.installHook()
	fix.writeFile(filepath.Join(fix.repo, ".env"), "SECRET=1\n")
	fix.writeFile(filepath.Join(fix.repo, "pkg", "node_modules", "y.js"), "y\n")
	fix.writeFile(filepath.Join(fix.repo, "other", "node_modules", "x.js"), "x\n")
	fix.writeFile(filepath.Join(fix.repo, ".worktreeinclude"), ".env\nnode_modules/\n")
	fix.settings("project", `{"worktree":{"sparsePaths":["pkg"]}}`)

	got := fix.create("sparse-inc")
	wantCode(t, got, 0)

	path := strings.TrimSpace(got.stdout)

	for _, rel := range []string{".env", filepath.Join("pkg", "node_modules", "y.js")} {
		if !exists(filepath.Join(path, rel)) {
			t.Errorf("%s was not included", rel)
		}
	}

	if exists(filepath.Join(path, "other")) {
		t.Error("an entry outside the cone created other/")
	}

	wantContains(t, "hook log", fix.readFile(hookLog), "env: present")
}

// TestCreateSparseRunsAHookFromARelativeHooksPath sets core.hooksPath the way
// husky does: a relative path to an ignored directory, which the new worktree
// lacks. The hook must still run, from the repo's directory.
func TestCreateSparseRunsAHookFromARelativeHooksPath(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	hookLog := fix.installHookAt(filepath.Join(fix.repo, ".husky", "_", "post-checkout"))
	fix.git(fix.repo, "config", "core.hooksPath", ".husky/_")
	fix.settings("project", `{"worktree":{"sparsePaths":["pkg"]}}`)

	got := fix.create("husky")
	wantCode(t, got, 0)

	path := fix.wt("husky")
	if exists(filepath.Join(path, ".husky")) {
		t.Fatal("the new worktree has .husky/, so it can't tell a relative hooks path from the repo's")
	}

	fix.wantHookOnce(hookLog, fix.git(path, "rev-parse", "HEAD"))
}

func TestCreateSparseFailureRollsBack(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	// Cone mode takes directories, so sparse-checkout set refuses a pattern.
	fix.settings("project", `{"worktree":{"sparsePaths":["pk*"]}}`)

	got := fix.create("broken")
	if got.code == 0 || got.stdout != "" {
		t.Fatalf("want failure and empty stdout, got %+v", got)
	}

	wantContains(t, "stderr", got.stderr, "sparse checkout failed")

	if exists(fix.wt("broken")) {
		t.Error("the half-built worktree is still there")
	}

	if branches := fix.git(fix.repo, "branch", "--list", "worktree-broken"); branches != "" {
		t.Errorf("branch worktree-broken is still there: %q", branches)
	}

	if n := strings.Count(fix.git(fix.repo, "worktree", "list", "--porcelain"), "worktree "); n != 1 {
		t.Errorf("worktrees: got %d, want 1", n)
	}
}

func TestRemoveClean(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	path := fix.addWorktree("clean", "worktree-clean")
	// An ignored file, like an included node_modules/, doesn't block removal.
	fix.writeFile(filepath.Join(path, "node_modules", "dep.js"), "dep\n")

	got := fix.remove(path)
	wantCode(t, got, 0)

	if exists(path) {
		t.Error("the worktree is still there")
	}

	if branches := fix.git(fix.repo, "branch", "--list", "worktree-clean"); branches != "" {
		t.Errorf("the branch is still there: %q", branches)
	}
}

func TestRemoveDirty(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	path := fix.addWorktree("dirty", "worktree-dirty")
	fix.writeFile(filepath.Join(path, "wip.txt"), "wip\n")

	got := fix.remove(path)
	if got.code == 0 {
		t.Fatalf("want a non-zero exit, got %+v", got)
	}

	if !exists(filepath.Join(path, "wip.txt")) {
		t.Error("the dirty worktree was removed")
	}

	wantContains(t, "stderr", got.stderr, "contains modified or untracked files")
	wantContains(t, "stderr", got.stderr, "git worktree remove --force "+path)

	if branches := fix.git(fix.repo, "branch", "--list", "worktree-dirty"); branches == "" {
		t.Error("the branch was deleted")
	}
}

func TestRemoveLocked(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	path := fix.addWorktree("locked", "worktree-locked")
	fix.git(fix.repo, "worktree", "lock", path)

	got := fix.remove(path)
	if got.code == 0 || !exists(path) {
		t.Fatalf("want a non-zero exit and the worktree kept, got %+v", got)
	}

	wantContains(t, "stderr", got.stderr, "git worktree unlock "+path)
}

func TestRemoveUnmergedBranch(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	path := fix.addWorktree("unmerged", "worktree-unmerged")
	fix.writeFile(filepath.Join(path, "feature.txt"), "feature\n")
	fix.git(path, "add", "feature.txt")
	fix.git(path, "commit", "-q", "-m", "feature")

	got := fix.remove(path)
	wantCode(t, got, 0)

	if exists(path) {
		t.Error("the worktree is still there")
	}

	if branches := fix.git(fix.repo, "branch", "--list", "worktree-unmerged"); branches == "" {
		t.Error("the unmerged branch was deleted")
	}

	wantContains(t, "stderr", got.stderr, "git branch -D worktree-unmerged")
}

func TestRemoveLeavesOtherBranches(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	path := fix.addWorktree("named", "feature")

	got := fix.remove(path)
	wantCode(t, got, 0)

	if exists(path) {
		t.Error("the worktree is still there")
	}

	if branches := fix.git(fix.repo, "branch", "--list", "feature"); branches == "" {
		t.Error("a branch that isn't worktree-* was deleted")
	}
}

func TestRemoveNeedsPath(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)

	got := fix.script("worktree-remove.sh", fix.home, `{}`)
	if got.code == 0 {
		t.Errorf("want a non-zero exit, got %+v", got)
	}

	wantContains(t, "stderr", got.stderr, "worktree_path")
}

// cleanup runs worktree-cleanup.sh from the repo root.
func (fix *fixture) cleanup() result {
	fix.t.Helper()

	return fix.script("worktree-cleanup.sh", fix.repo, "")
}

func TestCleanupKeepsWhatItMust(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	clean := fix.addWorktree("clean", "worktree-clean")
	dirty := fix.addWorktree("dirty", "worktree-dirty")
	locked := fix.addWorktree("locked", "worktree-locked")
	unmerged := fix.addWorktree("unmerged", "worktree-unmerged")
	elsewhere := filepath.Join(fix.root, "elsewhere")

	fix.git(fix.repo, "worktree", "add", "-q", "-b", "worktree-elsewhere", elsewhere)
	fix.writeFile(filepath.Join(dirty, "wip.txt"), "wip\n")
	fix.git(fix.repo, "worktree", "lock", locked)
	fix.writeFile(filepath.Join(unmerged, "feature.txt"), "feature\n")
	fix.git(unmerged, "add", "feature.txt")
	fix.git(unmerged, "commit", "-q", "-m", "feature")

	got := fix.cleanup()
	wantCode(t, got, 1)

	wantCleanupLines(t, got.stdout, []string{
		"removed " + clean,
		"removed " + unmerged + "; kept branch worktree-unmerged",
	}, []string{dirty, locked})

	for _, gone := range []string{clean, unmerged} {
		if exists(gone) {
			t.Errorf("%s is still there", gone)
		}
	}

	for _, kept := range []string{dirty, locked, elsewhere} {
		if !exists(kept) {
			t.Errorf("%s was removed", kept)
		}
	}

	branches := fix.git(fix.repo, "branch", "--list", "worktree-*")
	if strings.Contains(branches, "worktree-clean") {
		t.Error("the branch of the removed clean worktree is still there")
	}

	for _, branch := range []string{"worktree-unmerged", "worktree-dirty", "worktree-locked", "worktree-elsewhere"} {
		if !strings.Contains(branches, branch) {
			t.Errorf("branch %s was deleted", branch)
		}
	}
}

// wantCleanupLines checks that stdout has exactly one line per worktree: each
// line of exact, and a "kept <path>: <reason>" line for each path in kept.
func wantCleanupLines(t *testing.T, stdout string, exact, kept []string) {
	t.Helper()

	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != len(exact)+len(kept) {
		t.Fatalf("want one line per worktree under .claude/worktrees/, got %q", lines)
	}

	for _, want := range exact {
		if !slices.Contains(lines, want) {
			t.Errorf("want the line %q in %q", want, lines)
		}
	}

	for _, path := range kept {
		prefix := "kept " + path + ": "

		if !slices.ContainsFunc(lines, func(line string) bool {
			return strings.HasPrefix(line, prefix) && len(line) > len(prefix)
		}) {
			t.Errorf("want a line %q followed by a reason in %q", prefix, lines)
		}
	}
}

func TestCleanupRemovesAll(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	first := fix.addWorktree("one", "worktree-one")
	second := fix.addWorktree("two", "worktree-two")

	got := fix.cleanup()
	wantCode(t, got, 0)

	for _, path := range []string{first, second} {
		wantContains(t, "stdout", got.stdout, "removed "+path+"\n")

		if exists(path) {
			t.Errorf("%s is still there", path)
		}
	}
}

// TestCleanupWithAnExportedCDPATH runs the script by a relative path, so that
// cd would search CDPATH for the script's directory and print the result.
func TestCleanupWithAnExportedCDPATH(t *testing.T) {
	t.Parallel()

	fix := newFixture(t)
	path := fix.addWorktree("one", "worktree-one")

	// The module root, which holds contrib/claude-code.
	moduleRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	env := append(slices.Clone(fix.env), "CLAUDE_PROJECT_DIR="+fix.repo, "CDPATH=.")
	got := run(t, moduleRoot, env, "", "sh", filepath.Join("contrib", "claude-code", "worktree-cleanup.sh"))
	wantCode(t, got, 0)
	wantContains(t, "stdout", got.stdout, "removed "+path+"\n")

	if exists(path) {
		t.Errorf("%s is still there", path)
	}
}
