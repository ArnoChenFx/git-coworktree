package reflink_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix" //nolint:depguard // the tests set attributes of other namespaces; the default depguard list denies every non-stdlib import

	"go.dw1.io/git-coworktree/internal/reflink" //nolint:depguard // the package under test; the default depguard list denies every import
)

// xattrName is the attribute that the tests put on files. Linux copies the
// "user." namespace only.
const xattrName = "user.coworktree"

func TestCopyTreeKeepsUserXattrs(t *testing.T) {
	t.Parallel()

	base := t.TempDir()

	out := copyXattrEntry(t, filepath.Join(base, "from"), filepath.Join(base, "to"), reflink.CopyTree)
	wantXattrs(t, out, "user.")
}

func TestCopyTreeKeepsUserXattrsWithoutReflinks(t *testing.T) {
	t.Parallel()

	for _, base := range fsDirs(t, noReflinkDirsEnv) {
		t.Run(filepath.Base(filepath.Dir(base)), func(t *testing.T) {
			t.Parallel()

			out := copyXattrEntry(t, filepath.Join(base, "from"), filepath.Join(base, "to"), reflink.CopyTree)
			wantXattrs(t, out, "user.")
		})
	}
}

func TestCloneTreeKeepsUserXattrs(t *testing.T) {
	t.Parallel()

	for _, base := range fsDirs(t, reflinkDirsEnv) {
		t.Run(filepath.Base(filepath.Dir(base)), func(t *testing.T) {
			t.Parallel()

			out := copyXattrEntry(t, filepath.Join(base, "from"), filepath.Join(base, "to"), reflink.CloneTree)
			wantXattrs(t, out, "user.")
		})
	}
}

// otherNamespaces are attributes that need privileges to set, or mean something
// else than data of the file.
func otherNamespaces() []string {
	return []string{"trusted.coworktree", "security.coworktree"}
}

func TestCopyTreeSkipsOtherXattrNamespaces(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	src, entry := newXattrEntry(t, filepath.Join(base, "from"))

	var set []string

	for _, name := range otherNamespaces() {
		err := unix.Setxattr(filepath.Join(entry, "f"), name, []byte("x"), 0)
		if err != nil {
			t.Logf("can't set %s on the source: %v", name, err)

			continue
		}

		set = append(set, name)
	}

	if len(set) == 0 {
		t.Skip("setting a trusted or security attribute needs CAP_SYS_ADMIN, which this process lacks")
	}

	dst := filepath.Join(base, "to")

	err := unix.Mkdir(dst, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	_, err = reflink.CopyTree(openFile(t, src), openFile(t, dst), "entry", "out")
	if err != nil {
		t.Fatal(err)
	}

	copied := filepath.Join(dst, "out", "f")

	for _, name := range set {
		_, err = unix.Getxattr(copied, name, make([]byte, 8))
		if !errors.Is(err, unix.ENODATA) {
			t.Errorf("the copy has %s, or can't be read: %v", name, err)
		}
	}

	if got := xattrsOf(t, copied, "user."); got[xattrName] != xattrValue {
		t.Errorf("the user attributes are %q", got)
	}
}

// bigXattrName is an attribute that some file systems can't hold. 16 KiB is
// under the 64 KiB limit of the VFS and over the 4 KiB block of an ext4 without
// ea_inode, which keeps all the attributes of an inode in one block.
const (
	bigXattrName = "user.big"
	bigXattrSize = 16 << 10
)

func TestCopyTreeSkipsAnXattrThatTheDestinationCantHold(t *testing.T) {
	t.Parallel()

	srcBase := fsDirs(t, reflinkDirsEnv)[0]

	for _, base := range fsDirs(t, noReflinkDirsEnv) {
		t.Run(filepath.Base(filepath.Dir(base)), func(t *testing.T) {
			t.Parallel()

			src, err := os.MkdirTemp(srcBase, "from-") //nolint:usetesting // must live on the filesystem under test
			if err != nil {
				t.Fatal(err)
			}

			srcFile := filepath.Join(src, "f")
			writeTreeFile(t, srcFile, "f", 0o644)
			setXattr(t, srcFile, xattrName, xattrValue)
			setXattr(t, srcFile, bigXattrName, strings.Repeat("x", bigXattrSize))

			_, err = reflink.CopyTree(openFile(t, src), openFile(t, base), "f", "out")
			if err != nil {
				t.Fatal(err)
			}

			out := filepath.Join(base, "out")

			if got := readFile(out); got != "f" {
				t.Errorf("out holds %q", got)
			}

			if got := xattrsOf(t, out, xattrName); len(got) != 1 || got[xattrName] != xattrValue {
				t.Errorf("attributes %q, want only %s with its value", got, xattrName)
			}

			// A destination with room for it, such as tmpfs, keeps it; ext4 without
			// ea_inode skips it. Both are right, so the test only says which.
			size, err := unix.Getxattr(out, bigXattrName, nil)

			switch {
			case err == nil:
				t.Logf("%s kept %s (%d bytes)", base, bigXattrName, size)
			case errors.Is(err, unix.ENODATA):
				t.Logf("%s skipped %s", base, bigXattrName)
			default:
				t.Errorf("read the size of %s: %v", bigXattrName, err)
			}
		})
	}
}
