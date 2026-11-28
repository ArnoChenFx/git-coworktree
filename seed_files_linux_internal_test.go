//go:build linux

package main

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix" //nolint:depguard // x/sys is a declared dependency; the tests stand in for openat2(2).
)

// countedOpenat2 returns a stand-in for openat2(2) that counts its calls and
// fails each with err, or makes the real call if err is nil.
func countedOpenat2(calls *int, err error) openat2Func {
	return func(dirfd int, path string, how *unix.OpenHow) (int, error) {
		*calls++

		if err != nil {
			return -1, err
		}

		return unix.Openat2(dirfd, path, how)
	}
}

// TestNewOpenerFallsBack covers the kernels that can't take openat2(2): before
// 5.6 it fails with ENOSYS, and a seccomp filter that doesn't know it with EPERM
// or ENOSYS. The probe decides, once, and every later open goes through os.Root.
func TestNewOpenerFallsBack(t *testing.T) {
	t.Parallel()

	for _, errno := range []error{unix.ENOSYS, unix.EPERM} {
		t.Run(errno.Error(), func(t *testing.T) {
			t.Parallel()

			tree := newLinkedTree(t)

			var calls int

			opener, err := newOpenerWith(tree.root, countedOpenat2(&calls, errno))
			if err != nil {
				t.Fatal(err)
			}

			defer opener.close()

			if _, ok := opener.(rootOpener); !ok {
				t.Fatalf("opener is a %T, want a rootOpener", opener)
			}

			dir, err := opener.openDir("a/b")
			if err != nil {
				t.Fatal(err)
			}

			_ = dir.Close()

			if calls != 1 {
				t.Errorf("openat2 was called %d times, want the probe only", calls)
			}
		})
	}
}

// TestCloneBatchesWithoutOpenat2 runs the per-file pass on a kernel whose
// openat2 fails with ENOSYS.
func TestCloneBatchesWithoutOpenat2(t *testing.T) {
	t.Parallel()

	cloneAllWith(t, func(dir string) (dirOpener, error) {
		var calls int

		return newOpenerWith(dir, countedOpenat2(&calls, unix.ENOSYS))
	})
}

// TestNewOpenerUsesOpenat2 shows that a directory opens in one call however
// deep it is: the probe, and one call per directory. os.Root takes one openat
// per component and one close per directory it passes through.
func TestNewOpenerUsesOpenat2(t *testing.T) {
	t.Parallel()

	tree := newLinkedTree(t)

	var calls int

	opener, err := newOpenerWith(tree.root, countedOpenat2(&calls, nil))
	if err != nil {
		t.Fatal(err)
	}

	defer opener.close()

	if _, ok := opener.(*beneathOpener); !ok {
		t.Fatalf("opener is a %T, want a beneathOpener", opener)
	}

	for _, rel := range []string{pathPlus, pathTarget, "."} {
		dir, err := opener.openDir(rel)
		if err != nil {
			t.Fatal(err)
		}

		_ = dir.Close()
	}

	if want := 1 + 3; calls != want {
		t.Errorf("openat2 was called %d times, want %d: the probe and one call per directory", calls, want)
	}

	_, err = opener.openDir("inlink")
	if !errors.Is(err, unix.ELOOP) {
		t.Errorf("openDir(inlink) = %v, want ELOOP", err)
	}

	_, err = opener.openDir("..")
	if !errors.Is(err, unix.EXDEV) {
		t.Errorf("openDir(..) = %v, want EXDEV", err)
	}
}
