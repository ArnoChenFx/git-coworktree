//go:build darwin || linux

package reflink

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	"golang.org/x/sys/unix" //nolint:depguard // x/sys is a declared dependency; the test needs its errno values.
)

func TestReadSizedAsksAgainWhenDataAppearsAfterAnEmptyQuery(t *testing.T) {
	t.Parallel()

	// Nothing is there at the size query. By the time of the read, 3 bytes are,
	// and an empty buffer gets the size, not an error.
	var calls int

	got, err := readSized("test", func(buf []byte) (int, error) {
		calls++

		switch calls {
		case 1:
			return 0, nil
		case 2:
			return 3, nil
		case 3:
			return 3, nil
		default:
			return copy(buf, "abc"), nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(got, []byte("abc")) {
		t.Errorf("readSized = %q, want %q", got, "abc")
	}
}

func TestReadSizedAsksAgainOnERANGE(t *testing.T) {
	t.Parallel()

	var calls int

	got, err := readSized("test", func(buf []byte) (int, error) {
		calls++

		switch calls {
		case 1:
			return 1, nil
		case 2:
			return 0, unix.ERANGE
		case 3:
			return 2, nil
		default:
			return copy(buf, "ab"), nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(got, []byte("ab")) {
		t.Errorf("readSized = %q, want %q", got, "ab")
	}
}

func TestReadSizedReturnsEmptyData(t *testing.T) {
	t.Parallel()

	got, err := readSized("test", func([]byte) (int, error) { return 0, nil })
	if err != nil || len(got) != 0 {
		t.Errorf("readSized = %q, %v, want no data and no error", got, err)
	}
}

func TestReadSizedNamesTheCallThatFailed(t *testing.T) {
	t.Parallel()

	_, err := readSized("fgetxattr", func([]byte) (int, error) { return 0, unix.EPERM })
	if !errors.Is(err, unix.EPERM) || err.Error() != "fgetxattr: "+unix.EPERM.Error() {
		t.Errorf("error = %v, want fgetxattr's EPERM", err)
	}
}

func TestIsSkippedXattr(t *testing.T) {
	t.Parallel()

	for _, err := range []error{unix.EPERM, unix.E2BIG, unix.ERANGE, unix.ENOSPC, unix.EDQUOT} {
		if !isSkippedXattr(fmt.Errorf("set: %w", err)) {
			t.Errorf("isSkippedXattr(%v) = false, want true", err)
		}
	}

	// These say that the file system takes no attributes at all, or that
	// something else is wrong.
	for _, err := range []error{unix.ENOTSUP, unix.EOPNOTSUPP, unix.EIO, unix.EACCES, unix.EROFS, unix.EINVAL} {
		if isSkippedXattr(fmt.Errorf("set: %w", err)) {
			t.Errorf("isSkippedXattr(%v) = true, want false", err)
		}
	}
}
