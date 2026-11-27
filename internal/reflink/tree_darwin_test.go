package reflink_test

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"go.dw1.io/git-coworktree/internal/reflink" //nolint:depguard // the package under test; the default depguard list denies every import
)

func TestCloneTree(t *testing.T) {
	t.Parallel()

	// The fixture is under the temp directory, which must be on APFS.
	apfsDir(t)

	fix := newTreeFixture(t)

	report, err := reflink.CloneTree(fix.src, fix.dst, "entry", "out")
	if err != nil {
		t.Fatal(err)
	}

	fix.checkTree(t)

	// clonefile clones a FIFO as a FIFO, so nothing is skipped and nothing is
	// copied.
	if report.Bytes != 0 || len(report.Skipped) != 0 {
		t.Errorf("report = %+v, want empty", report)
	}

	info, err := os.Lstat(filepath.Join(fix.dstPath, "out", "fifo"))
	if err != nil {
		t.Fatal(err)
	}

	if info.Mode().Type() != os.ModeNamedPipe {
		t.Errorf("fifo cloned as %v", info.Mode().Type())
	}

	// The blocks are shared copy-on-write, not hard-linked: writing the clone
	// leaves the source alone.
	clone := filepath.Join(fix.dstPath, "out", "run.sh")

	err = os.WriteFile(clone, []byte("changed"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	if got := readFile(filepath.Join(fix.srcPath, "entry", "run.sh")); got != "#!/bin/sh\n" {
		t.Errorf("source after writing the clone = %q", got)
	}
}

func TestCloneTreeSingleEntries(t *testing.T) {
	t.Parallel()

	apfsDir(t)

	fix := newTreeFixture(t)
	entry := openFile(t, filepath.Join(fix.srcPath, "entry"))

	// A symlink entry is cloned as a symlink, never followed.
	for _, name := range []string{runScript, absLink, danglingLink, dirLink} {
		_, err := reflink.CloneTree(entry, fix.dst, name, "single-"+name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		want, _ := os.Lstat(filepath.Join(fix.srcPath, "entry", name))

		got, err := os.Lstat(filepath.Join(fix.dstPath, "single-"+name))
		if err != nil {
			t.Fatal(err)
		}

		if got.Mode() != want.Mode() {
			t.Errorf("%s: mode %v, want %v", name, got.Mode(), want.Mode())
		}
	}
}

func TestCloneTreeNeverOverwrites(t *testing.T) {
	t.Parallel()

	apfsDir(t)

	fix := newTreeFixture(t)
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
}
