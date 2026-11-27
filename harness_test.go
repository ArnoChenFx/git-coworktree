package main_test

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// result is the observable outcome of one process.
type result struct {
	code   int
	stdout string
	stderr string
}

// execIn runs name in dir with exactly env as its environment. An empty dir
// means the test process's working directory.
func execIn(t *testing.T, dir string, env []string, name string, args ...string) result {
	t.Helper()

	var stdout, stderr bytes.Buffer

	//nolint:gosec // Tests choose the program and arguments.
	cmd := exec.CommandContext(t.Context(), name, args...)
	cmd.Dir = dir
	cmd.Env = env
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

// baseEnv returns a hermetic environment for git rooted at home: no user or
// system config, fixed identities and dates so that OIDs are deterministic, and
// the freshly built git-coworktree first on PATH.
func baseEnv(home string) []string {
	empty := filepath.Join(home, "gitconfig")

	return []string{
		"PATH=" + os.Getenv(binDirEnv) + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + home,
		"TMPDIR=" + os.TempDir(),
		"GIT_CONFIG_GLOBAL=" + empty,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=A U Thor",
		"GIT_AUTHOR_EMAIL=author@example.com",
		"GIT_AUTHOR_DATE=2000-01-01T00:00:00Z",
		"GIT_COMMITTER_NAME=C O Mitter",
		"GIT_COMMITTER_EMAIL=committer@example.com",
		"GIT_COMMITTER_DATE=2000-01-01T00:00:00Z",
		"GIT_TERMINAL_PROMPT=0",
		"LC_ALL=C",
	}
}

// sandbox is one deterministic filesystem tree. Setup builds the same tree in
// two sandboxes, so that native git runs in one and git-coworktree in the other.
type sandbox struct {
	root string
	env  []string
}

// newSandbox creates an empty sandbox under t.TempDir.
func newSandbox(t *testing.T, name string) *sandbox {
	t.Helper()

	// t.TempDir can sit behind a symlink (/var on macOS), and git reports
	// resolved paths, so resolve it once here.
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	root := filepath.Join(parent, name)

	err = os.MkdirAll(filepath.Join(root, "home"), 0o750)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(filepath.Join(root, "home", "gitconfig"), nil, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	return &sandbox{root: root, env: baseEnv(filepath.Join(root, "home"))}
}

// path joins rel onto the world root.
func (sbx *sandbox) path(rel string) string {
	return filepath.Join(sbx.root, rel)
}

// git runs git in the repo directory and fails the test on error.
func (sbx *sandbox) git(t *testing.T, args ...string) string {
	t.Helper()

	got := execIn(t, sbx.path("repo"), sbx.env, "git", args...)
	if got.code != 0 {
		t.Fatalf("git %s: exit %d: %s", strings.Join(args, " "), got.code, got.stderr)
	}

	return got.stdout
}

// write creates the file rel, with parent directories.
func (sbx *sandbox) write(t *testing.T, rel, content string) {
	t.Helper()

	err := os.MkdirAll(filepath.Dir(sbx.path(rel)), 0o750)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(sbx.path(rel), []byte(content), 0o600)
	if err != nil {
		t.Fatal(err)
	}
}

// scenario is one parity case: the same setup and arguments run through native
// "git worktree" and through "git coworktree".
type scenario struct {
	name  string
	setup func(t *testing.T, sbx *sandbox)
	// args follow "git worktree" or "git coworktree".
	args []string
	// cwd is relative to the sandbox root.
	cwd string
	// env is added to the hermetic environment.
	env []string
}

func newScenario(name string, setup func(t *testing.T, sbx *sandbox), args ...string) scenario {
	return scenario{name: name, setup: setup, args: args, cwd: "repo", env: nil}
}

// outcome is what a scenario produced in one sandbox.
type outcome struct {
	result result
	// state is repository state after the run, for the scenario to compare.
	state map[string]string
}

// runScenario sets up a fresh sandbox and runs "git <sub> args" in it.
func runScenario(t *testing.T, scen scenario, name, sub string) (*sandbox, outcome) {
	t.Helper()

	sbx := newSandbox(t, name)
	scen.setup(t, sbx)

	env := slices.Concat(sbx.env, scen.env)
	got := execIn(t, sbx.path(scen.cwd), env, "git", append([]string{sub}, scen.args...)...)

	return sbx, outcome{
		result: got,
		state: map[string]string{
			"worktree list": sbx.git(t, "worktree", "list", "--porcelain"),
		},
	}
}

// normalize rewrites the root of the git-coworktree sandbox to the root of the
// native one, so outputs from the two can be compared.
func normalize(s string, native, ours *sandbox) string {
	return strings.ReplaceAll(s, ours.root, native.root)
}

// compareScenario runs scen natively in one sandbox and through git-coworktree
// in another, and reports every difference.
func compareScenario(t *testing.T, scen scenario) {
	t.Helper()

	nativeBox, native := runScenario(t, scen, "A", "worktree")
	oursBox, ours := runScenario(t, scen, "B", "coworktree")

	if ours.result.code != native.result.code {
		t.Errorf("exit code: native %d, coworktree %d", native.result.code, ours.result.code)
	}

	diff(t, "stdout", native.result.stdout, normalize(ours.result.stdout, nativeBox, oursBox))
	diff(t, "stderr", native.result.stderr, normalize(ours.result.stderr, nativeBox, oursBox))

	for key, want := range native.state {
		diff(t, key, want, normalize(ours.state[key], nativeBox, oursBox))
	}
}

func diff(t *testing.T, what, want, got string) {
	t.Helper()

	if want != got {
		t.Errorf("%s differs:\n--- native\n%s\n--- coworktree\n%s", what, want, got)
	}
}
