package main_test

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// result is the observable outcome of one process. signal is the signal that
// killed it, or 0.
type result struct {
	code   int
	signal int
	stdout string
	stderr string
}

// status is what a shell reports for the process: its exit code, or 128 plus the
// signal that killed it.
func (res result) status() int {
	if res.signal != 0 {
		return shellSignalBase + res.signal
	}

	return res.code
}

// shellSignalBase is what shells add to a signal number.
const shellSignalBase = 128

// resultOf turns the outcome of cmd.Run or cmd.Wait into a result.
func resultOf(t *testing.T, err error, stdout, stderr *bytes.Buffer) result {
	t.Helper()

	res := result{code: 0, signal: 0, stdout: stdout.String(), stderr: stderr.String()}
	if err == nil {
		return res
	}

	exitErr, isExit := errors.AsType[*exec.ExitError](err)
	if !isExit {
		t.Fatalf("run: %v", err)
	}

	res.code = exitErr.ExitCode()

	status, hasStatus := exitErr.Sys().(syscall.WaitStatus)
	if hasStatus && status.Signaled() {
		res.signal = int(status.Signal())
	}

	return res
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

	return resultOf(t, cmd.Run(), &stdout, &stderr)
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
		// Git prints progress such as "Updating files" once an operation has
		// run for two seconds (progress.c), so a slow run on either side would
		// differ in stderr. The tests compare everything else.
		"GIT_PROGRESS_DELAY=3600",
		"LC_ALL=C",
	}
}

// repoDir is the repository that setups create inside a sandbox.
const repoDir = "repo"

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

// path joins rel onto the sandbox root.
func (sbx *sandbox) path(rel string) string {
	return filepath.Join(sbx.root, rel)
}

// git runs git in dir (relative to the root) and fails the test on error.
func (sbx *sandbox) git(t *testing.T, dir string, args ...string) string {
	t.Helper()

	got := execIn(t, sbx.path(dir), sbx.env, "git", args...)
	if got.code != 0 {
		t.Fatalf("git %s in %s: exit %d: %s", strings.Join(args, " "), dir, got.code, got.stderr)
	}

	return got.stdout
}

// write creates the file rel, with parent directories, and gives it perm.
func (sbx *sandbox) write(t *testing.T, rel, content string, perm os.FileMode) {
	t.Helper()

	err := os.MkdirAll(filepath.Dir(sbx.path(rel)), 0o750)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(sbx.path(rel), []byte(content), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	// WriteFile applies the umask, and a fixed mode is the point here.
	err = os.Chmod(sbx.path(rel), perm)
	if err != nil {
		t.Fatal(err)
	}
}

// symlink creates the symbolic link rel pointing at target.
func (sbx *sandbox) symlink(t *testing.T, rel, target string) {
	t.Helper()

	err := os.MkdirAll(filepath.Dir(sbx.path(rel)), 0o750)
	if err != nil {
		t.Fatal(err)
	}

	err = os.Symlink(target, sbx.path(rel))
	if err != nil {
		t.Fatal(err)
	}
}

// remove deletes rel, a file or a tree.
func (sbx *sandbox) remove(t *testing.T, rel string) {
	t.Helper()

	err := os.RemoveAll(sbx.path(rel))
	if err != nil {
		t.Fatal(err)
	}
}

// scenario is one parity case: the same setup and arguments run through native
// "git worktree" and through "git coworktree".
type scenario struct {
	name  string
	setup func(t *testing.T, sbx *sandbox)
	// pre holds git's global options, such as -C and -c.
	pre []string
	// args follow "git worktree" or "git coworktree".
	args []string
	// cwd is relative to the sandbox root.
	cwd string
	// repo is the repository, relative to the sandbox root, whose refs and
	// worktree list are compared.
	repo string
	// env adds variables to the hermetic environment.
	env func(sbx *sandbox) []string
	// target is where the command creates a worktree, relative to the sandbox
	// root. Empty when it creates none.
	target string
	// cleanStatus requires "git status" in the new worktree to print nothing.
	cleanStatus bool
}

func newScenario(name string, setup func(t *testing.T, sbx *sandbox), args ...string) scenario {
	return scenario{
		name: name, setup: setup, pre: nil, args: args, cwd: repoDir, repo: repoDir,
		env: nil, target: "", cleanStatus: false,
	}
}

// creating marks the scenario as one that adds a worktree at target, which
// must then be clean.
func (scen scenario) creating(target string) scenario {
	scen.target = target
	scen.cleanStatus = true

	return scen
}

// unchecked drops the requirement that the new worktree is clean, for commands
// that leave it empty or unindexed on purpose.
func (scen scenario) unchecked() scenario {
	scen.cleanStatus = false

	return scen
}

func (scen scenario) in(cwd string) scenario {
	scen.cwd = cwd

	return scen
}

func (scen scenario) withPre(pre ...string) scenario {
	scen.pre = pre

	return scen
}

func (scen scenario) withEnv(env func(sbx *sandbox) []string) scenario {
	scen.env = env

	return scen
}

// onRepo names the repository to compare when it is not "repo".
func (scen scenario) onRepo(repo string) scenario {
	scen.repo = repo

	return scen
}

// invocation returns the working directory, environment and arguments of
// "git <pre> <sub> <args>" in a sandbox that scen.setup has built.
func (scen scenario) invocation(sbx *sandbox, sub string) (string, []string, []string) {
	env := sbx.env
	if scen.env != nil {
		env = append(slices.Clip(env), scen.env(sbx)...)
	}

	return sbx.path(scen.cwd), env, append(append(slices.Clone(scen.pre), sub), scen.args...)
}

// run runs "git <pre> <sub> <args>" in a sandbox that scen.setup has built.
func (scen scenario) run(t *testing.T, sbx *sandbox, sub string) result {
	t.Helper()

	dir, env, args := scen.invocation(sbx, sub)

	return execIn(t, dir, env, "git", args...)
}

// compareScenario builds two identical sandboxes, runs scen natively in one and
// through git-coworktree in the other, and reports every difference in exit
// code, output and state. Paths of the second sandbox are rewritten to the
// first's.
func compareScenario(t *testing.T, scen scenario) {
	t.Helper()

	compareRuns(t, scen, true, func(t *testing.T, scen scenario, sbx *sandbox, sub string) result {
		t.Helper()

		return scen.run(t, sbx, sub)
	})
}

// compareRuns is compareScenario with the way to run the command left to run,
// which gets the sandbox and "worktree" or "coworktree". It compares stdout and
// stderr only if output is true.
func compareRuns(t *testing.T, scen scenario, output bool, run func(*testing.T, scenario, *sandbox, string) result) {
	t.Helper()

	nativeBox := newSandbox(t, "A")
	oursBox := newSandbox(t, "B")

	scen.setup(t, nativeBox)
	scen.setup(t, oursBox)

	native := run(t, scen, nativeBox, "worktree")
	ours := run(t, scen, oursBox, "coworktree")

	toNative := func(s string) string { return strings.ReplaceAll(s, oursBox.root, nativeBox.root) }

	if ours.code != native.code || ours.signal != native.signal {
		t.Errorf("exit: native code %d signal %d, coworktree code %d signal %d",
			native.code, native.signal, ours.code, ours.signal)
	}

	if output {
		diff(t, "stdout", native.stdout, toNative(ours.stdout))
		diff(t, "stderr", native.stderr, toNative(ours.stderr))
	}

	compareStates(t, scen,
		capture(t, nativeBox, scen, func(s string) string { return s }),
		capture(t, oursBox, scen, toNative),
		native.code == 0)
}

// compareStates reports every difference between the states of the two
// sandboxes. succeeded says the command succeeded, so that the new worktree
// must be clean if the scenario requires it.
func compareStates(t *testing.T, scen scenario, want, got map[string]string, succeeded bool) {
	t.Helper()

	for key := range want {
		diff(t, key, want[key], got[key])
	}

	for key := range got {
		if _, ok := want[key]; !ok {
			t.Errorf("only coworktree captured %q", key)
		}
	}

	if scen.cleanStatus && succeeded {
		for _, state := range []map[string]string{want, got} {
			if status := state["worktree: status"]; status != "" {
				t.Errorf("new worktree is not clean:\n%s", status)
			}
		}
	}
}

func diff(t *testing.T, what, want, got string) {
	t.Helper()

	if want != got {
		t.Errorf("%s differs:\n--- native\n%s\n--- coworktree\n%s", what, want, got)
	}
}
