//go:build !windows

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix" //nolint:depguard // x/sys is a declared dependency; the tests create a FIFO.

	"go.dw1.io/git-coworktree/internal/reflink" //nolint:depguard // the module's own clone primitive; depguard's default list denies every non-stdlib import.
)

// Entries and reasons that the tests below write more than once.
const (
	dotEnv       = ".env"
	cacheDir     = "cache/"
	dirSlash     = "dir/"
	vendorDir    = "vendor/"
	packagesDir  = "packages/"
	modulesDir   = "node_modules/"
	modulesName  = "node_modules"
	existsReason = "destination exists"
	pipeName     = "pipe"
	keepDat      = "cache/keep.dat"
	abDir        = "a/b/"
	dirName      = "dir"
	localJSON    = "config/local.json"
	abcPath      = "a/b/c"
	dirEnv       = "dir/.env"
	claudeDir    = ".claude/"
	modulePath   = "node_modules/pkg/index.js"
	innerModules = "pkg/inner/node_modules/"
)

var errBoom = errors.New("boom")

// listing joins records as git prints them with -z.
func listing(records ...string) []byte {
	var out bytes.Buffer

	for _, rec := range records {
		out.WriteString(rec)
		out.WriteByte(0)
	}

	return out.Bytes()
}

// entryCase is one call of selectEntries.
type entryCase struct {
	name    string
	ignored []string
	listed  []string
	want    []string
}

func entryCases() []entryCase {
	return []entryCase{
		{
			// The listings that git 2.50.1 printed for the test repository: .env.local
			// is ignored but not listed, cache/skip.tmp is listed but not ignored,
			// and build/ is ignored but not listed.
			"the test repository",
			[]string{dotEnv, ".env.local", "build/", keepDat, localJSON, modulesDir},
			[]string{dotEnv, cacheDir, localJSON, modulesDir, "notignored.txt"},
			[]string{dotEnv, keepDat, localJSON, modulesDir},
		},
		{
			"a listed file in a wholly ignored directory",
			[]string{"out/"}, []string{"out/a.txt"}, []string{"out/a.txt"},
		},
		{
			"an ignored directory in a listed directory",
			[]string{"app/cache/"}, []string{"app/"}, []string{"app/cache/"},
		},
		{
			"the topmost of nested entries",
			[]string{"a/", abDir, abcPath}, []string{"a/", abcPath}, []string{"a/"},
		},
		{
			"a prefix that isn't a directory",
			[]string{"foo.txt", "foobar/"}, []string{"foo"}, nil,
		},
		{"nothing listed", []string{dotEnv}, nil, nil},
		{"nothing ignored", nil, []string{dotEnv}, nil},
	}
}

func TestSelectEntries(t *testing.T) {
	t.Parallel()

	for _, tcase := range entryCases() {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			got := selectEntries(listing(tcase.ignored...), listing(tcase.listed...))
			if !slices.Equal(got, tcase.want) {
				t.Errorf("selectEntries = %q, want %q", got, tcase.want)
			}
		})
	}
}

// incTree creates the directories and the files below base, as paths with
// slashes. A path that ends in a slash is a directory, and the other is an empty
// file.
func incTree(t *testing.T, base string, paths ...string) {
	t.Helper()

	for _, rel := range paths {
		full := filepath.Join(base, rel)

		if strings.HasSuffix(rel, "/") {
			err := os.MkdirAll(full, 0o750)
			if err != nil {
				t.Fatal(err)
			}

			continue
		}

		incPut(t, base, rel, "")
	}
}

func TestOutsideWorktrees(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	incTree(t, base, "src/.claude/worktrees/x/", "src/pkg/inner/", "src/pkg/inner2/", "src/pkg/inn", "elsewhere/w/")

	root := filepath.Join(base, "src")

	others := []string{
		filepath.Join(root, ".claude", "worktrees", "x"), filepath.Join(root, "pkg", "inner"),
		filepath.Join(base, "elsewhere", "w"),
	}

	tests := []struct {
		name    string
		entries []string
		want    []string
	}{
		{"an entry that contains a worktree", []string{claudeDir, dotEnv}, []string{dotEnv}},
		{"an entry inside a worktree", []string{innerModules}, nil},
		{"a worktree directory itself", []string{"pkg/inner/"}, nil},
		{"a sibling with a common prefix", []string{"pkg/inner2/", "pkg/inn"}, []string{"pkg/inner2/", "pkg/inn"}},
		{"unrelated entries", []string{modulesDir, "x/y"}, []string{modulesDir, "x/y"}},
	}

	for _, tcase := range tests {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			got, err := outsideWorktrees(slices.Clone(tcase.entries), root, others)
			if err != nil {
				t.Fatal(err)
			}

			if !slices.Equal(got, tcase.want) {
				t.Errorf("outsideWorktrees = %q, want %q", got, tcase.want)
			}
		})
	}
}

func TestOutsideWorktreesKeepsEntriesOfANestedSource(t *testing.T) {
	t.Parallel()

	// The source is a linked worktree inside the main one, as in Claude Code's
	// ".claude/worktrees/<name>" layout. The main worktree encloses the source, so
	// it can't contain or hold any of the source's entries.
	base := t.TempDir()
	incTree(t, base, "main/.claude/worktrees/x/pkg/inner/", "main/.claude/worktrees/y/")

	main := filepath.Join(base, "main")
	root := filepath.Join(main, ".claude", "worktrees", "x")

	others := []string{
		main, filepath.Join(main, ".claude", "worktrees", "y"), filepath.Join(root, "pkg", "inner"),
	}

	entries := []string{dotEnv, modulesDir, innerModules, claudeDir}
	want := []string{dotEnv, modulesDir, claudeDir}

	got, err := outsideWorktrees(slices.Clone(entries), root, others)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(got, want) {
		t.Errorf("outsideWorktrees = %q, want %q", got, want)
	}
}

func TestOutsideWorktreesComparesFilesNotSpellings(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	incTree(t, base, "src/.claude/worktrees/x/", "src/pkg/inner/")

	root := filepath.Join(base, "src")

	// Git keeps the path as it was typed, so a worktree can be spelled in a way
	// that no prefix of an entry's path matches: here through a symlink.
	for link, target := range map[string]string{"alias": ".claude", "inner-alias": "pkg/inner"} {
		err := os.Symlink(target, filepath.Join(root, link))
		if err != nil {
			t.Fatal(err)
		}
	}

	others := []string{
		filepath.Join(root, "alias", "worktrees", "x"), filepath.Join(root, "inner-alias"),
	}

	entries := []string{dotEnv, claudeDir, innerModules, modulesDir}
	want := []string{dotEnv, modulesDir}

	got, err := outsideWorktrees(slices.Clone(entries), root, others)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(got, want) {
		t.Errorf("outsideWorktrees = %q, want %q", got, want)
	}
}

func TestOutsideWorktreesOnACaseInsensitiveFileSystem(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	incTree(t, base, "src/.claude/worktrees/x/")

	root := filepath.Join(base, "src")

	_, err := os.Stat(filepath.Join(root, ".CLAUDE"))
	if err != nil {
		t.Skip("the file system tells .claude from .CLAUDE")
	}

	// "git worktree add .Claude/worktrees/x" while .claude exists keeps the
	// typed spelling.
	others := []string{filepath.Join(root, ".Claude", "worktrees", "x")}

	got, err := outsideWorktrees([]string{dotEnv, claudeDir}, root, others)
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{dotEnv}; !slices.Equal(got, want) {
		t.Errorf("outsideWorktrees = %q, want %q", got, want)
	}
}

func TestOutsideWorktreesKeepsExcludingByTextAWorktreeThatIsGone(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	incTree(t, base, "src/.claude/")

	root := filepath.Join(base, "src")
	others := []string{filepath.Join(root, ".claude", "worktrees", "gone")}

	// There is no file to compare, so the text decides, as it always did.
	got, err := outsideWorktrees([]string{dotEnv, claudeDir}, root, others)
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{dotEnv}; !slices.Equal(got, want) {
		t.Errorf("outsideWorktrees = %q, want %q", got, want)
	}
}

func TestOutsideWorktreesFailsClosed(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("root can stat what a mode hides")
	}

	base := t.TempDir()
	incTree(t, base, "src/locked/inner/")

	root := filepath.Join(base, "src")
	locked := filepath.Join(root, "locked")

	err := os.Chmod(locked, 0)
	if err != nil {
		t.Fatal(err)
	}

	// Removing the directory needs its mode back.
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) }) //nolint:gosec // The test's own directory.

	// Whether the worktree overlaps the entries can't be told, so none is kept,
	// and the caller learns why.
	got, err := outsideWorktrees([]string{dotEnv, modulesDir}, root, []string{filepath.Join(locked, "inner")})
	if !errors.Is(err, fs.ErrPermission) {
		t.Errorf("error = %v, want one that wraps %v", err, fs.ErrPermission)
	}

	if len(got) != 0 {
		t.Errorf("outsideWorktrees = %q, want no entry", got)
	}
}

func TestOutsideWorktreesFailsWithoutTheRoot(t *testing.T) {
	t.Parallel()

	got, err := outsideWorktrees([]string{dotEnv}, filepath.Join(t.TempDir(), "gone"), nil)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error = %v, want one that wraps %v", err, fs.ErrNotExist)
	}

	if len(got) != 0 {
		t.Errorf("outsideWorktrees = %q, want no entry", got)
	}
}

func TestAncestors(t *testing.T) {
	t.Parallel()

	for entry, want := range map[string][]string{
		dotEnv:     nil,
		modulesDir: nil,
		"a/b":      {"a/"},
		abDir:      {"a/"},
		"a/b/c/d":  {"a/", abDir, "a/b/c/"},
	} {
		got := slices.Collect(ancestors(entry))
		if !slices.Equal(got, want) {
			t.Errorf("ancestors(%q) = %q, want %q", entry, got, want)
		}
	}
}

// decideCase is one call of decide. kinds is what the target holds, by path in
// the form that decide asks with, and tracked what the indexes track.
type decideCase struct {
	name    string
	entry   string
	kinds   map[string]fileKind
	tracked []string
	place   bool
	reason  string
}

func decideCases() []decideCase {
	existingPackages := map[string]fileKind{packagesDir: kindDir}

	return []decideCase{
		{"an entry in the root", modulesDir, nil, nil, true, ""},
		{"a file in an existing directory", dirEnv, map[string]fileKind{dirSlash: kindDir}, nil, true, ""},
		{"the destination is a file", dotEnv, map[string]fileKind{dotEnv: kindOther}, nil, false, existsReason},
		{
			// The target's commit tracks vendor/README, which the source ignores
			// along with the rest of vendor/.
			"the destination is a directory the target tracks", vendorDir,
			map[string]fileKind{vendorDir: kindDir}, []string{vendorDir, "vendor/README"}, false, existsReason,
		},
		{"the destination is a symlink", cacheDir, map[string]fileKind{cacheDir: kindOther}, nil, false, existsReason},
		{
			"a parent is a file", "dir/x/.env",
			map[string]fileKind{dirSlash: kindOther}, nil, false, "dir is not a directory",
		},
		{
			"a parent is a symlink to a directory", dirEnv,
			map[string]fileKind{dirSlash: kindOther}, nil, false, "dir is not a directory",
		},
		{
			// Placement case 1: the cone leaves packages/x out of the target, and the
			// source tracks it.
			"the missing parent is tracked by the source", "packages/x/node_modules/",
			existingPackages, []string{packagesDir, "packages/x/", "packages/x/a.js"}, false, "packages/x/ is tracked",
		},
		{
			// Case 2: a file inside a wholly ignored directory.
			"a file in a missing directory that nothing tracks", keepDat, nil, nil, true, "",
		},
		{
			// Case 3: only the target's commit tracks packages/new, which the cone
			// leaves out, so the source's leftover ignored directory has no home.
			"the missing parent is tracked by the target", "packages/new/node_modules/",
			existingPackages, []string{packagesDir, "packages/new/", "packages/new/b.js"}, false, "packages/new/ is tracked",
		},
		{
			// Case 4: neither index tracks old/.
			"a leftover ignored directory under an untracked directory", "old/cache/",
			existingPackages, []string{packagesDir, "packages/a.js"}, true, "",
		},
		{
			"only the topmost missing directory counts", "a/b/c/.env",
			map[string]fileKind{"a/": kindDir}, []string{abDir, "a/b/c/", "a/b/c/x"}, false, "a/b/ is tracked",
		},
		{
			"a missing destination that is tracked", localJSON,
			map[string]fileKind{"config/": kindDir}, []string{"config/", localJSON}, false,
			"config/local.json is tracked",
		},
	}
}

func TestDecide(t *testing.T) {
	t.Parallel()

	for _, tcase := range decideCases() {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			tracked := trackedPaths{}

			for _, tracks := range tcase.tracked {
				tracked[tracks] = true
			}

			kindOf := func(where string) (fileKind, error) { return tcase.kinds[where], nil }

			got, err := decide(tcase.entry, tracked.has, kindOf)
			if err != nil {
				t.Fatal(err)
			}

			if got.place != tcase.place || got.reason != tcase.reason {
				t.Errorf("decide(%q) = %+v, want place %v, reason %q", tcase.entry, got, tcase.place, tcase.reason)
			}
		})
	}
}

func TestDecideReportsAnUnreadableDirectory(t *testing.T) {
	t.Parallel()

	_, err := decide(abcPath, func(string) bool { return false }, func(string) (fileKind, error) {
		return kindNone, errBoom
	})
	if !errors.Is(err, errBoom) {
		t.Errorf("decide = %v, want the error of kindOf", err)
	}
}

func TestTrackedPathsAddsParents(t *testing.T) {
	t.Parallel()

	tracked := trackedPaths{}
	tracked.add(listing("top.txt", "dir/sub/b.txt"))

	for _, want := range []string{"top.txt", dirSlash, "dir/sub/", "dir/sub/b.txt"} {
		if !tracked.has(want) {
			t.Errorf("%q is not tracked", want)
		}
	}

	for _, not := range []string{dirName, "dir/sub", "sub/", "b.txt"} {
		if tracked.has(not) {
			t.Errorf("%q is tracked", not)
		}
	}
}

func TestTempNameIsStableAndBounded(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("x", 255)
	first := tempName(long)

	if first != tempName(long) || tempName("a") == tempName("b") {
		t.Error("a temporary name must follow the entry's name")
	}

	if len(first) >= 255 || !strings.HasPrefix(first, tempPrefix) {
		t.Errorf("tempName = %q, want a short name with the prefix %q", first, tempPrefix)
	}
}

// incFixture is a source and a target worktree directory with nothing but files:
// the placement code reads no index, so no repository is needed.
type incFixture struct {
	srcDir, dstDir string
	trees          roots
	log            bytes.Buffer
	inc            *includer
}

func newIncFixture(t *testing.T, clone treeFunc) *incFixture {
	t.Helper()

	fix := &incFixture{
		srcDir: t.TempDir(), dstDir: t.TempDir(), trees: roots{src: nil, dst: nil}, log: bytes.Buffer{}, inc: nil,
	}

	var err error

	fix.trees.src, err = os.OpenRoot(fix.srcDir)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = fix.trees.src.Close() })

	fix.trees.dst, err = os.OpenRoot(fix.dstDir)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = fix.trees.dst.Close() })

	fix.inc = &includer{
		src: source{root: fix.srcDir, git: inherit()}, dst: git{bin: gitBin, dir: fix.dstDir, env: nil},
		list: nil, clone: clone, copyTree: reflink.CopyTree, log: &fix.log,
	}

	return fix
}

// incPut writes content to rel below dir.
func incPut(t *testing.T, dir, rel, content string) {
	t.Helper()

	full := filepath.Join(dir, rel)

	err := os.MkdirAll(filepath.Dir(full), 0o750)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(full, []byte(content), 0o600)
	if err != nil {
		t.Fatal(err)
	}
}

// include runs the placement of one entry and returns what the step has copied.
func (fix *incFixture) include(t *testing.T, entry string) copied {
	t.Helper()

	var total copied

	err := fix.inc.include(fix.trees, trackedPaths{}, entry, &total)
	if err != nil {
		t.Fatalf("include %s: %v", entry, err)
	}

	return total
}

// names returns the entries of dir below the target, sorted.
func (fix *incFixture) names(t *testing.T, rel string) []string {
	t.Helper()

	entries, err := os.ReadDir(filepath.Join(fix.dstDir, rel))
	if err != nil {
		t.Fatal(err)
	}

	names := make([]string, 0, len(entries))

	for _, entry := range entries {
		names = append(names, entry.Name())
	}

	return names
}

// content returns the content of rel below the target, or the error text.
func (fix *incFixture) content(rel string) string {
	data, err := os.ReadFile(filepath.Join(fix.dstDir, rel)) //nolint:gosec // The test's own file.
	if err != nil {
		return err.Error()
	}

	return string(data)
}

// unsupportedClone fails the way a clone does on a filesystem that can't share
// blocks, after it has left part of a tree, as the Linux walk can.
func unsupportedClone(_, dstParent *os.File, _, dstName string) (reflink.Report, error) {
	err := unix.Mkdirat(int(dstParent.Fd()), dstName, 0o700)
	if err != nil {
		return reflink.Report{Bytes: 0, Skipped: nil}, fmt.Errorf("test: %w", err)
	}

	return reflink.Report{Bytes: 0, Skipped: nil}, fmt.Errorf("test: %w", syscall.EXDEV)
}

func TestIncludePlacesFileAndTree(t *testing.T) {
	t.Parallel()

	fix := newIncFixture(t, reflink.CloneTree)
	incPut(t, fix.srcDir, dotEnv, "secret")
	incPut(t, fix.srcDir, modulePath, "module")
	incPut(t, fix.srcDir, "deep/er/file.txt", "inside")

	fix.include(t, dotEnv)
	fix.include(t, modulesDir)
	fix.include(t, "deep/er/file.txt")

	for rel, want := range map[string]string{
		dotEnv: "secret", modulePath: "module", "deep/er/file.txt": "inside",
	} {
		if got := fix.content(rel); got != want {
			t.Errorf("%s = %q, want %q", rel, got, want)
		}
	}

	if got := fix.names(t, "."); !slices.Equal(got, []string{dotEnv, "deep", modulesName}) {
		t.Errorf("target holds %q: a temporary entry is left", got)
	}

	if fix.log.Len() != 0 {
		t.Errorf("a plain placement printed %q", fix.log.String())
	}
}

func TestIncludeRemovesALeftoverFromAnEarlierRun(t *testing.T) {
	t.Parallel()

	fix := newIncFixture(t, reflink.CloneTree)
	incPut(t, fix.srcDir, modulePath, "module")
	incPut(t, fix.srcDir, dirEnv, "secret")

	// What a run killed before the rename leaves: the temporary entry, with
	// content that isn't the source's, for a tree and for a file in a directory.
	incPut(t, fix.dstDir, tempName(modulesName)+"/stale", "stale")
	incPut(t, fix.dstDir, dirSlash+tempName(dotEnv), "stale")

	fix.include(t, modulesDir)
	fix.include(t, dirEnv)

	if got := fix.names(t, "."); !slices.Equal(got, []string{dirName, modulesName}) {
		t.Errorf("target holds %q, want only the entries", got)
	}

	if got := fix.names(t, dirName); !slices.Equal(got, []string{dotEnv}) {
		t.Errorf("dir holds %q, want only .env", got)
	}

	if got := fix.names(t, modulesName); !slices.Equal(got, []string{"pkg"}) {
		t.Errorf("node_modules holds %q: the leftover's content survived", got)
	}
}

func TestIncludeNeverReplacesTheDestination(t *testing.T) {
	t.Parallel()

	// The destination appears after decide has looked, while the entry is being
	// written: the rename must refuse to replace it. racing creates it before it
	// writes the entry under its temporary name, with the clone function that it
	// wraps. "copy" can't clone, so the includer copies the entry; "clone" is the
	// real clone, which is the copy too where the file system can't clone.
	racing := func(clone treeFunc) treeFunc {
		return func(srcParent, dstParent *os.File, srcName, dstName string) (reflink.Report, error) {
			descriptor, err := unix.Openat(int(dstParent.Fd()), srcName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0o600)
			if err != nil {
				return reflink.Report{Bytes: 0, Skipped: nil}, fmt.Errorf("test: %w", err)
			}

			_, err = unix.Write(descriptor, []byte("mine"))
			if err != nil {
				return reflink.Report{Bytes: 0, Skipped: nil}, fmt.Errorf("test: %w", err)
			}

			err = unix.Close(descriptor)
			if err != nil {
				return reflink.Report{Bytes: 0, Skipped: nil}, fmt.Errorf("test: %w", err)
			}

			return clone(srcParent, dstParent, srcName, dstName)
		}
	}

	for name, clone := range map[string]treeFunc{"clone": reflink.CloneTree, "copy": unsupportedClone} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fix := newIncFixture(t, racing(clone))
			incPut(t, fix.srcDir, dotEnv, "from the source")

			total := fix.include(t, dotEnv)

			if got := fix.content(dotEnv); got != "mine" {
				t.Errorf(".env = %q, want the file that was there", got)
			}

			if names := fix.names(t, "."); !slices.Equal(names, []string{dotEnv}) {
				t.Errorf("target holds %q: the temporary entry is left", names)
			}

			if want := "notice: .worktreeinclude: skipped .env: destination exists\n"; fix.log.String() != want {
				t.Errorf("log = %q, want %q", fix.log.String(), want)
			}

			if total.entries != 0 || total.bytes != 0 {
				t.Errorf("a skipped entry counted as copied: %+v", total)
			}
		})
	}
}

func TestIncludeCopiesWhereCloningIsUnsupported(t *testing.T) {
	t.Parallel()

	fix := newIncFixture(t, unsupportedClone)
	incPut(t, fix.srcDir, modulePath, "12345")
	incPut(t, fix.srcDir, dotEnv, "abc")

	// A mode that the file's creation can't have given it.
	err := os.Chmod(filepath.Join(fix.srcDir, dotEnv), 0o400)
	if err != nil {
		t.Fatal(err)
	}

	var total copied

	for _, entry := range []string{dotEnv, modulesDir} {
		err = fix.inc.include(fix.trees, trackedPaths{}, entry, &total)
		if err != nil {
			t.Fatal(err)
		}
	}

	if total.entries != 2 || total.bytes != 8 {
		t.Errorf("copied = %+v, want 2 entries and 8 bytes", total)
	}

	fix.inc.noticeCopies(total)

	want := "notice: .worktreeinclude: copy-on-write unsupported here; copied 2 entries (8 bytes)\n"
	if fix.log.String() != want {
		t.Errorf("log = %q, want exactly %q", fix.log.String(), want)
	}

	info, err := os.Stat(filepath.Join(fix.dstDir, dotEnv))
	if err != nil || info.Mode().Perm() != 0o400 {
		t.Errorf(".env = %v, %v; want the source's mode 0400", info, err)
	}

	if got := fix.names(t, "."); !slices.Equal(got, []string{dotEnv, modulesName}) {
		t.Errorf("target holds %q: the partial clone is left", got)
	}
}

// readOnly gives dir the mode 0555 that a Go module cache gives its directories,
// and gives the mode back when the test ends, so that the test's directories can
// be removed.
func readOnly(t *testing.T, dir string) {
	t.Helper()

	err := os.Chmod(dir, 0o555) //nolint:gosec // The read-only mode is what the tests need.
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.Chmod(dir, 0o750) }) //nolint:gosec // The test's own directory.
}

func TestIncludeRemovesAFailedCopyWithReadOnlyDirectories(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("root removes what a mode protects")
	}

	// The copy gives a directory its source's mode once the directory is full, so
	// a copy that fails later, as one that runs out of space does, leaves a full
	// directory that nobody may write.
	fix := newIncFixture(t, unsupportedClone)
	fix.inc.copyTree = func(srcParent, dstParent *os.File, srcName, dstName string) (reflink.Report, error) {
		report, err := reflink.CopyTree(srcParent, dstParent, srcName, dstName)
		if err != nil {
			return report, fmt.Errorf("test: %w", err)
		}

		return report, fmt.Errorf("test: %w", syscall.ENOSPC)
	}

	incPut(t, fix.srcDir, "cache/mod/go.mod", "module")
	readOnly(t, filepath.Join(fix.srcDir, "cache", "mod"))

	// If the copy stays, its directory needs its mode back to be removed.
	leftover := filepath.Join(fix.dstDir, tempName("cache"), "mod")

	t.Cleanup(func() { _ = os.Chmod(leftover, 0o750) }) //nolint:gosec // The test's own directory.

	var total copied

	err := fix.inc.include(fix.trees, trackedPaths{}, "cache/", &total)
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("include = %v, want the copy's error", err)
	}

	if got := fix.names(t, "."); len(got) != 0 {
		t.Errorf("target holds %q: the failed copy is left", got)
	}
}

func TestIncludeRemovesAReadOnlyLeftover(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("root removes what a mode protects")
	}

	fix := newIncFixture(t, reflink.CloneTree)
	incPut(t, fix.srcDir, "cache/go.mod", "module")

	// What an earlier run left that couldn't remove its failed copy.
	incPut(t, fix.dstDir, tempName("cache")+"/mod/go.mod", "stale")
	readOnly(t, filepath.Join(fix.dstDir, tempName("cache"), "mod"))

	fix.include(t, "cache/")

	if got := fix.names(t, "."); !slices.Equal(got, []string{"cache"}) {
		t.Errorf("target holds %q, want only the entry", got)
	}
}

func TestNoticeCopiesIsSilentWithoutCopies(t *testing.T) {
	t.Parallel()

	fix := newIncFixture(t, reflink.CloneTree)
	fix.inc.noticeCopies(copied{entries: 0, bytes: 0})

	if fix.log.Len() != 0 {
		t.Errorf("printed %q", fix.log.String())
	}
}

func TestIncludeSkipsSpecialFiles(t *testing.T) {
	t.Parallel()

	// The copy path skips a FIFO on every platform, which is what the Linux
	// clone does too.
	fix := newIncFixture(t, unsupportedClone)
	incPut(t, fix.srcDir, "run/keep.txt", "kept")

	for _, fifo := range []string{"run/" + pipeName, pipeName} {
		err := unix.Mkfifo(filepath.Join(fix.srcDir, fifo), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	fix.include(t, "run/")
	fix.include(t, pipeName)

	want := "warning: .worktreeinclude: skipped run/pipe: not a regular file, directory or symlink\n" +
		"warning: .worktreeinclude: skipped pipe: not a regular file, directory or symlink\n"
	if fix.log.String() != want {
		t.Errorf("log = %q, want %q", fix.log.String(), want)
	}

	if got := fix.names(t, "."); !slices.Equal(got, []string{"run"}) {
		t.Errorf("target holds %q, want the directory only", got)
	}

	if got := fix.names(t, "run"); !slices.Equal(got, []string{"keep.txt"}) {
		t.Errorf("run/ holds %q, want keep.txt only", got)
	}
}

func TestIncludeSkipNotices(t *testing.T) {
	t.Parallel()

	fix := newIncFixture(t, reflink.CloneTree)
	incPut(t, fix.srcDir, "vendor/cache.bin", "ignored")
	incPut(t, fix.srcDir, "link/x", "x")
	incPut(t, fix.dstDir, "vendor/README", "tracked by the target")
	incPut(t, fix.dstDir, "plain", "a file")

	err := os.Symlink(fix.srcDir, filepath.Join(fix.dstDir, "link"))
	if err != nil {
		t.Fatal(err)
	}

	tracked := trackedPaths{}
	tracked.add(listing("vendor/README", "packages/x/a.js"))

	var total copied

	for _, entry := range []string{vendorDir, "plain/sub/", "link/x", "packages/x/node_modules/"} {
		err = fix.inc.include(fix.trees, tracked, entry, &total)
		if err != nil {
			t.Fatal(err)
		}
	}

	want := "notice: .worktreeinclude: skipped vendor/: destination exists\n" +
		"notice: .worktreeinclude: skipped plain/sub/: plain is not a directory\n" +
		"notice: .worktreeinclude: skipped link/x: link is not a directory\n" +
		"notice: .worktreeinclude: skipped packages/x/node_modules/: packages/ is tracked\n"
	if fix.log.String() != want {
		t.Errorf("log:\n%s\nwant:\n%s", fix.log.String(), want)
	}

	// Neither the directory nor the symlink's target gained anything.
	if got := fix.names(t, "vendor"); !slices.Equal(got, []string{"README"}) {
		t.Errorf("vendor/ holds %q", got)
	}

	entries, err := os.ReadDir(fix.srcDir)
	if err != nil || len(entries) != 2 {
		t.Errorf("the source holds %v, %v; a symlink in the target must not lead writes there", entries, err)
	}

	_, err = os.Lstat(filepath.Join(fix.dstDir, "packages"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a skipped entry left a directory skeleton: %v", err)
	}
}

func TestIncludeRemovesALeftoverNextToASkippedEntry(t *testing.T) {
	t.Parallel()

	fix := newIncFixture(t, reflink.CloneTree)
	incPut(t, fix.srcDir, dotEnv, "secret")
	incPut(t, fix.srcDir, "vendor/cache.bin", "ignored")
	incPut(t, fix.srcDir, "node_modules/pkg", "module")
	incPut(t, fix.srcDir, dirEnv, "secret")
	incPut(t, fix.srcDir, "tracked/.env", "secret")
	incPut(t, fix.srcDir, "link/x", "x")

	// The target already has these, or tracks them, so the entries are skipped,
	// and an earlier run that died left its temporary entry beside each.
	incPut(t, fix.dstDir, dotEnv, "mine")
	incPut(t, fix.dstDir, "vendor/README", "tracked by the target")
	incPut(t, fix.dstDir, dirEnv, "mine")
	incPut(t, fix.dstDir, tempName(dotEnv), "stale")
	incPut(t, fix.dstDir, "node_modules/pkg", "mine")
	incPut(t, fix.dstDir, tempName(modulesName)+"/stale", "stale")
	incPut(t, fix.dstDir, tempName("vendor")+"/stale", "stale")
	incPut(t, fix.dstDir, dirSlash+tempName(dotEnv), "stale")
	incPut(t, fix.dstDir, "tracked/"+tempName(dotEnv), "stale")

	// A symlink above the entry is not followed to clear a leftover. The file it
	// leads to is a stranger's, even with the temporary name.
	err := os.Symlink(fix.srcDir, filepath.Join(fix.dstDir, "link"))
	if err != nil {
		t.Fatal(err)
	}

	incPut(t, fix.srcDir, tempName("x"), "not ours")

	tracked := trackedPaths{}
	tracked.add(listing("tracked/.env"))

	var total copied

	for _, entry := range []string{dotEnv, vendorDir, modulesDir, dirEnv, "tracked/.env", "link/x"} {
		err = fix.inc.include(fix.trees, tracked, entry, &total)
		if err != nil {
			t.Fatalf("include %s: %v", entry, err)
		}
	}

	if got := fix.names(t, "."); !slices.Equal(got, []string{dotEnv, dirName, "link", modulesName, "tracked", "vendor"}) {
		t.Errorf("target holds %q: a leftover stays", got)
	}

	for _, dir := range []string{"vendor", dirName, "tracked"} {
		for _, name := range fix.names(t, dir) {
			if strings.HasPrefix(name, tempPrefix) {
				t.Errorf("%s/ holds the leftover %s", dir, name)
			}
		}
	}

	_, err = os.Lstat(filepath.Join(fix.srcDir, tempName("x")))
	if err != nil {
		t.Errorf("a symlink in the target led the removal into the source: %v", err)
	}
}

func TestIncludeCreatesMissingParents(t *testing.T) {
	t.Parallel()

	fix := newIncFixture(t, reflink.CloneTree)
	incPut(t, fix.srcDir, keepDat, "keep")
	incPut(t, fix.srcDir, "old/cache/x", "x")

	fix.include(t, keepDat)
	fix.include(t, "old/cache/")

	for _, rel := range []string{keepDat, "old/cache/x"} {
		_, err := os.Lstat(filepath.Join(fix.dstDir, rel))
		if err != nil {
			t.Errorf("%s: %v", rel, err)
		}
	}
}
