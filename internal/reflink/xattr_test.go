//go:build darwin || linux

package reflink_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix" //nolint:depguard // the tests set and read extended attributes; the default depguard list denies every non-stdlib import

	"go.dw1.io/git-coworktree/internal/reflink" //nolint:depguard // the package under test; the default depguard list denies every import
)

// readOnlyDirName is the read-only directory of the entry of newXattrEntry.
const readOnlyDirName = "rod"

// Attributes that the entry of newXattrEntry carries. A value is not text.
const (
	xattrValue = "a\x00b\xff"
	xattrOther = "second"
)

// setXattr sets the attribute name of path. It skips the test where the file
// system can't hold it, as an old tmpfs can't hold a "user." attribute.
func setXattr(t *testing.T, path, name, value string) {
	t.Helper()

	err := unix.Setxattr(path, name, []byte(value), 0)
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) {
		t.Skipf("%s can't hold the attribute %s: %v", filepath.Dir(path), name, err)
	}

	if err != nil {
		t.Fatalf("set %s on %s: %v", name, path, err)
	}
}

// xattrsOf returns the attributes of path whose name starts with prefix, as a
// map from name to value.
func xattrsOf(t *testing.T, path, prefix string) map[string]string {
	t.Helper()

	size, err := unix.Listxattr(path, nil)
	if err != nil {
		t.Fatalf("list the attributes of %s: %v", path, err)
	}

	names := make([]byte, size)

	size, err = unix.Listxattr(path, names)
	if err != nil {
		t.Fatalf("list the attributes of %s: %v", path, err)
	}

	attrs := map[string]string{}

	for name := range strings.SplitSeq(string(names[:size]), "\x00") {
		if name == "" || !strings.HasPrefix(name, prefix) {
			continue
		}

		value := make([]byte, 256)

		length, err := unix.Getxattr(path, name, value)
		if err != nil {
			t.Fatalf("get %s of %s: %v", name, path, err)
		}

		attrs[name] = string(value[:length])
	}

	return attrs
}

// newXattrEntry writes src/entry below base, and returns src and entry:
//
//	entry/
//	  f        two attributes
//	  ro       0444, one attribute
//	  d/       one attribute
//	  d/g      one attribute
//	  rod/     0555, one attribute
//	  link     -> f
//
// The read-only file and directory show that the attributes are set before the
// mode takes away the right to set them.
func newXattrEntry(t *testing.T, base string) (string, string) {
	t.Helper()

	src := filepath.Join(base, "src")
	entry := filepath.Join(src, "entry")

	for _, dir := range []string{filepath.Join(entry, "d"), filepath.Join(entry, readOnlyDirName)} {
		err := os.MkdirAll(dir, 0o750)
		if err != nil {
			t.Fatal(err)
		}
	}

	writeTreeFile(t, filepath.Join(entry, "f"), "f", 0o644)
	writeTreeFile(t, filepath.Join(entry, "ro"), "ro", 0o644)
	writeTreeFile(t, filepath.Join(entry, "d", "g"), "g", 0o644)

	err := os.Symlink("f", filepath.Join(entry, "link"))
	if err != nil {
		t.Fatal(err)
	}

	setXattr(t, filepath.Join(entry, "f"), xattrName, xattrValue)
	setXattr(t, filepath.Join(entry, "f"), xattrName+".other", xattrOther)
	setXattr(t, filepath.Join(entry, "ro"), xattrName, xattrValue)
	setXattr(t, filepath.Join(entry, "d"), xattrName, xattrValue)
	setXattr(t, filepath.Join(entry, "d", "g"), xattrName, xattrValue)
	setXattr(t, filepath.Join(entry, readOnlyDirName), xattrName, xattrValue)

	chmodDir(t, filepath.Join(entry, "ro"), 0o444)
	chmodDir(t, filepath.Join(entry, readOnlyDirName), readOnlyDir)
	t.Cleanup(func() { chmodDir(t, filepath.Join(entry, readOnlyDirName), writableDir) })

	return src, entry
}

// writeTree is CopyTree or CloneTree.
type writeTree func(srcParent, dstParent *os.File, srcName, dstName string) (reflink.Report, error)

// copyXattrEntry writes the entry of newXattrEntry below srcBase to dst/out with
// write, and returns dst/out.
func copyXattrEntry(t *testing.T, srcBase, dstBase string, write writeTree) string {
	t.Helper()

	src, _ := newXattrEntry(t, srcBase)

	err := os.MkdirAll(dstBase, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	_, err = write(openFile(t, src), openFile(t, dstBase), "entry", "out")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { chmodDir(t, filepath.Join(dstBase, "out", readOnlyDirName), writableDir) })

	return filepath.Join(dstBase, "out")
}

// wantXattrs checks that each file and directory of out holds the attributes of
// its source in entry, among those that start with prefix.
func wantXattrs(t *testing.T, out, prefix string) {
	t.Helper()

	for rel, want := range map[string]map[string]string{
		"f":             {xattrName: xattrValue, xattrName + ".other": xattrOther},
		"ro":            {xattrName: xattrValue},
		"d":             {xattrName: xattrValue},
		"d/g":           {xattrName: xattrValue},
		readOnlyDirName: {xattrName: xattrValue},
	} {
		got := xattrsOf(t, filepath.Join(out, rel), prefix)
		if len(got) != len(want) {
			t.Errorf("%s: attributes %q, want %q", rel, got, want)

			continue
		}

		for name, value := range want {
			if got[name] != value {
				t.Errorf("%s: %s = %q, want %q", rel, name, got[name], value)
			}
		}
	}

	// The modes still are the source's.
	for rel, want := range map[string]os.FileMode{"ro": 0o444, readOnlyDirName: os.ModeDir | readOnlyDir} {
		info, err := os.Lstat(filepath.Join(out, rel))
		if err != nil {
			t.Fatal(err)
		}

		if info.Mode() != want {
			t.Errorf("%s: mode %v, want %v", rel, info.Mode(), want)
		}
	}
}
