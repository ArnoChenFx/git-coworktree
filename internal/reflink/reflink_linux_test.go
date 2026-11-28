package reflink_test

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.dw1.io/git-coworktree/internal/reflink" //nolint:depguard // the package under test; the default depguard list denies every import
)

// The filesystem tests need real mounts, which a unit test can't create.
// Each variable lists directories (separated like PATH) on such mounts, and
// the tests that need them skip when it is unset. docs/CONTRIBUTING.md has the
// commands that set the mounts up.
const (
	reflinkDirsEnv   = "COWORKTREE_TEST_REFLINK_DIRS"   // XFS with reflink=1, btrfs.
	noReflinkDirsEnv = "COWORKTREE_TEST_NOREFLINK_DIRS" // ext4, tmpfs.
)

func TestUnsupportedErrnos(t *testing.T) {
	t.Parallel()

	checkUnsupported(t, []errnoCase{
		{syscall.EOPNOTSUPP, true},
		{syscall.EXDEV, true},
		{syscall.EINVAL, true},
		{syscall.EBADF, true},
		{syscall.ENOTTY, true},
		{syscall.EEXIST, false},
		{syscall.EISDIR, false},
		{syscall.ETXTBSY, false},
	})
}

func TestCloneDirUnsupported(t *testing.T) {
	t.Parallel()

	dir := openFile(t, t.TempDir())

	err := reflink.CloneDir(dir, dir, "x")
	if !reflink.IsUnsupported(err) {
		t.Errorf("CloneDir = %v, want unsupported", err)
	}
}

// fsDirs returns a fresh directory under each directory the variable lists,
// and skips the test when it is unset.
func fsDirs(t *testing.T, env string) []string {
	t.Helper()

	list := os.Getenv(env)
	if list == "" {
		t.Skipf("%s is unset", env)
	}

	bases := filepath.SplitList(list)
	dirs := make([]string, 0, len(bases))

	for _, base := range bases {
		// The directory has to be on the listed filesystem, so not t.TempDir.
		dir, err := os.MkdirTemp(base, "reflink-test-") //nolint:usetesting // must live on the filesystem under test
		if err != nil {
			t.Fatalf("%s: %v", env, err)
		}

		t.Cleanup(func() {
			_ = os.RemoveAll(dir) //nolint:gosec // dir was just made by MkdirTemp
		})

		dirs = append(dirs, dir)
	}

	return dirs
}

// writeSource writes dir/src with mode and several filesystem blocks of data,
// and syncs it: a file whose blocks are still delayed allocations has no
// extents to share yet.
func writeSource(t *testing.T, dir string, mode os.FileMode) *os.File {
	t.Helper()

	file, err := os.OpenFile( //nolint:gosec // test helper on paths the test built
		filepath.Join(dir, "src"), os.O_RDWR|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = file.Close() })

	_, err = file.Write(bytes.Repeat([]byte("reflink!"), 1<<17)) // 1 MiB
	if err != nil {
		t.Fatal(err)
	}

	err = file.Sync()
	if err != nil {
		t.Fatal(err)
	}

	return file
}

// sharedExtents reports whether filefrag marks any extent of the file as
// shared.
func sharedExtents(t *testing.T, path string) bool {
	t.Helper()

	out, err := exec.CommandContext( //nolint:gosec // fixed program; path is a file the test made
		t.Context(), "filefrag", "-v", path).CombinedOutput()
	if err != nil {
		t.Fatalf("filefrag -v %s: %v\n%s", path, err, out)
	}

	return hasSharedExtent(string(out))
}

// hasSharedExtent reports whether the flags column of an extent line of
// "filefrag -v" output has "shared". The header and the footer repeat the file's
// path, so the rest of the output can't be searched: a path with "shared" in
// it would match.
//
// An extent line starts with its index and a colon and ends with the flags,
// which are comma-separated: "0: 0.. 0: 1.. 1: 1: last,shared,eof".
func hasSharedExtent(out string) bool {
	for line := range strings.Lines(out) {
		fields := strings.Fields(line)
		if len(fields) == 0 || !strings.HasSuffix(fields[0], ":") {
			continue
		}

		_, err := strconv.Atoi(strings.TrimSuffix(fields[0], ":"))
		if err != nil {
			continue
		}

		if slices.Contains(strings.Split(fields[len(fields)-1], ","), "shared") {
			return true
		}
	}

	return false
}

// createdMode is the mode the kernel gives a new file created with perm,
// umask applied, found by creating one.
func createdMode(t *testing.T, path string, perm os.FileMode) os.FileMode {
	t.Helper()

	file, err := os.OpenFile( //nolint:gosec // test helper on paths the test built
		path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		t.Fatal(err)
	}

	_ = file.Close()

	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}

	return info.Mode()
}

func TestCloneFileOnReflinkFS(t *testing.T) {
	t.Parallel()

	for _, dir := range fsDirs(t, reflinkDirsEnv) {
		for _, perm := range []os.FileMode{0o644, 0o755} {
			t.Run(dir+"/"+perm.String(), func(t *testing.T) {
				t.Parallel()

				work := filepath.Join(dir, "case-"+perm.String())

				err := os.Mkdir(work, 0o750)
				if err != nil {
					t.Fatal(err)
				}

				// The source mode is deliberately not perm: Linux gives the
				// clone the mode it is asked for, not the source's.
				src := writeSource(t, work, 0o600)

				err = reflink.CloneFile(src, openFile(t, work), "out", perm)
				if err != nil {
					t.Fatal(err)
				}

				if readFile(filepath.Join(work, "out")) != readFile(filepath.Join(work, "src")) {
					t.Error("clone content differs from the source")
				}

				info, err := os.Lstat(filepath.Join(work, "out"))
				if err != nil {
					t.Fatal(err)
				}

				if want := createdMode(t, filepath.Join(work, "ref"), perm); info.Mode() != want {
					t.Errorf("clone mode = %v, want %v", info.Mode(), want)
				}

				checkShared(t, work)
			})
		}
	}
}

func TestCloneFileKeepsMtimeOnReflinkFS(t *testing.T) {
	t.Parallel()

	// Nanoseconds that no second or microsecond rounding keeps.
	past := time.Date(2001, time.February, 3, 4, 5, 6, 123456789, time.UTC)

	for _, dir := range fsDirs(t, reflinkDirsEnv) {
		t.Run(dir, func(t *testing.T) {
			t.Parallel()

			src := writeSource(t, dir, 0o644)

			err := os.Chtimes(filepath.Join(dir, "src"), past, past)
			if err != nil {
				t.Fatal(err)
			}

			err = reflink.CloneFile(src, openFile(t, dir), "out", 0o644)
			if err != nil {
				t.Fatal(err)
			}

			info, err := os.Lstat(filepath.Join(dir, "out"))
			if err != nil {
				t.Fatal(err)
			}

			if got := info.ModTime(); !got.Equal(past) {
				t.Errorf("clone mtime = %s, want the source's %s", got.Format(time.RFC3339Nano), past.Format(time.RFC3339Nano))
			}
		})
	}
}

// checkShared asserts the files src and out in dir share extents.
func checkShared(t *testing.T, dir string) {
	t.Helper()

	_, err := exec.LookPath("filefrag")
	if err != nil {
		t.Log("filefrag not found; skipping the shared-extent check")

		return
	}

	for _, name := range []string{"src", "out"} {
		if !sharedExtents(t, filepath.Join(dir, name)) {
			t.Errorf("filefrag reports no shared extents for %s", name)
		}
	}
}

func TestCloneFileExistsOnReflinkFS(t *testing.T) {
	t.Parallel()

	for _, dir := range fsDirs(t, reflinkDirsEnv) {
		t.Run(dir, func(t *testing.T) {
			t.Parallel()

			src := writeSource(t, dir, 0o644)

			err := os.WriteFile(filepath.Join(dir, "taken"), []byte("old"), 0o600)
			if err != nil {
				t.Fatal(err)
			}

			err = reflink.CloneFile(src, openFile(t, dir), "taken", 0o644)
			if !errors.Is(err, fs.ErrExist) || reflink.IsUnsupported(err) {
				t.Fatalf("CloneFile onto an existing name = %v, want ErrExist", err)
			}

			if got := readFile(filepath.Join(dir, "taken")); got != "old" {
				t.Errorf("existing file = %q, want it left alone", got)
			}
		})
	}
}

func TestCloneFileOnNoReflinkFS(t *testing.T) {
	t.Parallel()

	for _, dir := range fsDirs(t, noReflinkDirsEnv) {
		t.Run(dir, func(t *testing.T) {
			t.Parallel()

			src := writeSource(t, dir, 0o644)

			err := reflink.CloneFile(src, openFile(t, dir), "out", 0o644)
			if !reflink.IsUnsupported(err) {
				t.Fatalf("CloneFile = %v, want an unsupported error", err)
			}

			_, err = os.Lstat(filepath.Join(dir, "out"))
			if !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("destination left behind after a failed clone: %v", err)
			}
		})
	}
}

func TestHasSharedExtent(t *testing.T) {
	t.Parallel()

	const header = "Filesystem type is: 58465342\nFile size of /tmp/shared/f is 4096 (1 block of 4096 bytes)\n" +
		" ext:     logical_offset:        physical_offset: length:   expected: flags:\n"

	const footer = "/tmp/shared/f: 1 extent found\n"

	// extent is the extent line with the index and the tail that follows the
	// physical offsets.
	extent := func(index, tail string) string {
		return "   " + index + ":        0..       0:      12345..     12345:" + tail + "\n"
	}

	for name, tcase := range map[string]struct {
		extents string
		want    bool
	}{
		"shared":             {extent("0", "      1:             last,shared,eof"), true},
		"shared first":       {extent("0", "      1:             shared,last"), true},
		"expected column":    {extent("1", "      1:      12346: shared"), true},
		"not shared":         {extent("0", "      1:             last,eof"), false},
		"no flags":           {extent("0", "      1:"), false},
		"a similar flag":     {extent("0", "      1:             last,unshared,eof"), false},
		"second extent only": {extent("0", " 1:") + extent("1", " 1:  2: last,shared,eof"), true},
	} {
		if got := hasSharedExtent(header + tcase.extents + footer); got != tcase.want {
			t.Errorf("%s: hasSharedExtent = %v, want %v", name, got, tcase.want)
		}
	}
}
