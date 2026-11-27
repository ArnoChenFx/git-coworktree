package main_test

import (
	"encoding/binary"
	"os"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix" //nolint:depguard // x/sys is a declared dependency; the test reads physical block offsets and clones.
)

// log2physExt is F_LOG2PHYS_EXT from <sys/fcntl.h>, which x/sys has no wrapper for.
const log2physExt = 0x41

// l2pSize is the size of struct log2phys, which is packed: a uint32 of flags, and
// the off_t l2p_contigbytes and l2p_devoffset after it.
const l2pSize = 20

// firstBlock returns the physical device offset of the first block of the file.
func firstBlock(t *testing.T, path string) int64 {
	t.Helper()

	file, err := os.Open(path) //nolint:gosec // The test's own file.
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = file.Close() }()

	var l2p [l2pSize]byte

	// The offset in and out is the logical offset in, the physical one out.
	binary.LittleEndian.PutUint64(l2p[4:12], 1)
	binary.LittleEndian.PutUint64(l2p[12:20], 0)

	//nolint:gosec,staticcheck // x/sys has no wrapper for F_LOG2PHYS_EXT; the buffer lives through the call.
	_, _, errno := unix.Syscall(unix.SYS_FCNTL, file.Fd(), log2physExt, uintptr(unsafe.Pointer(&l2p[0])))
	if errno != 0 {
		t.Fatalf("F_LOG2PHYS_EXT %s: %v", path, errno)
	}

	return int64(binary.LittleEndian.Uint64(l2p[12:20])) //nolint:gosec // A device offset is far below 2^63.
}

// sharesBlocks reports whether the files dst and src have the same first block
// on the device, which is so for a clone and for nothing else. checked is false
// if the platform can't tell.
func sharesBlocks(t *testing.T, src, dst string) (bool, bool) {
	t.Helper()

	return firstBlock(t, src) == firstBlock(t, dst), true
}

// isInline is false: APFS has no inline data.
func isInline(*testing.T, string) bool {
	return false
}

// canClone reports whether the file system of dir clones files, by cloning one.
func canClone(t *testing.T, dir string) bool {
	t.Helper()

	src := dir + "/clone-probe-src"
	dst := dir + "/clone-probe-dst"

	err := os.WriteFile(src, []byte("probe"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = os.Remove(src); _ = os.Remove(dst) }()

	return unix.Clonefile(src, dst, 0) == nil
}
