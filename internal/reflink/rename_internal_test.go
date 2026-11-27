//go:build darwin || linux

package reflink

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix" //nolint:depguard // the errnos that an unsupported rename returns; the default depguard list denies every non-stdlib import
)

// The entries that renameDir makes.
const (
	fromDir  = "from-dir"
	toDir    = "to-dir"
	fromFile = "from-file"
	toFile   = "to-file"
)

// unsupportedRename is a rename that can't replace, on a file system that lacks
// the flag. It fails for every name, as the kernel does.
func unsupportedRename(errno unix.Errno) renameFunc {
	return func(int, string, string) error { return errno }
}

func openTestDir(t *testing.T, path string) *os.File {
	t.Helper()

	dir, err := os.Open(path) //nolint:gosec // The test's own directory.
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = dir.Close() })

	return dir
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()

	err := os.WriteFile(path, []byte(content), 0o600)
	if err != nil {
		t.Fatal(err)
	}
}

func readTestFile(path string) string {
	data, err := os.ReadFile(path) //nolint:gosec // The test's own file.
	if err != nil {
		return err.Error()
	}

	return string(data)
}

// renameDir makes a directory with the entries that the fallback's tests move
// and move onto: from-dir and to-dir hold a file x each, from-file and to-file
// are files, and to-link is a dangling symlink.
func renameDir(t *testing.T) (string, *os.File) {
	t.Helper()

	root := t.TempDir()

	for _, name := range []string{fromDir, toDir} {
		err := os.Mkdir(filepath.Join(root, name), 0o750)
		if err != nil {
			t.Fatal(err)
		}
	}

	writeTestFile(t, filepath.Join(root, fromDir, "x"), "from")
	writeTestFile(t, filepath.Join(root, toDir, "x"), "kept")
	writeTestFile(t, filepath.Join(root, fromFile), "from")
	writeTestFile(t, filepath.Join(root, toFile), "kept")

	err := os.Symlink("nowhere", filepath.Join(root, "to-link"))
	if err != nil {
		t.Fatal(err)
	}

	return root, openTestDir(t, root)
}

// unsupportedErrnos are the errnos that mean the rename that can't replace
// isn't implemented.
func unsupportedErrnos() []unix.Errno {
	return []unix.Errno{unix.ENOTSUP, unix.EOPNOTSUPP, unix.EINVAL, unix.ENOSYS}
}

func TestRenameNoReplaceRefusesAnExistingDestinationWhereTheFlagIsUnsupported(t *testing.T) {
	t.Parallel()

	for _, errno := range unsupportedErrnos() {
		t.Run(errno.Error(), func(t *testing.T) {
			t.Parallel()

			root, dir := renameDir(t)

			// Whatever holds the destination, a file, a directory or a dangling
			// symlink, the rename refuses and changes nothing.
			for _, pair := range [][2]string{
				{fromFile, toFile}, {fromFile, toDir}, {fromFile, "to-link"}, {fromDir, toDir},
			} {
				err := renameNoReplace(dir, pair[0], pair[1], unsupportedRename(errno))
				if !errors.Is(err, fs.ErrExist) {
					t.Errorf("rename %s onto %s = %v, want an exists error", pair[0], pair[1], err)
				}
			}

			if got := readTestFile(filepath.Join(root, toFile)); got != "kept" {
				t.Errorf("to-file = %q: the destination was replaced", got)
			}

			if got := readTestFile(filepath.Join(root, toDir, "x")); got != "kept" {
				t.Errorf("to-dir/x = %q: the destination was replaced", got)
			}
		})
	}
}

func TestRenameNoReplaceMovesToAFreeNameWhereTheFlagIsUnsupported(t *testing.T) {
	t.Parallel()

	for _, errno := range unsupportedErrnos() {
		t.Run(errno.Error(), func(t *testing.T) {
			t.Parallel()

			root, dir := renameDir(t)

			for _, pair := range [][2]string{{fromFile, "free-file"}, {fromDir, "free-dir"}} {
				err := renameNoReplace(dir, pair[0], pair[1], unsupportedRename(errno))
				if err != nil {
					t.Fatalf("rename %s to %s: %v", pair[0], pair[1], err)
				}
			}

			if got := readTestFile(filepath.Join(root, "free-file")); got != "from" {
				t.Errorf("free-file = %q", got)
			}

			if got := readTestFile(filepath.Join(root, "free-dir", "x")); got != "from" {
				t.Errorf("free-dir/x = %q", got)
			}

			_, err := os.Lstat(filepath.Join(root, fromFile))
			if !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("from-file is still there: %v", err)
			}
		})
	}
}

func TestRenameNoReplaceKeepsOtherErrors(t *testing.T) {
	t.Parallel()

	dir := openTestDir(t, t.TempDir())

	// An error that isn't "unsupported" is the caller's, and no fallback hides it.
	err := renameNoReplace(dir, "from", "to", unsupportedRename(unix.EACCES))
	if !errors.Is(err, unix.EACCES) {
		t.Errorf("rename = %v, want EACCES", err)
	}

	// The fallback's own failure: the source is missing.
	err = renameNoReplace(dir, "missing", "to", unsupportedRename(unix.ENOTSUP))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("rename of a missing entry = %v, want a not-exist error", err)
	}
}
