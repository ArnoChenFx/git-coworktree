package main_test

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

// addScenario is a scenario for "add" that creates the worktree "w".
func addScenario(name string, setup func(*testing.T, *sandbox), args ...string) scenario {
	return newScenario(name, setup, append([]string{"add"}, args...)...).creating("w")
}

func gitDirEnv(sbx *sandbox) []string {
	return []string{"GIT_DIR=" + sbx.path("repo/.git")}
}

func altIndexEnv(sbx *sandbox) []string {
	return []string{"GIT_INDEX_FILE=" + sbx.path("alt-index")}
}

// TestAddParity runs "git worktree add" and "git coworktree add" on identical
// repositories and requires identical results, whether the command takes the
// copy-on-write path or passes through to git.
func TestAddParity(t *testing.T) {
	t.Parallel()

	groups := [][]scenario{
		branchScenarios(), fileScenarios(), lockScenarios(), hookScenarios(),
		errorScenarios(), placeScenarios(), sourceScenarios(), passthroughAddScenarios(),
	}

	for _, scen := range slices.Concat(groups...) {
		t.Run(scen.name, func(t *testing.T) {
			t.Parallel()
			compareScenario(t, scen)
		})
	}
}

func branchScenarios() []scenario {
	return []scenario{
		addScenario("implicit new branch", setupBasic, "../w"),
		addScenario("new branch", setupBasic, "-b", "feature", "../w"),
		addScenario("new branch at another commit", setupBasic, "-b", "feature", "../w", "other"),
		addScenario("reset an existing branch", setupBasic, "-B", "other", "../w"),
		addScenario("check out an existing branch", setupBasic, "../w", "other"),
		addScenario("detach", setupBasic, "--detach", "../w"),
		addScenario("detach at another commit", setupBasic, "-d", "../w", "other"),
		addScenario("detach by revision", setupBasic, "../w", "other~1"),
		addScenario("force a checked-out branch", setupBasic, "-f", "../w", "main"),
		addScenario("force twice", setupBasic, "-ff", "../w"),
		addScenario("tracking branch from a remote", setupRemote, "--track", "-b", "feat", "../w", "origin/main"),
		addScenario("no-track", setupRemote, "--no-track", "-b", "feat", "../w", "origin/main"),
		addScenario("guess a remote branch from the path", setupRemote, "--guess-remote", "../remoteonly").
			creating("remoteonly"),
		addScenario("guess a remote branch from the commit-ish", setupRemote, "../w", "remoteonly"),
		addScenario("relative paths", setupBasic, "--relative-paths", "../w"),
		addScenario("no relative paths", setupBasic, "--no-relative-paths", "../w"),
	}
}

// fileScenarios cover which files a checkout writes: differing commits, and a
// source whose dirty state must not leak.
func fileScenarios() []scenario {
	return []scenario{
		addScenario("files, modes and types differ at another commit", setupBasic, "-d", "../w", "other"),
		addScenario("dirty source", setupDirty, "../w"),
		addScenario("dirty source at another commit", setupDirty, "../w", "other"),
	}
}

func lockScenarios() []scenario {
	return []scenario{
		addScenario("quiet", setupBasic, "-q", "../w"),
		addScenario("quiet twice", setupBasic, "-qq", "-b", "feature", "../w"),
		addScenario("lock", setupBasic, "--lock", "../w"),
		addScenario("lock with a reason", setupBasic, "--lock", "--reason", "because", "../w"),
		addScenario("lock with an empty reason", setupBasic, "--lock", "--reason=", "../w"),
		addScenario("no-lock after lock", setupBasic, "--lock", "--no-lock", "../w"),
		addScenario("reason without lock", setupBasic, "--reason", "because", "../w"),
	}
}

func hookScenarios() []scenario {
	hooked := withHook(setupBasic, 0)

	return []scenario{
		addScenario("succeeding hook", hooked, "../w"),
		addScenario("failing hook", withHook(setupBasic, 3), "../w"),
		addScenario("hook with -q", hooked, "-q", "../w"),
		addScenario("hook with a detached HEAD", hooked, "-d", "../w", "other"),
		addScenario("hook from a subdirectory", hooked, "../../w").in("repo/dir"),

		// A relative core.hooksPath belongs to the repository the command runs in,
		// not to the new worktree.
		addScenario("relative hooksPath to an ignored directory", setupHusky, "../w"),
		addScenario("relative hooksPath to an ignored directory, from a subdirectory", setupHusky, "../../w").
			in("repo/dir"),
		addScenario("relative hooksPath given with -c", setupHuskyDir, "../w").withPre("-c", "core.hooksPath=.husky/_"),
		addScenario("relative hooksPath to a directory the target commit changes", setupTrackedHooks,
			"../w", "other"),
		addScenario("relative hooksPath to a changed directory, new branch", setupTrackedHooks,
			"-b", "nb", "../w", "other"),
	}
}

// errorScenarios fail in git's own checks, before or while creating the worktree.
func errorScenarios() []scenario {
	return []scenario{
		addScenario("branch checked out elsewhere", setupBasic, "../w", "main"),
		addScenario("invalid reference", setupBasic, "../w", "nonexistent"),
		addScenario("branch already exists", setupBasic, "-b", "other", "../w"),
		addScenario("path already exists", setupBasic, "../repo"),
		addScenario("track without a new branch", setupBasic, "--track", "../w", "other"),
		addScenario("conflicting -b and -d", setupBasic, "-b", "x", "--detach", "../w"),
		addScenario("no path", setupBasic, "-b", "x"),
		addScenario("too many arguments", setupBasic, "../w", "main", "extra"),
		addScenario("failing checkout removes the worktree", setupBadFilter, "../w").withPre(badFilter()...),
		addScenario("failing checkout keeps the branch", setupBadFilter, "-b", "kept", "../w").withPre(badFilter()...),
		addScenario("failing checkout through a symlinked path", setupSymlinkTarget, "../lnk").
			creating("lnk").withPre(badFilter()...),
	}
}

// badFilter makes the smudge filter that setupBadFilter's attributes name fail.
func badFilter() []string {
	return []string{"-c", "filter.bad.smudge=false", "-c", "filter.bad.required=true"}
}

// sourceScenarios vary what the new worktree is added from.
func sourceScenarios() []scenario {
	return []scenario{
		addScenario("sparse-checkout source", setupSparse, "../w"),
		addScenario("source with a submodule", setupSubmodule, "../w"),
		newScenario("from a linked worktree", setupLinked, "add", "../x").creating("x").in("w"),
		newScenario("from a subdirectory of a linked worktree", setupLinked, "add", "../../x").
			creating("x").in("w/dir"),
	}
}

// placeScenarios vary where and how the command runs.
func placeScenarios() []scenario {
	return []scenario{
		newScenario("bare repository", setupBare, "add", "../new").creating("new").in("bare").onRepo("bare"),
		newScenario("bare repository, new branch", setupBare, "add", "-b", "nb", "../new", "other").
			creating("new").in("bare").onRepo("bare"),
		newScenario("nested in the source", setupBasic, "add", "wt/nested").creating("repo/wt/nested"),
		addScenario("from a subdirectory", setupBasic, "../../w").in("repo/dir"),
		addScenario("with -C", setupBasic, "../w").in(".").withPre("-C", "repo"),
		addScenario("with -c", setupBasic, "../w").withPre("-c", "core.abbrev=12"),
		addScenario("with GIT_DIR", setupBasic, "../w").withEnv(gitDirEnv),
		addScenario("space in the path", setupBasic, "-b", "spaced", "../my wt").creating("my wt"),
		addScenario("unicode in the path", setupBasic, "-b", "unicode", "../\u00fcn\u00ef").creating("\u00fcn\u00ef"),
		addScenario("newline in the path", setupBasic, "-b", "newline", "../a\nb").creating("a\nb"),
	}
}

// passthroughAddScenarios are commands that git handles itself: the environment
// moves the index, or an option means something the checkout path doesn't do.
func passthroughAddScenarios() []scenario {
	return []scenario{
		addScenario("GIT_INDEX_FILE set", setupBasic, "../w").withEnv(altIndexEnv).unchecked(),
		addScenario("empty repository infers --orphan", setupEmpty, "../w").unchecked(),
		addScenario("empty repository with -b", setupEmpty, "-b", "newbranch", "../w").unchecked(),
		addScenario("--orphan", setupBasic, "--orphan", "../w").unchecked(),
		addScenario("--no-checkout", setupBasic, "--no-checkout", "../w").unchecked(),
		addScenario("--no-checkout then --checkout", setupBasic, "--no-checkout", "--checkout", "../w"),
		addScenario("help", setupBasic, "--help").unchecked(),
		addScenario("-h", setupBasic, "-h").unchecked(),
		addScenario("abbreviated option", setupBasic, "--det", "../w").unchecked(),
		addScenario("--end-of-options", setupBasic, "--end-of-options", "../w").unchecked(),
		addScenario("unknown option", setupBasic, "--frobnicate", "../w").unchecked(),
		addScenario("branch name that starts with equals", setupBasic, "-b=foo", "../w"),
		addScenario("equals in a short cluster", setupBasic, "-qb=foo", "../w"),
		addScenario("go test cluster", setupBasic, "-test.x", "../w").unchecked(),
		addScenario("value for a boolean option", setupBasic, "--detach=true", "../w").unchecked(),
		addScenario("value for a counted option", setupBasic, "--force=2", "../w").unchecked(),
		addScenario("value for a negation that clears a value", setupBasic, "--lock", "--no-reason=foo", "../w").unchecked(),
		addScenario("track with a mode", setupRemote, "--track=direct", "-b", "feat", "../w", "origin/main"),
	}
}

// TestHookEnvironment documents how the post-checkout hook's environment
// differs from native git, because "git hook run" supplies it. Git's own hook
// run unsets GIT_DIR and GIT_WORK_TREE; "git hook run" exports GIT_DIR, which
// points at the new worktree's admin directory, and GIT_PREFIX comes from the
// directory it runs in rather than the user's.
func TestHookEnvironment(t *testing.T) {
	t.Parallel()

	for _, tcase := range hookEnvCases() {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			scen := addScenario("hook", tcase.setup, tcase.path).in(tcase.cwd).withEnv(tcase.env).withPre(tcase.pre...)
			nativeBox, oursBox := newSandbox(t, "A"), newSandbox(t, "B")

			for _, box := range []*sandbox{nativeBox, oursBox} {
				scen.setup(t, box)
			}

			if got := scen.run(t, nativeBox, "worktree"); got.code != 0 {
				t.Fatalf("native add failed: %+v", got)
			}

			if got := scen.run(t, oursBox, "coworktree"); got.code != 0 {
				t.Fatalf("coworktree add failed: %+v", got)
			}

			assertHookEnv(t, hookEnv(t, nativeBox), hookEnv(t, oursBox), hookWant{
				prefix:   tcase.prefix,
				adminDir: oursBox.path("repo/.git/worktrees/w"),
				hooksDir: oursBox.path("repo/.husky/_"),
				hooks:    tcase.hooks,
			})
		})
	}
}

// hookEnvCase is one command line for TestHookEnvironment. hooks says how
// GIT_CONFIG_PARAMETERS differs; see assertHookEnv.
type hookEnvCase struct {
	name   string
	setup  func(*testing.T, *sandbox)
	cwd    string
	path   string
	pre    []string
	env    func(sbx *sandbox) []string
	prefix string
	hooks  hooksPathKind
}

func hookEnvCases() []hookEnvCase {
	hooked := withHook(setupBasic, 0)
	flag := []string{"-c", "core.hooksPath=.husky/_"}

	return []hookEnvCase{
		{name: "from the top level", setup: hooked, cwd: repoDir, path: pathW, pre: nil, env: nil,
			prefix: "", hooks: hooksPathUnset},
		{name: "from a subdirectory", setup: hooked, cwd: "repo/dir", path: "../../w", pre: nil, env: nil,
			prefix: "dir/", hooks: hooksPathUnset},
		// The user's GIT_DIR must not reach the hook.
		{name: "with GIT_DIR", setup: hooked, cwd: repoDir, path: pathW, pre: nil, env: gitDirEnv,
			prefix: "", hooks: hooksPathUnset},
		{name: "relative core.hooksPath from config", setup: setupHusky, cwd: repoDir, path: pathW, pre: nil,
			env: nil, prefix: "", hooks: hooksPathFromConfig},
		{name: "relative core.hooksPath from -c", setup: setupHuskyDir, cwd: repoDir, path: pathW, pre: flag,
			env: nil, prefix: "", hooks: hooksPathFromFlag},
	}
}

// pathW is where most scenarios add their worktree, from the repository.
const pathW = "../w"

// hooksPathKind is how a relative core.hooksPath reaches the repository.
type hooksPathKind int

const (
	// hooksPathUnset: core.hooksPath is unset or absolute, and the hook
	// environments match.
	hooksPathUnset hooksPathKind = iota
	// hooksPathFromConfig: set in the repository's config, so only coworktree
	// has GIT_CONFIG_PARAMETERS, where it passes the absolute path of the
	// invoking repository's hooks to "git hook run".
	hooksPathFromConfig
	// hooksPathFromFlag: set with "git -c", so both have GIT_CONFIG_PARAMETERS
	// and coworktree appends the absolute path.
	hooksPathFromFlag
)

// hookWant is what assertHookEnv expects.
type hookWant struct {
	prefix   string
	adminDir string
	hooksDir string
	hooks    hooksPathKind
}

// assertHookEnv checks the documented differences between the hook environment
// of native git and of coworktree, and that nothing else differs.
func assertHookEnv(t *testing.T, native, ours map[string]string, want hookWant) {
	t.Helper()

	if dir, ok := native["GIT_DIR"]; ok {
		t.Errorf("native hook has GIT_DIR=%s, want it unset", dir)
	}

	if ours["GIT_DIR"] != want.adminDir {
		t.Errorf("coworktree hook GIT_DIR = %q, want %q", ours["GIT_DIR"], want.adminDir)
	}

	if native["GIT_PREFIX"] != want.prefix || ours["GIT_PREFIX"] != "" {
		t.Errorf("GIT_PREFIX: native %q, want %q; coworktree %q, want empty",
			native["GIT_PREFIX"], want.prefix, ours["GIT_PREFIX"])
	}

	assertHooksParameters(t, native["GIT_CONFIG_PARAMETERS"], ours["GIT_CONFIG_PARAMETERS"], want)

	for _, env := range []map[string]string{native, ours} {
		delete(env, "GIT_DIR")
		delete(env, "GIT_PREFIX")
		delete(env, "GIT_CONFIG_PARAMETERS")
	}

	if !maps.Equal(native, ours) {
		t.Errorf("other hook variables differ: native %v, coworktree %v", native, ours)
	}
}

// assertHooksParameters checks GIT_CONFIG_PARAMETERS. coworktree runs the hook
// through "git -c core.hooksPath=<absolute> hook run" when a relative hooksPath
// would point somewhere else in the new worktree, so it gains that setting.
func assertHooksParameters(t *testing.T, native, ours string, want hookWant) {
	t.Helper()

	added := "'core.hooksPath'='" + want.hooksDir + "'"

	switch want.hooks {
	case hooksPathUnset:
		if native != ours {
			t.Errorf("GIT_CONFIG_PARAMETERS: native %q, coworktree %q; want equal", native, ours)
		}
	case hooksPathFromConfig:
		if native != "" || ours != added {
			t.Errorf("GIT_CONFIG_PARAMETERS: native %q, want empty; coworktree %q, want %q", native, ours, added)
		}
	case hooksPathFromFlag:
		given := "'core.hooksPath'='.husky/_'"
		if native != given || ours != given+" "+added {
			t.Errorf("GIT_CONFIG_PARAMETERS: native %q, want %q; coworktree %q, want %q",
				native, given, ours, given+" "+added)
		}
	}
}

// hookEnv returns the GIT_ variables that the hook in sbx recorded.
func hookEnv(t *testing.T, sbx *sandbox) map[string]string {
	t.Helper()

	data, err := os.ReadFile(sbx.path("hook-env.log"))
	if err != nil {
		t.Fatal(err)
	}

	env := map[string]string{}

	for line := range strings.Lines(string(data)) {
		key, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
		env[key] = value
	}

	return env
}
