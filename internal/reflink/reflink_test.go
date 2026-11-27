package reflink_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
	"testing"

	"go.dw1.io/git-coworktree/internal/reflink" //nolint:depguard // the package under test; the default depguard list denies every import
)

// errnoCase is one row of an IsUnsupported table.
type errnoCase struct {
	errno syscall.Errno
	want  bool
}

// wrappings returns err as callers see it: bare, wrapped with %w, inside a
// path error, and joined with another error.
func wrappings(err error) map[string]error {
	return map[string]error{
		"bare":   err,
		"fmt":    fmt.Errorf("clone: %w", err),
		"path":   &os.PathError{Op: "clone", Path: "x", Err: err},
		"joined": errors.Join(err, syscall.EACCES),
	}
}

// checkUnsupported runs a platform's IsUnsupported table through every
// wrapping.
func checkUnsupported(t *testing.T, cases []errnoCase) {
	t.Helper()

	for _, test := range cases {
		for kind, err := range wrappings(test.errno) {
			t.Run(test.errno.Error()+"/"+kind, func(t *testing.T) {
				t.Parallel()

				if got := reflink.IsUnsupported(err); got != test.want {
					t.Errorf("IsUnsupported(%v) = %v, want %v", err, got, test.want)
				}
			})
		}
	}
}

// openFile opens path read-only and closes it when the test ends.
func openFile(t *testing.T, path string) *os.File {
	t.Helper()

	file, err := os.Open(path) //nolint:gosec // test helper on paths the test built
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = file.Close() })

	return file
}

// readFile returns the contents of path, or the empty string if it can't be
// read; callers compare the result to what they expect.
func readFile(path string) string {
	data, err := os.ReadFile(path) //nolint:gosec // test helper on paths the test built
	if err != nil {
		return err.Error()
	}

	return string(data)
}

func TestIsNoSpace(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"ENOSPC", syscall.ENOSPC, true},
		{"EDQUOT", syscall.EDQUOT, true},
		{"EEXIST", syscall.EEXIST, false},
		{"EIO", syscall.EIO, false},
		{"EXDEV", syscall.EXDEV, false},
	}

	for _, test := range tests {
		for kind, err := range wrappings(test.err) {
			t.Run(test.name+"/"+kind, func(t *testing.T) {
				t.Parallel()

				if got := reflink.IsNoSpace(err); got != test.want {
					t.Errorf("IsNoSpace(%v) = %v, want %v", err, got, test.want)
				}
			})
		}
	}

	if reflink.IsNoSpace(nil) {
		t.Error("IsNoSpace(nil) = true")
	}
}

func TestIsUnsupportedIgnoresOtherErrors(t *testing.T) {
	t.Parallel()

	others := []error{
		syscall.EEXIST, syscall.ENOENT, syscall.EACCES,
		syscall.ENOSPC, syscall.EDQUOT, fs.ErrNotExist,
	}

	for _, other := range others {
		for kind, err := range wrappings(other) {
			t.Run(other.Error()+"/"+kind, func(t *testing.T) {
				t.Parallel()

				if reflink.IsUnsupported(err) {
					t.Errorf("IsUnsupported(%v) = true", err)
				}
			})
		}
	}

	if reflink.IsUnsupported(nil) {
		t.Error("IsUnsupported(nil) = true")
	}
}

func TestInvalidNames(t *testing.T) {
	t.Parallel()

	// Validation runs before any descriptor is touched, so nil files are fine.
	for _, name := range []string{"", ".", "..", "a/b", "/a", "a/", "../a", "a/..", "a\x00b"} {
		t.Run(fmt.Sprintf("%q", name), func(t *testing.T) {
			t.Parallel()

			err := reflink.CloneFile(nil, nil, name, 0o644)
			if err == nil || reflink.IsUnsupported(err) {
				t.Errorf("CloneFile(%q) = %v, want an invalid-name error", name, err)
			}

			err = reflink.CloneDir(nil, nil, name)
			if err == nil || reflink.IsUnsupported(err) {
				t.Errorf("CloneDir(%q) = %v, want an invalid-name error", name, err)
			}
		})
	}
}

func TestClosedFilesFail(t *testing.T) {
	t.Parallel()

	if !reflink.Supported {
		t.Skip("no clone primitive on this platform")
	}

	dir := t.TempDir()
	src := openFile(t, dir)
	dst := openFile(t, dir)

	err := src.Close()
	if err != nil {
		t.Fatal(err)
	}

	err = reflink.CloneFile(src, dst, "closed", 0o644)
	if err == nil {
		t.Fatal("CloneFile with a closed source succeeded")
	}

	if reflink.IsUnsupported(err) {
		t.Error("a closed file must not read as unsupported")
	}
}
