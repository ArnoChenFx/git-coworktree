//go:build !windows

package main_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// capture records everything about a scenario's outcome that must match native
// git: the repository's worktree list, refs and config, the admin directories of
// all linked worktrees, and, when the scenario creates one, the new worktree's
// files and metadata, index with each entry's tag, HEAD, ORIG_HEAD and reflog.
// rewrite maps paths of this sandbox to the ones the comparison uses.
func capture(t *testing.T, sbx *sandbox, scen scenario, rewrite func(string) string) map[string]string {
	t.Helper()

	state := map[string]string{}
	query := func(dir string, env []string, args ...string) string {
		t.Helper()

		got := execIn(t, sbx.path(dir), append(slices.Clone(sbx.env), env...), "git", args...)

		return rewrite(fmt.Sprintf("exit %d\n%s%s", got.code, got.stdout, got.stderr))
	}

	state["repo: worktree list"] = query(scen.repo, nil, "worktree", "list", "--porcelain")
	state["repo: refs"] = query(scen.repo, nil, "for-each-ref", "--format=%(refname) %(objectname) %(upstream)")
	state["repo: config"] = query(scen.repo, nil, "config", "--local", "--list")
	state["repo: status"] = query(scen.repo, nil, "status", "--porcelain")

	common := strings.TrimSpace(sbx.git(t, scen.repo, "rev-parse", "--path-format=absolute", "--git-common-dir"))
	// A split index is named after its checksum, which covers the stat data, so
	// its name and bytes differ between two runs. Whether there is one doesn't.
	state["repo: admin dirs"] = walk(t, filepath.Join(common, "worktrees"), rewrite, "index", sharedIndexGlob)

	shared, err := filepath.Glob(filepath.Join(common, "worktrees", "*", sharedIndexGlob))
	if err != nil {
		t.Fatal(err)
	}

	state["repo: shared indexes"] = strconv.Itoa(len(shared))

	// A scenario that sets GIT_INDEX_FILE decides where git writes an index.
	alt := sbx.path("alt-index")

	_, err = os.Stat(alt)
	if err == nil {
		state["alt index"] = query(scen.repo, []string{"GIT_INDEX_FILE=" + alt}, "ls-files", "-s")
	}

	hookLog, err := os.ReadFile(sbx.path("hook.log"))
	if err == nil {
		state["hook log"] = rewrite(string(hookLog))
	}

	if scen.target == "" {
		return state
	}

	info, err := os.Lstat(sbx.path(scen.target))
	if err != nil {
		state["worktree: exists"] = "no"

		return state
	}

	// The path may be a symlink. Record that, and whether it still leads
	// somewhere, then describe what it leads to.
	state["worktree: exists"] = "yes, " + info.Mode().Type().String()

	captureWorktree(t, sbx, scen, rewrite, state)

	return state
}

// statusIn returns "git status --porcelain" in the new worktree dir, with the
// configuration that decides how files are converted: the scenario's -c options
// and its GIT_ATTR_* and GIT_CONFIG_* variables. A worktree that checkout wrote
// under such a setting differs from its index under any other, and which files
// git then calls modified depends on where a second boundary falls in its
// racy-timestamp check. With the setting, status says whether the files are what
// the checkout meant to write. The source repository isn't written by a
// checkout, and a failing filter in the setting would make its status depend on
// whether git hashes a file, so its status runs without.
func (scen scenario) statusIn(t *testing.T, sbx *sandbox, dir string, rewrite func(string) string) string {
	t.Helper()

	var args, env []string

	for i := 0; i+1 < len(scen.pre); i++ {
		if scen.pre[i] == "-c" {
			args = append(args, "-c", scen.pre[i+1])
		}
	}

	env = slices.Clone(sbx.env)

	if scen.env != nil {
		for _, kv := range scen.env(sbx) {
			if strings.HasPrefix(kv, "GIT_ATTR_") || strings.HasPrefix(kv, "GIT_CONFIG_") {
				env = append(env, kv)
			}
		}
	}

	got := execIn(t, sbx.path(dir), env, "git", append(args, "status", "--porcelain")...)

	return rewrite(fmt.Sprintf("exit %d\n%s%s", got.code, got.stdout, got.stderr))
}

// captureWorktree adds to state what the scenario's new worktree contains. The
// path may be a symlink, so it records whether the path still leads somewhere,
// then describes what it leads to.
func captureWorktree(t *testing.T, sbx *sandbox, scen scenario, rewrite func(string) string, state map[string]string) {
	t.Helper()

	query := func(args ...string) string {
		t.Helper()

		got := execIn(t, sbx.path(scen.target), slices.Clone(sbx.env), "git", args...)

		return rewrite(fmt.Sprintf("exit %d\n%s%s", got.code, got.stdout, got.stderr))
	}

	resolved, err := filepath.EvalSymlinks(sbx.path(scen.target))
	if err != nil {
		state["worktree: resolves"] = "no"

		return
	}

	state["worktree: resolves"] = "yes"
	state["worktree: files"] = walk(t, resolved, rewrite)
	state["worktree: index"] = query("ls-files", "-s")
	// The tag is the entry's assume-unchanged and skip-worktree state, which
	// "ls-files -s" doesn't show: core.ignoreStat marks the entries it writes.
	state["worktree: index tags"] = query("ls-files", "-v")
	state["worktree: index version"] = query("update-index", "--show-index-version")
	state["worktree: status"] = strings.TrimPrefix(scen.statusIn(t, sbx, scen.target, rewrite), "exit 0\n")
	state["worktree: HEAD"] = query("rev-parse", "HEAD") + query("symbolic-ref", "-q", "HEAD")
	state["worktree: ORIG_HEAD"] = query("rev-parse", "--verify", "-q", "ORIG_HEAD")
	state["worktree: reflog"] = query("log", "-g", "--format=%H %gd %gs", "HEAD")
	state["worktree: branch config"] = query("config", "--local", "--get-regexp", `^branch\.`)
}

// sharedIndexGlob matches the file name of a split index's shared part.
const sharedIndexGlob = "sharedindex.*"

// walk describes every entry below root, sorted by path: type and permission
// bits, BSD flags, extended attributes, and the bytes of a file or the target of
// a symlink. Names that match a pattern of skip are ignored. rewrite is applied
// to contents before they are hashed, so absolute paths inside files compare
// equal.
func walk(t *testing.T, root string, rewrite func(string) string, skip ...string) string {
	t.Helper()

	_, err := os.Lstat(root)
	if errors.Is(err, fs.ErrNotExist) {
		return "(absent)"
	}

	var lines []string

	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if path == root || skips(skip, entry.Name()) {
			return nil
		}

		line, err := describe(root, path, rewrite)
		if err != nil {
			return err
		}

		lines = append(lines, line)

		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}

	return strings.Join(lines, "\n")
}

// skips reports whether name matches one of the patterns.
func skips(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool {
		matched, err := filepath.Match(pattern, name)

		return err == nil && matched
	})
}

// describe returns one line for the entry at path: its path below root, type and
// permission bits, BSD flags, extended attributes, and the bytes of a file or
// the target of a symlink.
func describe(root, path string, rewrite func(string) string) (string, error) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return "", fmt.Errorf("relative path of %s: %w", path, err)
	}

	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("stat %s: %w", path, err)
	}

	attrs, err := xattrs(path)
	if err != nil {
		return "", err
	}

	line := fmt.Sprintf("%s\t%v\tflags=%s\txattrs=%s", rel, info.Mode(), bsdFlags(info), attrs)

	switch {
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(path)
		if err != nil {
			return "", fmt.Errorf("read link %s: %w", path, err)
		}

		return line + "\t-> " + rewrite(target), nil
	case info.Mode().IsRegular():
		content, err := os.ReadFile(path) //nolint:gosec // The tests read files under their own temp dir.
		if err != nil {
			return "", fmt.Errorf("read %s: %w", path, err)
		}

		// The length is the rewritten one, because the sandboxes' paths can differ
		// in length.
		rewritten := rewrite(string(content))
		sum := sha256.Sum256([]byte(rewritten))

		return fmt.Sprintf("%s\t%s %d", line, hex.EncodeToString(sum[:]), len(rewritten)), nil
	default:
		return line, nil
	}
}
