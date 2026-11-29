//go:build !windows

package main

import (
	"slices"
	"sync/atomic"
	"testing"
)

// cloneAllWith runs the per-file pass over the files of eligibleSetup through
// the openers that open returns, and checks that it clones every one.
func cloneAllWith(t *testing.T, open func(dir string) (dirOpener, error)) {
	t.Helper()

	fix := newSeedFixture(t, eligibleSetup)
	files := []seedFile{
		{path: fileOK, size: 3, exec: false},
		{path: fileDeep, size: 7, exec: false},
		{path: fileExe, size: 10, exec: true},
		{path: fileNone, size: 0, exec: false},
	}

	srcDirs, err := open(fix.repo)
	if err != nil {
		t.Fatal(err)
	}

	defer srcDirs.close()

	dstDirs, err := open(fix.wt)
	if err != nil {
		t.Fatal(err)
	}

	defer dstDirs.close()

	var probed atomic.Bool

	cloned, err := fix.seeder().cloneBatches(t.Context(), srcDirs, dstDirs, files, &probed)
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{fileNone, fileOK, fileExe, fileDeep}; !slices.Equal(cloned, want) {
		t.Errorf("cloned = %q, want %q", cloned, want)
	}

	if left := fix.uncloned(); len(left) != 0 {
		t.Errorf("git still has to write %q", left)
	}
}

// TestCloneBatchesThroughRoot is the per-file pass of a system that has no
// single-call open: the one that every kernel and OS can run.
func TestCloneBatchesThroughRoot(t *testing.T) {
	t.Parallel()

	cloneAllWith(t, newRootOpener)
}
