package main_test

import (
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix" //nolint:depguard // x/sys is a declared dependency; the test clones a file.
)

// filefrag returns the output of "filefrag -v" for path, and false if filefrag
// isn't installed.
func filefrag(t *testing.T, path string) (string, bool) {
	t.Helper()

	_, err := exec.LookPath("filefrag")
	if err != nil {
		return "", false
	}

	//nolint:gosec // The argument is the test's own path.
	out, err := exec.CommandContext(t.Context(), "filefrag", "-v", path).CombinedOutput()
	if err != nil {
		t.Fatalf("filefrag -v %s: %v\n%s", path, err, out)
	}

	return string(out), true
}

// sharesBlocks reports whether filefrag marks an extent of dst as shared, which
// is so for a clone, as internal/reflink's tests check it. checked is false if
// filefrag isn't installed.
func sharesBlocks(t *testing.T, _, dst string) (bool, bool) {
	t.Helper()

	out, ok := filefrag(t, dst)

	return ok && hasSharedExtent(out), ok
}

// isInline reports whether the data of the file is inline, as btrfs keeps it for
// a small file: FICLONE succeeds there and copies the bytes, so such a file can't
// share an extent.
func isInline(t *testing.T, path string) bool {
	t.Helper()

	out, ok := filefrag(t, path)

	return ok && hasInlineExtent(out)
}

// canClone reports whether the file system of dir clones files, by cloning one.
func canClone(t *testing.T, dir string) bool {
	t.Helper()

	src, err := os.CreateTemp(dir, "clone-probe-src")
	if err != nil {
		t.Fatal(err)
	}

	dst, err := os.CreateTemp(dir, "clone-probe-dst")
	if err != nil {
		t.Fatal(err)
	}

	defer func() {
		for _, file := range []*os.File{src, dst} {
			_ = file.Close()
			_ = os.Remove(file.Name())
		}
	}()

	_, err = src.WriteString("probe")
	if err != nil {
		t.Fatal(err)
	}

	return unix.IoctlFileClone(int(dst.Fd()), int(src.Fd())) == nil
}
