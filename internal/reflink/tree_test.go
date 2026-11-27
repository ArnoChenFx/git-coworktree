//go:build darwin || linux

package reflink_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix" //nolint:depguard // mkfifo for the special files the tree holds; the default depguard list denies every non-stdlib import

	"go.dw1.io/git-coworktree/internal/reflink" //nolint:depguard // the package under test; the default depguard list denies every import
)

// Names in the fixture that tests refer to more than once.
const (
	runScript = "run.sh"
	absLink   = "abs"
	toDirName = "to-dir"

	danglingLink = "dangling"
	dirLink      = "dirlink"
	relLink      = "rel"
	subName      = "sub"
	dataBin      = "data.bin"
)

const (
	readOnlyDir os.FileMode = 0o555
	writableDir os.FileMode = 0o700
)

// treeFixture is a source tree and an empty directory to write it into.
type treeFixture struct {
	src, dst *os.File
	srcPath  string
	dstPath  string
	mtime    time.Time
}

// newTreeFixture builds, under t.TempDir, the tree "entry" with every kind of
// node that a worktree include can hold, and an empty destination directory.
//
//	entry/
//	  run.sh         0755, "#!/bin/sh\n"
//	  data.bin       0600, 1 MiB of pattern
//	  empty          0644, no data
//	  sub/deep/f     0644
//	  sub            0555 (read-only: the copy must still fill it)
//	  rel            -> data.bin
//	  abs            -> <outside>/secret
//	  dangling       -> nowhere
//	  dirlink        -> sub
//	  fifo           a named pipe
func newTreeFixture(t *testing.T) *treeFixture {
	t.Helper()

	return newTreeFixtureIn(t, t.TempDir())
}

// newTreeFixtureIn is newTreeFixture below base, which must be empty.
func newTreeFixtureIn(t *testing.T, base string) *treeFixture {
	t.Helper()

	srcPath := filepath.Join(base, "src")
	dstPath := filepath.Join(base, "dst")
	entry := filepath.Join(srcPath, "entry")
	outside := filepath.Join(base, "outside")

	for _, dir := range []string{entry, filepath.Join(entry, subName, "deep"), dstPath, outside} {
		err := os.MkdirAll(dir, 0o750)
		if err != nil {
			t.Fatal(err)
		}
	}

	mtime := fillEntry(t, entry, filepath.Join(outside, "secret"))

	// The read-only mode goes last: it would stop the setup itself. The cleanups
	// give the directories back the write bit that removing them needs. The copy's
	// directory is made later and may not exist.
	chmodDir(t, filepath.Join(entry, "sub"), readOnlyDir)
	t.Cleanup(func() { chmodDir(t, filepath.Join(entry, "sub"), writableDir) })
	t.Cleanup(func() { chmodDir(t, filepath.Join(dstPath, "out", "sub"), writableDir) })

	return &treeFixture{
		src: openFile(t, srcPath), dst: openFile(t, dstPath),
		srcPath: srcPath, dstPath: dstPath, mtime: mtime,
	}
}

// chmodDir sets the mode of dir if it exists.
func chmodDir(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()

	err := os.Chmod(dir, mode)
	if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
		t.Error(err)
	}
}

// fillEntry writes the files, symlinks and the FIFO of the fixture's entry, and
// gives some of them a known modification time, which it returns. secret is a
// file outside the entry that a symlink leads to.
func fillEntry(t *testing.T, entry, secret string) time.Time {
	t.Helper()

	files := map[string]struct {
		content string
		mode    os.FileMode
	}{
		filepath.Join(entry, runScript):            {"#!/bin/sh\n", 0o755},
		filepath.Join(entry, dataBin):              {strings.Repeat("0123456789abcdef", 1<<16), 0o600},
		filepath.Join(entry, "empty"):              {"", 0o644},
		filepath.Join(entry, subName, "deep", "f"): {"deep", 0o644},
		secret: {"do not copy", 0o644},
	}

	for file, spec := range files {
		writeTreeFile(t, file, spec.content, spec.mode)
	}

	links := map[string]string{relLink: dataBin, absLink: secret, danglingLink: "nowhere", dirLink: subName}

	for name, target := range links {
		err := os.Symlink(target, filepath.Join(entry, name))
		if err != nil {
			t.Fatal(err)
		}
	}

	err := unix.Mkfifo(filepath.Join(entry, "fifo"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	// Distinct times let the tests see that they are preserved.
	mtime := time.Date(2001, time.February, 3, 4, 5, 6, 0, time.UTC)

	for _, file := range []string{
		filepath.Join(entry, runScript), filepath.Join(entry, dataBin),
		filepath.Join(entry, subName, "deep", "f"), filepath.Join(entry, subName, "deep"),
	} {
		err = os.Chtimes(file, mtime, mtime)
		if err != nil {
			t.Fatal(err)
		}
	}

	return mtime
}

func writeTreeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()

	err := os.WriteFile(path, []byte(content), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	err = os.Chmod(path, mode)
	if err != nil {
		t.Fatal(err)
	}
}

// checkTree compares the tree at dst/out with the fixture's entry: bytes, kinds,
// permission bits, and symlink targets. Symlinks must be symlinks, which proves
// they were not followed.
func (fix *treeFixture) checkTree(t *testing.T) {
	t.Helper()

	entry := filepath.Join(fix.srcPath, "entry")
	out := filepath.Join(fix.dstPath, "out")

	for _, rel := range []string{
		runScript, dataBin, "empty", subName, "sub/deep", "sub/deep/f", relLink, absLink, danglingLink, dirLink,
	} {
		want, err := os.Lstat(filepath.Join(entry, rel))
		if err != nil {
			t.Fatal(err)
		}

		got, err := os.Lstat(filepath.Join(out, rel))
		if err != nil {
			t.Errorf("%s: %v", rel, err)

			continue
		}

		if got.Mode() != want.Mode() {
			t.Errorf("%s: mode %v, want %v", rel, got.Mode(), want.Mode())
		}

		switch {
		case want.Mode()&os.ModeSymlink != 0:
			wantTarget, _ := os.Readlink(filepath.Join(entry, rel))
			gotTarget, _ := os.Readlink(filepath.Join(out, rel))

			if gotTarget != wantTarget {
				t.Errorf("%s: link target %q, want %q", rel, gotTarget, wantTarget)
			}
		case want.Mode().IsRegular():
			if readFile(filepath.Join(out, rel)) != readFile(filepath.Join(entry, rel)) {
				t.Errorf("%s: content differs", rel)
			}
		}
	}
}

func TestCopyTree(t *testing.T) {
	t.Parallel()

	fix := newTreeFixture(t)

	report, err := reflink.CopyTree(fix.src, fix.dst, "entry", "out")
	if err != nil {
		t.Fatal(err)
	}

	fix.checkTree(t)

	// dataBin is 1 MiB, run.sh 10 bytes, f 4 bytes.
	if want := int64(1<<20 + 10 + 4); report.Bytes != want {
		t.Errorf("Bytes = %d, want %d", report.Bytes, want)
	}

	if want := []string{"entry/fifo"}; !slices.Equal(report.Skipped, want) {
		t.Errorf("Skipped = %v, want %v", report.Skipped, want)
	}

	_, err = os.Lstat(filepath.Join(fix.dstPath, "out", "fifo"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the FIFO was copied: %v", err)
	}

	// The times of files and directories survive; the walk must not leave the
	// directory with the time of its last write.
	for _, rel := range []string{runScript, dataBin, "sub/deep/f", "sub/deep"} {
		info, err := os.Lstat(filepath.Join(fix.dstPath, "out", rel))
		if err != nil {
			t.Fatal(err)
		}

		if !info.ModTime().Equal(fix.mtime) {
			t.Errorf("%s: mtime %v, want %v", rel, info.ModTime(), fix.mtime)
		}
	}

	// Nothing outside the tree was reached through a symlink.
	_, err = os.Lstat(filepath.Join(fix.dstPath, "secret"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a symlink was followed: %v", err)
	}
}

func TestCopyTreeDropsSpecialBits(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	srcPath := filepath.Join(base, "src")
	dstPath := filepath.Join(base, "dst")

	for _, dir := range []string{srcPath, dstPath} {
		err := os.Mkdir(dir, 0o750)
		if err != nil {
			t.Fatal(err)
		}
	}

	file := filepath.Join(srcPath, "setuid")
	writeTreeFile(t, file, "x", 0o755)

	err := os.Chmod(file, 0o755|os.ModeSetuid)
	if err != nil {
		t.Fatal(err)
	}

	_, err = reflink.CopyTree(openFile(t, srcPath), openFile(t, dstPath), "setuid", "out")
	if err != nil {
		t.Fatal(err)
	}

	info, err := os.Lstat(filepath.Join(dstPath, "out"))
	if err != nil {
		t.Fatal(err)
	}

	if info.Mode() != 0o755 {
		t.Errorf("mode = %v, want 0755 without the setuid bit", info.Mode())
	}
}

func TestCopyTreeSingleEntries(t *testing.T) {
	t.Parallel()

	fix := newTreeFixture(t)
	entry := filepath.Join(fix.srcPath, "entry")

	for _, name := range []string{runScript, relLink, danglingLink, dirLink} {
		_, err := reflink.CopyTree(openFile(t, entry), fix.dst, name, "single-"+name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		want, _ := os.Lstat(filepath.Join(entry, name))

		got, err := os.Lstat(filepath.Join(fix.dstPath, "single-"+name))
		if err != nil {
			t.Fatal(err)
		}

		if got.Mode() != want.Mode() {
			t.Errorf("%s: mode %v, want %v", name, got.Mode(), want.Mode())
		}
	}

	// A top-level special file writes nothing and says so.
	_, err := reflink.CopyTree(openFile(t, entry), fix.dst, "fifo", "single-fifo")
	if !errors.Is(err, reflink.ErrSpecialFile) {
		t.Errorf("CopyTree(fifo) = %v, want ErrSpecialFile", err)
	}

	_, err = os.Lstat(filepath.Join(fix.dstPath, "single-fifo"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the FIFO left something behind: %v", err)
	}
}

func TestCopyTreeNeverOverwrites(t *testing.T) {
	t.Parallel()

	fix := newTreeFixture(t)
	existing := filepath.Join(fix.dstPath, "out")

	err := os.WriteFile(existing, []byte("mine"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	_, err = reflink.CopyTree(fix.src, fix.dst, "entry", "out")
	if !errors.Is(err, syscall.EEXIST) {
		t.Errorf("CopyTree onto a file = %v, want EEXIST", err)
	}

	if got := readFile(existing); got != "mine" {
		t.Errorf("the file now holds %q", got)
	}

	// A symlink at the destination is not followed either.
	link := filepath.Join(fix.dstPath, "link")

	err = os.Symlink(filepath.Join(fix.dstPath, "elsewhere"), link)
	if err != nil {
		t.Fatal(err)
	}

	_, err = reflink.CopyTree(openFile(t, filepath.Join(fix.srcPath, "entry")), fix.dst, runScript, "link")
	if !errors.Is(err, syscall.EEXIST) {
		t.Errorf("CopyTree onto a symlink = %v, want EEXIST", err)
	}

	_, err = os.Lstat(filepath.Join(fix.dstPath, "elsewhere"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the symlink was followed: %v", err)
	}
}

func TestCopyTreeMissingSource(t *testing.T) {
	t.Parallel()

	fix := newTreeFixture(t)

	_, err := reflink.CopyTree(fix.src, fix.dst, "nonexistent", "out")
	if !errors.Is(err, syscall.ENOENT) {
		t.Errorf("CopyTree of a missing entry = %v, want ENOENT", err)
	}

	if reflink.IsUnsupported(err) {
		t.Error("a missing entry must not read as unsupported")
	}
}

func TestRenameNoReplace(t *testing.T) {
	t.Parallel()

	dirPath := t.TempDir()
	dir := openFile(t, dirPath)

	for _, name := range []string{"from-dir", toDirName} {
		err := os.Mkdir(filepath.Join(dirPath, name), 0o750)
		if err != nil {
			t.Fatal(err)
		}
	}

	writeTreeFile(t, filepath.Join(dirPath, "from-dir", "x"), "from", 0o644)
	writeTreeFile(t, filepath.Join(dirPath, "from-file"), "from", 0o644)
	writeTreeFile(t, filepath.Join(dirPath, "to-file"), "kept", 0o644)

	for _, pair := range [][2]string{{"from-dir", toDirName}, {"from-file", "to-file"}, {"from-file", toDirName}} {
		err := reflink.RenameNoReplace(dir, pair[0], pair[1])
		if !errors.Is(err, fs.ErrExist) {
			t.Errorf("RenameNoReplace(%s, %s) = %v, want an exists error", pair[0], pair[1], err)
		}
	}

	if got := readFile(filepath.Join(dirPath, "to-file")); got != "kept" {
		t.Errorf("the destination was replaced: %q", got)
	}

	if got := readFile(filepath.Join(dirPath, "from-dir", "x")); got != "from" {
		t.Errorf("the source moved: %q", got)
	}

	err := reflink.RenameNoReplace(dir, "from-dir", "free")
	if err != nil {
		t.Fatal(err)
	}

	if got := readFile(filepath.Join(dirPath, "free", "x")); got != "from" {
		t.Errorf("the renamed directory holds %q", got)
	}
}

func TestTreeInvalidNames(t *testing.T) {
	t.Parallel()

	dir := openFile(t, t.TempDir())

	for _, name := range []string{"", ".", "..", "a/b", "a\x00b"} {
		_, err := reflink.CopyTree(dir, dir, name, "out")
		if err == nil || reflink.IsUnsupported(err) {
			t.Errorf("CopyTree(%q) = %v, want an invalid-name error", name, err)
		}

		_, err = reflink.CopyTree(dir, dir, "in", name)
		if err == nil || reflink.IsUnsupported(err) {
			t.Errorf("CopyTree to %q = %v, want an invalid-name error", name, err)
		}
	}
}
