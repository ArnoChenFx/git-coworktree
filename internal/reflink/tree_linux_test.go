package reflink_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"go.dw1.io/git-coworktree/internal/reflink" //nolint:depguard // the package under test; the default depguard list denies every import
)

func TestCloneTree(t *testing.T) {
	t.Parallel()

	for _, base := range fsDirs(t, reflinkDirsEnv) {
		t.Run(filepath.Base(filepath.Dir(base)), func(t *testing.T) {
			t.Parallel()

			fix := newTreeFixtureIn(t, base)

			// A file whose blocks are still delayed allocations has no extents to
			// share yet.
			err := openFile(t, filepath.Join(fix.srcPath, "entry", "data.bin")).Sync()
			if err != nil {
				t.Fatal(err)
			}

			report, err := reflink.CloneTree(fix.src, fix.dst, "entry", "out")
			if err != nil {
				t.Fatal(err)
			}

			fix.checkTree(t)

			// Linux has no clone of a FIFO: the walk skips it and says so.
			if want := []string{"entry/fifo"}; !slices.Equal(report.Skipped, want) {
				t.Errorf("Skipped = %v, want %v", report.Skipped, want)
			}

			_, err = os.Lstat(filepath.Join(fix.dstPath, "out", "fifo"))
			if !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the FIFO was cloned: %v", err)
			}

			if report.Bytes != 0 {
				t.Errorf("Bytes = %d, want 0 for a clone", report.Bytes)
			}

			if !sharedExtents(t, filepath.Join(fix.dstPath, "out", "data.bin")) {
				t.Error("the clone shares no extents with its source")
			}
		})
	}
}

func TestCloneTreeUnsupported(t *testing.T) {
	t.Parallel()

	for _, base := range fsDirs(t, noReflinkDirsEnv) {
		t.Run(filepath.Base(filepath.Dir(base)), func(t *testing.T) {
			t.Parallel()

			fix := newTreeFixtureIn(t, base)

			_, err := reflink.CloneTree(fix.src, fix.dst, "entry", "out")
			if !reflink.IsUnsupported(err) {
				t.Errorf("CloneTree = %v, want an unsupported error", err)
			}

			// CopyTree has no such limit.
			_, err = reflink.CopyTree(fix.src, fix.dst, "entry", "copy")
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCloneTreeNeverOverwrites(t *testing.T) {
	t.Parallel()

	for _, base := range fsDirs(t, reflinkDirsEnv) {
		t.Run(filepath.Base(filepath.Dir(base)), func(t *testing.T) {
			t.Parallel()

			fix := newTreeFixtureIn(t, base)
			existing := filepath.Join(fix.dstPath, "out")

			err := os.WriteFile(existing, []byte("mine"), 0o600)
			if err != nil {
				t.Fatal(err)
			}

			_, err = reflink.CloneTree(fix.src, fix.dst, "entry", "out")
			if !errors.Is(err, syscall.EEXIST) {
				t.Errorf("CloneTree onto a file = %v, want EEXIST", err)
			}

			if got := readFile(existing); got != "mine" {
				t.Errorf("the file now holds %q", got)
			}
		})
	}
}
