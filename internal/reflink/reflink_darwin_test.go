package reflink_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix" //nolint:depguard // statfs to check the test directory is APFS; the default depguard list denies every non-stdlib import

	"go.dw1.io/git-coworktree/internal/reflink" //nolint:depguard // the package under test; the default depguard list denies every import
)

func TestUnsupportedErrnos(t *testing.T) {
	t.Parallel()

	checkUnsupported(t, []errnoCase{
		{syscall.ENOTSUP, true},
		{syscall.EXDEV, true},
		{syscall.EINVAL, true},
		// Members of the Linux set only.
		{syscall.EBADF, false},
		{syscall.ENOTTY, false},
		{syscall.EEXIST, false},
	})
}

// apfsDir returns a fresh directory, skipping the test when the temp
// directory isn't on APFS, the only macOS filesystem with clonefile.
func apfsDir(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()

	var stat unix.Statfs_t

	err := unix.Statfs(dir, &stat)
	if err != nil {
		t.Fatal(err)
	}

	if fstype := unix.ByteSliceToString(stat.Fstypename[:]); fstype != "apfs" {
		t.Skipf("%s is %s, not apfs; set TMPDIR to an APFS directory", dir, fstype)
	}

	return dir
}

// mkdirs creates each directory, relative to root, in order.
func mkdirs(t *testing.T, root string, dirs ...string) {
	t.Helper()

	for _, dir := range dirs {
		err := os.Mkdir(filepath.Join(root, dir), 0o750)
		if err != nil {
			t.Fatal(err)
		}
	}
}

// writeFile writes path with exactly mode: WriteFile alone is subject to the
// umask, and the mode is what the tests compare.
func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()

	err := os.WriteFile(path, []byte(content), mode)
	if err != nil {
		t.Fatal(err)
	}

	err = os.Chmod(path, mode)
	if err != nil {
		t.Fatal(err)
	}
}

func TestCloneFile(t *testing.T) {
	t.Parallel()

	for _, mode := range []os.FileMode{0o644, 0o755} {
		t.Run(mode.String(), func(t *testing.T) {
			t.Parallel()

			base := apfsDir(t)
			mkdirs(t, base, "dst")
			writeFile(t, filepath.Join(base, "src"), "content", mode)

			// perm differs from the source mode: darwin must ignore it.
			src := openFile(t, filepath.Join(base, "src"))
			dst := openFile(t, filepath.Join(base, "dst"))

			err := reflink.CloneFile(src, dst, "out", 0o600)
			if err != nil {
				t.Fatal(err)
			}

			out := filepath.Join(base, "dst", "out")

			if got := readFile(out); got != "content" {
				t.Fatalf("clone content = %q", got)
			}

			info, err := os.Lstat(out)
			if err != nil {
				t.Fatal(err)
			}

			if info.Mode() != mode {
				t.Errorf("clone mode = %v, want the source's %v", info.Mode(), mode)
			}

			// Writing the clone must not touch the source: the blocks are
			// shared copy-on-write, not hard-linked.
			writeFile(t, out, "changed", mode)

			if got := readFile(filepath.Join(base, "src")); got != "content" {
				t.Errorf("source after writing the clone = %q", got)
			}
		})
	}
}

func TestCloneFileExists(t *testing.T) {
	t.Parallel()

	base := apfsDir(t)
	writeFile(t, filepath.Join(base, "src"), "new", 0o644)
	writeFile(t, filepath.Join(base, "taken"), "old", 0o644)

	err := reflink.CloneFile(openFile(t, filepath.Join(base, "src")), openFile(t, base), "taken", 0o644)
	if !errors.Is(err, fs.ErrExist) {
		t.Fatalf("CloneFile onto an existing name = %v, want ErrExist", err)
	}

	if reflink.IsUnsupported(err) {
		t.Error("EEXIST must not read as unsupported")
	}

	if got := readFile(filepath.Join(base, "taken")); got != "old" {
		t.Errorf("existing file = %q, want it untouched", got)
	}
}

// makeTree builds a tree of files, subdirectories and symlinks. Cloning it
// by following the links would give a different result than cloning the
// links themselves.
func makeTree(t *testing.T, root string) {
	t.Helper()

	mkdirs(t, root, "tree", "tree/sub", "tree/sub/deep")
	writeFile(t, filepath.Join(root, "tree/a.txt"), "a", 0o644)
	writeFile(t, filepath.Join(root, "tree/sub/b.sh"), "#!/bin/sh\n", 0o755)
	writeFile(t, filepath.Join(root, "tree/sub/deep/c.bin"), "\x07\x07\x07", 0o644)
	writeFile(t, filepath.Join(root, "outside.txt"), "outside", 0o644)

	links := map[string]string{
		"tree/to-file":   "a.txt",
		"tree/to-dir":    "sub",
		"tree/dangling":  "missing",
		"tree/to-escape": "../outside.txt",
	}

	for link, target := range links {
		err := os.Symlink(target, filepath.Join(root, link))
		if err != nil {
			t.Fatal(err)
		}
	}
}

// describeTree maps each path under root to its mode and its content or link
// target. It uses Lstat, so a symlink is described, not followed.
func describeTree(t *testing.T, root string) map[string]string {
	t.Helper()

	got := map[string]string{}

	err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("walk %s: %w", path, err)
		}

		info, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("lstat: %w", err)
		}

		desc := info.Mode().String()

		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return fmt.Errorf("readlink: %w", err)
			}

			desc += " -> " + target
		case info.Mode().IsRegular():
			desc += " " + readFile(path)
		}

		rel, _ := filepath.Rel(root, path)
		got[rel] = desc

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return got
}

func TestCloneDir(t *testing.T) {
	t.Parallel()

	base := apfsDir(t)
	mkdirs(t, base, "src", "dst")
	makeTree(t, filepath.Join(base, "src"))

	err := reflink.CloneDir(openFile(t, filepath.Join(base, "src")), openFile(t, filepath.Join(base, "dst")), "tree")
	if err != nil {
		t.Fatal(err)
	}

	want := describeTree(t, filepath.Join(base, "src/tree"))
	got := describeTree(t, filepath.Join(base, "dst/tree"))

	// tree, a.txt, sub, sub/b.sh, sub/deep, sub/deep/c.bin and four links.
	if len(want) != 10 {
		t.Fatalf("source tree has %d entries, want 10", len(want))
	}

	if len(got) != len(want) {
		t.Errorf("clone has %d entries, source has %d", len(got), len(want))
	}

	for rel, desc := range want {
		if got[rel] != desc {
			t.Errorf("%s: clone has %q, source has %q", rel, got[rel], desc)
		}
	}

	// The clone's links are links, with the source's targets, not files or
	// directories that the clone copied from where they point.
	for _, link := range []string{"to-file", "to-dir", "dangling", "to-escape"} {
		info, err := os.Lstat(filepath.Join(base, "dst/tree", link))
		if err != nil || info.Mode()&fs.ModeSymlink == 0 {
			t.Errorf("%s in the clone = %v, %v, want a symlink", link, info, err)
		}
	}
}

func TestCloneDirExists(t *testing.T) {
	t.Parallel()

	base := apfsDir(t)
	mkdirs(t, base, "src", "dst", "src/tree", "dst/tree")
	writeFile(t, filepath.Join(base, "src/tree/new.txt"), "new", 0o644)

	err := reflink.CloneDir(openFile(t, filepath.Join(base, "src")), openFile(t, filepath.Join(base, "dst")), "tree")
	if !errors.Is(err, fs.ErrExist) {
		t.Fatalf("CloneDir onto an existing name = %v, want ErrExist", err)
	}

	if reflink.IsUnsupported(err) {
		t.Error("EEXIST must not read as unsupported")
	}

	entries, err := os.ReadDir(filepath.Join(base, "dst/tree"))
	if err != nil || len(entries) != 0 {
		t.Errorf("existing directory has %d entries, %v; want it untouched and empty", len(entries), err)
	}
}

// A symlink at the source name is cloned as a symlink (CLONE_NOFOLLOW), so a
// link swapped in for a directory can't pull in files from outside the
// worktree.
func TestCloneDirDoesNotFollowSymlinkTop(t *testing.T) {
	t.Parallel()

	base := apfsDir(t)
	mkdirs(t, base, "src", "dst", "elsewhere")
	writeFile(t, filepath.Join(base, "elsewhere/secret"), "secret", 0o644)

	err := os.Symlink("../elsewhere", filepath.Join(base, "src/top"))
	if err != nil {
		t.Fatal(err)
	}

	err = reflink.CloneDir(openFile(t, filepath.Join(base, "src")), openFile(t, filepath.Join(base, "dst")), "top")
	if err != nil {
		t.Fatal(err)
	}

	info, err := os.Lstat(filepath.Join(base, "dst/top"))
	if err != nil || info.Mode()&fs.ModeSymlink == 0 {
		t.Errorf("dst/top = %v, %v, want a symlink", info, err)
	}
}
