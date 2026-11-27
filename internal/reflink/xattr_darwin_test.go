package reflink_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix" //nolint:depguard // statfs to check which file system a directory is on; the default depguard list denies every non-stdlib import

	"go.dw1.io/git-coworktree/internal/reflink" //nolint:depguard // the package under test; the default depguard list denies every import
)

// xattrName is the attribute that the tests put on files. macOS takes any name.
const xattrName = "com.example.coworktree"

// The tests that need a file system other than the one of TMPDIR read its
// mount point from these variables, and skip when one is unset. Make the images
// with hdiutil, as docs/CONTRIBUTING.md describes for the other mounts:
//
//	hdiutil create -size 64m -fs HFS+ -volname COWHFS -type SPARSE hfs
//	hdiutil create -size 64m -fs MS-DOS -volname COWFAT -type SPARSE fat
//	hdiutil attach -nobrowse -mountpoint "$PWD/hfs-mnt" hfs.sparseimage
//	hdiutil attach -nobrowse -mountpoint "$PWD/fat-mnt" fat.sparseimage
const (
	hfsDirEnv   = "COWORKTREE_TEST_HFS_DIR"
	msdosDirEnv = "COWORKTREE_TEST_MSDOS_DIR"
)

// fsTypeOf returns the file system type that statfs reports for dir.
func fsTypeOf(t *testing.T, dir string) string {
	t.Helper()

	var stat unix.Statfs_t

	err := unix.Statfs(dir, &stat)
	if err != nil {
		t.Fatal(err)
	}

	return unix.ByteSliceToString(stat.Fstypename[:])
}

// volumeDir returns a new directory on the volume that env names, and checks
// the volume's type. It skips the test when env is unset.
func volumeDir(t *testing.T, env, fstype string) string {
	t.Helper()

	mount := os.Getenv(env)
	if mount == "" {
		t.Skipf("%s is unset", env)
	}

	if got := fsTypeOf(t, mount); got != fstype {
		t.Fatalf("%s is %s: %s, want %s", env, mount, got, fstype)
	}

	dir, err := os.MkdirTemp(mount, "reflink-xattr-") //nolint:usetesting // must live on the volume under test
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(dir) }) //nolint:gosec // dir was just made by MkdirTemp

	return dir
}

func TestCopyTreeKeepsXattrsOnAPFS(t *testing.T) {
	t.Parallel()

	base := apfsDir(t)

	out := copyXattrEntry(t, filepath.Join(base, "from"), filepath.Join(base, "to"), reflink.CopyTree)
	wantXattrs(t, out, xattrName)
}

func TestCopyTreeKeepsXattrsOnHFS(t *testing.T) {
	t.Parallel()

	dir := volumeDir(t, hfsDirEnv, "hfs")

	out := copyXattrEntry(t, t.TempDir(), dir, reflink.CopyTree)
	wantXattrs(t, out, xattrName)
	noDotUnderscore(t, dir)
}

func TestCopyTreeSkipsAnXattrThatTheVolumeCantHold(t *testing.T) {
	t.Parallel()

	dir := volumeDir(t, hfsDirEnv, "hfs")

	src := t.TempDir()
	writeTreeFile(t, filepath.Join(src, "f"), "f", 0o644)
	setXattr(t, filepath.Join(src, "f"), xattrName, xattrValue)

	// The image is 64 MiB, so the volume can't hold this one, and the entry
	// still has to get its data and its other attribute.
	const tooBig = 80 << 20

	setXattr(t, filepath.Join(src, "f"), "com.example.big", strings.Repeat("x", tooBig))

	_, err := reflink.CopyTree(openFile(t, src), openFile(t, dir), "f", "out")
	if err != nil {
		t.Fatal(err)
	}

	if got := readFile(filepath.Join(dir, "out")); got != "f" {
		t.Errorf("out holds %q", got)
	}

	if got := xattrsOf(t, filepath.Join(dir, "out"), xattrName); len(got) != 1 || got[xattrName] != xattrValue {
		t.Errorf("attributes %q, want only %s", got, xattrName)
	}

	if got := xattrsOf(t, filepath.Join(dir, "out"), "com.example.big"); len(got) != 0 {
		t.Errorf("the attribute that the volume can't hold was set: %d names", len(got))
	}
}

func TestCopyTreeDropsXattrsOnMSDOS(t *testing.T) {
	t.Parallel()

	dir := volumeDir(t, msdosDirEnv, "msdos")

	out := copyXattrEntry(t, t.TempDir(), dir, reflink.CopyTree)

	// FAT has no attributes of its own, and macOS would keep them in "._" files
	// next to the files, which git sees as untracked.
	for _, rel := range []string{"f", "ro", "d", "d/g", readOnlyDirName} {
		if got := xattrsOf(t, filepath.Join(out, rel), xattrName); len(got) != 0 {
			t.Errorf("%s: attributes %q, want none", rel, got)
		}
	}

	// The volume holds a "._" file for each file anyway, with the attribute
	// "com.apple.provenance" that macOS gives to what a process creates. None may
	// hold the attribute that the entry carried.
	noXattrInAppleDouble(t, dir, xattrName)

	if got := readFile(filepath.Join(out, "f")); got != "f" {
		t.Errorf("f holds %q", got)
	}
}

// noDotUnderscore checks that dir holds no AppleDouble file, which a volume
// without native attributes makes to hold the attributes. Only a volume with
// native attributes can pass: macOS gives every file that a process creates the
// attribute "com.apple.provenance", and a FAT volume stores even that one in
// an AppleDouble file.
func noDotUnderscore(t *testing.T, dir string) {
	t.Helper()

	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if strings.HasPrefix(entry.Name(), "._") {
			t.Errorf("%s: an AppleDouble file", path)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// noXattrInAppleDouble checks that no AppleDouble file below dir holds the
// attribute name, which is what writing it to a volume without native
// attributes does.
func noXattrInAppleDouble(t *testing.T, dir, name string) {
	t.Helper()

	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if !strings.HasPrefix(entry.Name(), "._") || entry.IsDir() {
			return nil
		}

		if strings.Contains(readFile(path), name) {
			t.Errorf("%s holds the attribute %s", path, name)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
