//go:build darwin || linux

package main

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/unix" //nolint:depguard // x/sys is a declared dependency; the tests open a directory and name errnos.
)

// The directories and links of a linkedTree. "inlink" leads to dirTarget inside
// the root, and "outlink" to a directory next to it.
const (
	dirTarget  = "target"
	dirAbsent  = "absent"
	pathTarget = dirTarget + "/b"
	linkIn     = "inlink"
	linkOut    = "outlink"
	pathLinkIn = "a/" + linkIn
)

// linkedTree is a tree below root that the confinement tests open. It holds the
// directories pathPlus and pathTarget, a file "a/file", and symlinks to
// directories inside the root (linkIn, pathLinkIn) and outside it (linkOut).
// The directory outside is next to root.
type linkedTree struct {
	root    string
	outside string
}

func newLinkedTree(t *testing.T) linkedTree {
	t.Helper()

	base := t.TempDir()
	tree := linkedTree{root: filepath.Join(base, "root"), outside: filepath.Join(base, "outside")}

	for _, dir := range []string{filepath.Join(tree.root, pathPlus), filepath.Join(tree.root, pathTarget), tree.outside} {
		err := os.MkdirAll(dir, 0o750)
		if err != nil {
			t.Fatal(err)
		}
	}

	writeFile(t, filepath.Join(tree.root, "a/file"), "x")

	for link, to := range map[string]string{
		linkIn:     dirTarget,
		pathLinkIn: "../" + dirTarget,
		linkOut:    tree.outside,
	} {
		err := os.Symlink(to, filepath.Join(tree.root, link))
		if err != nil {
			t.Fatal(err)
		}
	}

	return tree
}

func TestOpenerOpenDir(t *testing.T) {
	t.Parallel()

	tree := newLinkedTree(t)

	opener, err := newOpener(tree.root)
	if err != nil {
		t.Fatal(err)
	}

	defer opener.close()

	for _, rel := range []string{".", "a", pathPlus, pathTarget} {
		dir, err := opener.openDir(rel)
		if err != nil {
			t.Errorf("openDir(%q) failed: %v", rel, err)

			continue
		}

		want, _ := os.Stat(filepath.Join(tree.root, rel))
		got, _ := dir.Stat()

		if !os.SameFile(got, want) {
			t.Errorf("openDir(%q) opened another directory", rel)
		}

		_ = dir.Close()
	}

	// A symlink at any component fails, whether it leads out of the root or
	// not, and so does a path that isn't below the root or isn't a directory.
	for _, rel := range []string{
		linkIn, linkIn + "/b", pathLinkIn, pathLinkIn + "/b", linkOut, linkOut + "/b",
		"a/file", dirAbsent, "a/" + dirAbsent + "/b",
		"..", "../outside", "a/../outside", "/",
	} {
		dir, err := opener.openDir(rel)
		if err == nil {
			_ = dir.Close()

			t.Errorf("openDir(%q) succeeded, want an error", rel)
		}
	}
}

func TestOpenerMakeDirs(t *testing.T) {
	t.Parallel()

	root := t.TempDir()

	// "a" and "a/b" exist and keep their modes; the rest is created, in an order
	// that leaves a prefix, switches to a sibling and comes back to a parent.
	existing := map[string]os.FileMode{"a": 0o750, pathPlus: 0o700}

	err := os.MkdirAll(filepath.Join(root, pathPlus), 0o750)
	if err != nil {
		t.Fatal(err)
	}

	for dir, perm := range existing {
		chmod(t, filepath.Join(root, dir), perm)
	}

	opener, err := newOpener(root)
	if err != nil {
		t.Fatal(err)
	}

	defer opener.close()

	dirs := []string{".", "a", pathPlus, "a/b/c/d", "a/b/c", "a/e", "f/g", "a/b/c/h", "f"}
	batches := make([]batch, 0, len(dirs))

	for _, dir := range dirs {
		batches = append(batches, batch{dir: dir, files: nil})
	}

	err = opener.makeDirs(t.Context(), batches)
	if err != nil {
		t.Fatal(err)
	}

	umask := umaskOf(t)

	for _, dir := range dirs[1:] {
		want, found := existing[dir]
		if !found {
			want = permDir &^ umask
		}

		assertDirMode(t, filepath.Join(root, dir), want)
	}
}

// assertDirMode checks that dir is a directory with the permission bits want.
func assertDirMode(t *testing.T, dir string, want os.FileMode) {
	t.Helper()

	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		t.Errorf("%s isn't a directory (%v)", dir, err)

		return
	}

	if info.Mode().Perm() != want {
		t.Errorf("%s has mode %v, want %v", dir, info.Mode().Perm(), want)
	}
}

func TestOpenerMakeDirsRefuses(t *testing.T) {
	t.Parallel()

	for _, dir := range []string{
		linkIn + "/new", pathLinkIn + "/new", linkOut + "/new", "a/file/new", "a/../new", "../new", "/new", "a//new",
	} {
		t.Run(dir, func(t *testing.T) {
			t.Parallel()

			tree := newLinkedTree(t)

			opener, err := newOpener(tree.root)
			if err != nil {
				t.Fatal(err)
			}

			defer opener.close()

			err = opener.makeDirs(t.Context(), []batch{{dir: dir, files: nil}})
			if err == nil {
				t.Errorf("makeDirs(%q) succeeded, want an error", dir)
			}

			// Nothing was created through the symlinks or beside the root.
			for _, where := range []string{
				filepath.Join(tree.root, dirTarget, "new"), filepath.Join(tree.outside, "new"),
				filepath.Join(tree.root, "new"), filepath.Join(filepath.Dir(tree.root), "new"),
			} {
				_, err = os.Lstat(where)
				if !errors.Is(err, os.ErrNotExist) {
					t.Errorf("makeDirs(%q) created %s (%v)", dir, where, err)
				}
			}
		})
	}
}

// The directories of the tree that TestMakeDirsAtNamesThePath plants: dirSub
// holds the symlink pathDeep, to dirSub itself, and the file pathSubFile.
// opOpenat is the call that fails to open either.
const (
	opOpenat    = "openat"
	dirSub      = "sub"
	pathDeep    = dirSub + "/deep"
	pathSubFile = dirSub + "/file"
)

// TestMakeDirsAtNamesThePath checks that a directory that makeDirsAt can't make
// or open is named by its path below the root, whatever the cursor has kept open
// of the paths before, as os.Root.MkdirAll names it, and not by its last
// component alone. The cause stays behind the error for errors.Is. Opening a
// symlink with O_NOFOLLOW and O_DIRECTORY fails with ELOOP or ENOTDIR,
// depending on the OS.
func TestMakeDirsAtNamesThePath(t *testing.T) {
	t.Parallel()

	linkErrs := []error{unix.ELOOP, unix.ENOTDIR}

	for _, tcase := range []struct {
		name   string
		dirs   []string
		path   string
		op     string
		causes []error
	}{
		{"a symlink", []string{pathDeep + "/x"}, pathDeep, opOpenat, linkErrs},
		{"a symlink after a kept prefix", []string{dirSub + "/ok", pathDeep + "/x"}, pathDeep, opOpenat, linkErrs},
		{"a file", []string{pathSubFile + "/x"}, pathSubFile, opOpenat, []error{unix.ENOTDIR}},
		{"an empty component", []string{dirSub + "//x"}, dirSub + "/", "mkdirat", []error{unix.EINVAL}},
	} {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			rootFD := openPlantedRoot(t)

			batches := make([]batch, 0, len(tcase.dirs))
			for _, dir := range tcase.dirs {
				batches = append(batches, batch{dir: dir, files: nil})
			}

			err := makeDirsAt(t.Context(), rootFD, batches)

			var pathErr *os.PathError
			if !errors.As(err, &pathErr) {
				t.Fatalf("makeDirsAt(%q) = %v, want an *os.PathError", tcase.dirs, err)
			}

			if pathErr.Op != tcase.op || pathErr.Path != tcase.path {
				t.Errorf("makeDirsAt(%q) failed at %s %q, want %s %q", tcase.dirs, pathErr.Op, pathErr.Path, tcase.op, tcase.path)
			}

			if !slices.ContainsFunc(tcase.causes, func(cause error) bool { return errors.Is(err, cause) }) {
				t.Errorf("makeDirsAt(%q) = %v, want one of %v behind it", tcase.dirs, err, tcase.causes)
			}
		})
	}
}

// openPlantedRoot builds the tree of TestMakeDirsAtNamesThePath and opens its
// root, closed when the test ends.
func openPlantedRoot(t *testing.T) int {
	t.Helper()

	root := t.TempDir()

	err := os.MkdirAll(filepath.Join(root, dirSub), 0o750)
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(root, pathSubFile), "x")

	err = os.Symlink("../"+dirSub, filepath.Join(root, pathDeep))
	if err != nil {
		t.Fatal(err)
	}

	rootFD, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = unix.Close(rootFD) })

	return rootFD
}

// TestCloneBatchesRefusesSymlinkedDirs gives the per-file pass a directory that
// is a symlink to another directory in the same root. A link in the source's
// tree has no file cloned through it, and a link in the new worktree's tree
// stops seeding and nothing reaches its target.
func TestCloneBatchesRefusesSymlinkedDirs(t *testing.T) {
	t.Parallel()

	deepDir := path.Dir(fileDeep)
	files := []seedFile{{path: fileOK, size: 3, exec: false}, {path: fileDeep, size: 7, exec: false}}

	for _, tcase := range []struct {
		name string
		link string // the directory that becomes a symlink to dirTarget
		dst  bool   // whether the link is in the new worktree
	}{
		{"source", path.Dir(deepDir), false},
		{"source below the first component", deepDir, false},
		{"destination", path.Dir(deepDir), true},
		{"destination below the first component", deepDir, true},
	} {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			fix := newSeedFixture(t, eligibleSetup)

			side := fix.repo
			if tcase.dst {
				side = fix.wt
			}

			// Whichever directory the link replaces, the source's target holds the
			// file that a followed link would clone.
			linkDirTo(t, filepath.Join(side, tcase.link), filepath.Join(side, dirTarget))

			if !tcase.dst {
				put(t, filepath.Join(side, dirTarget), path.Base(fileDeep), "ok too\n", 0o644)
				put(t, filepath.Join(side, dirTarget, path.Base(deepDir)), path.Base(fileDeep), "ok too\n", 0o644)
			}

			cloned, err := cloneBetween(t, fix, files)
			if slices.Contains(cloned, fileDeep) {
				t.Errorf("cloned %q: the file was cloned through the symlink", cloned)
			}

			if tcase.dst != (err != nil) {
				t.Errorf("error = %v with the link in the destination = %t", err, tcase.dst)
			}

			if tcase.dst {
				assertNoFiles(t, filepath.Join(side, dirTarget))
			}
		})
	}
}

// linkDirTo replaces the directory link, which may not exist, with a symlink to
// the directory target, made if it is missing. The symlink is relative, so that
// it stays inside the root, where os.Root follows it.
func linkDirTo(t *testing.T, link, target string) {
	t.Helper()

	err := os.RemoveAll(link)
	if err != nil {
		t.Fatal(err)
	}

	err = os.MkdirAll(filepath.Join(target, path.Base(path.Dir(fileDeep))), 0o750)
	if err != nil {
		t.Fatal(err)
	}

	err = os.MkdirAll(filepath.Dir(link), 0o750)
	if err != nil {
		t.Fatal(err)
	}

	rel, err := filepath.Rel(filepath.Dir(link), target)
	if err != nil {
		t.Fatal(err)
	}

	err = os.Symlink(rel, link)
	if err != nil {
		t.Fatal(err)
	}
}

// cloneBetween runs the per-file pass for files from the fixture's source to
// its new worktree through the platform's openers.
func cloneBetween(t *testing.T, fix *seedFixture, files []seedFile) ([]string, error) {
	t.Helper()

	srcDirs, err := newOpener(fix.repo)
	if err != nil {
		t.Fatal(err)
	}

	defer srcDirs.close()

	dstDirs, err := newOpener(fix.wt)
	if err != nil {
		t.Fatal(err)
	}

	defer dstDirs.close()

	var probed atomic.Bool

	return fix.seeder().cloneBatches(t.Context(), srcDirs, dstDirs, files, &probed)
}

// assertNoFiles checks that dir holds no file.
func assertNoFiles(t *testing.T, dir string) {
	t.Helper()

	err := filepath.WalkDir(dir, func(name string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			t.Errorf("%s was written", name)
		}

		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
