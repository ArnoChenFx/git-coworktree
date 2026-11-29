//go:build !windows

package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pjbgf/sha1cd" //nolint:depguard // the module's hash for SHA-1 repositories; the test seals indexes it builds.
	"golang.org/x/sys/unix"   //nolint:depguard // x/sys is a declared dependency; the test builds the Stat_t that git's fields come from.
)

// The settings, names and arguments that several cases repeat.
const (
	keyIndexVersion = "index.version"
	keySkipHash     = "index.skipHash"
	initSHA256      = "--object-format=sha256"
	nameIntentToAdd = "v3 intent-to-add"
	fileEmpty       = "zero-length"
	fileFirst       = "first.txt"
	fileSecond      = "dir/sub/second.txt"
	settingTrue     = "true"
)

// indexCase makes the repository whose index one of the formats that git writes.
type indexCase struct {
	name    string
	init    []string // more arguments for "git init"
	config  []string // pairs of repository settings, set before the files are added
	prep    func(t *testing.T, repo git)
	version uint32
	hashLen int
	zeroSum bool
}

// longPath returns a path whose length doesn't fit the 12 bits that an index entry
// has for it: v2 and v3 then mark the length as "at least 4095" and end the name
// with a NUL.
func longPath() string {
	return strings.Repeat(strings.Repeat("x", 250)+"/", 17) + "file"
}

func indexCases() []indexCase {
	skipWorktree := func(t *testing.T, repo git) {
		t.Helper()
		mustGit(t, repo, "update-index", "--skip-worktree", fileFirst)
	}
	intentToAdd := func(t *testing.T, repo git) {
		t.Helper()

		err := os.WriteFile(filepath.Join(repo.dir, "later.txt"), []byte("later\n"), 0o600)
		if err != nil {
			t.Fatal(err)
		}

		mustGit(t, repo, "add", "--intent-to-add", "later.txt")
	}

	return []indexCase{
		{name: "v2", init: nil, config: nil, prep: nil, version: 2, hashLen: 20, zeroSum: false},
		{name: "v3 skip-worktree", init: nil, config: nil, prep: skipWorktree, version: 3, hashLen: 20, zeroSum: false},
		{name: nameIntentToAdd, init: nil, config: nil, prep: intentToAdd, version: 3, hashLen: 20, zeroSum: false},
		{name: "v4", init: nil, config: []string{keyIndexVersion, "4"}, prep: nil, version: 4, hashLen: 20, zeroSum: false},
		{
			name: "v4 with extended flags", init: nil, config: []string{keyIndexVersion, "4"}, prep: skipWorktree,
			version: 4, hashLen: 20, zeroSum: false,
		},
		{
			name: "sha256", init: []string{initSHA256}, config: nil, prep: nil,
			version: 2, hashLen: 32, zeroSum: false,
		},
		{
			name: "sha256 v4", init: []string{initSHA256}, config: []string{keyIndexVersion, "4"}, prep: nil,
			version: 4, hashLen: 32, zeroSum: false,
		},
		{
			name: "skipHash", init: nil, config: []string{keySkipHash, settingTrue}, prep: nil,
			version: 2, hashLen: 20, zeroSum: true,
		},
		{
			name: "sha256 skipHash v4", init: []string{initSHA256},
			config: []string{keyIndexVersion, "4", keySkipHash, settingTrue}, prep: nil,
			version: 4, hashLen: 32, zeroSum: true,
		},
	}
}

func mustGit(t *testing.T, repo git, args ...string) string {
	t.Helper()

	out, err := repo.query(t.Context(), args...)
	if err != nil {
		t.Fatal(err)
	}

	return string(out)
}

// build creates the repository, commits files that give the index several
// directories, an executable, an empty file and a path that is too long for the
// entry's length field, and runs prep.
func (tcase indexCase) build(t *testing.T) git {
	t.Helper()

	repo, _ := testRepoWith(t, tcase.init...)

	for pair := range slices.Chunk(tcase.config, 2) {
		mustGit(t, repo, "config", pair[0], pair[1])
	}

	// The settings that decide how a new index is written apply to an index that
	// doesn't exist yet, and testRepo's first commit made one.
	err := os.Remove(filepath.Join(repo.dir, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}

	for rel, content := range map[string]string{
		fileFirst: "a\n", fileSecond: "b\n", "dir/sub/third.txt": "c\n", "dir/fourth.txt": "d\n",
		"dir2/fifth.txt": "e\n", fileEmpty: "", "bin/run.sh": "#!/bin/sh\n",
	} {
		path := filepath.Join(repo.dir, rel)

		err := os.MkdirAll(filepath.Dir(path), 0o750)
		if err != nil {
			t.Fatal(err)
		}

		err = os.WriteFile(path, []byte(content), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	mustGit(t, repo, "add", "-A")

	blob := strings.TrimSpace(mustGit(t, repo, "hash-object", "-w", "--stdin"))
	if blob == "" {
		t.Fatal("hash-object printed nothing")
	}

	mustGit(t, repo, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+longPath())
	mustGit(t, repo, "commit", "-q", "-m", "files")

	if tcase.prep != nil {
		tcase.prep(t, repo)
	}

	return repo
}

// read returns the repository's index, parsed from a copy that the test may
// change, and the bytes that git wrote.
func (tcase indexCase) read(t *testing.T, repo git) (*index, []byte) {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(repo.dir, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}

	parsed, err := parseIndex(bytes.Clone(data), tcase.hashLen)
	if err != nil {
		t.Fatal(err)
	}

	return parsed, data
}

// synthStat is a stat block that no file has, with every field set to a value
// that the 32 bits of the index hold: the size is above 2^31 to catch a signed
// read.
func synthStat(i int) statData {
	n := uint32(i) //nolint:gosec // The number of an entry of a small test index.

	return statData{
		ctimeSec: 1_700_000_000 + n, ctimeNsec: 100 + n, mtimeSec: 1_600_000_000 + n, mtimeNsec: 200 + n,
		dev: 7, ino: 1000 + n, uid: 501, gid: 20, size: 3_000_000_000 + n,
	}
}

// debugStats returns the stat data of every entry as "git ls-files --debug" prints it.
func debugStats(t *testing.T, repo git) map[string]*statData {
	t.Helper()

	stats := map[string]*statData{}
	current := new(statData)

	for line := range strings.Lines(mustGit(t, repo, "ls-files", "--debug")) {
		line = strings.TrimSuffix(line, "\n")

		if !strings.HasPrefix(line, "  ") {
			current = new(statData)
			stats[line] = current

			continue
		}

		parseDebugLine(t, strings.TrimSpace(line), current)
	}

	return stats
}

// parseDebugLine reads one indented line of "git ls-files --debug" into stat.
func parseDebugLine(t *testing.T, line string, stat *statData) {
	t.Helper()

	for field := range strings.SplitSeq(line, "\t") {
		key, value, _ := strings.Cut(field, ": ")

		switch key {
		case keyCtime:
			stat.ctimeSec, stat.ctimeNsec = parsePair(t, value)
		case keyMtime:
			stat.mtimeSec, stat.mtimeNsec = parsePair(t, value)
		case "dev":
			stat.dev = parseUint(t, value)
		case "ino":
			stat.ino = parseUint(t, value)
		case "uid":
			stat.uid = parseUint(t, value)
		case "gid":
			stat.gid = parseUint(t, value)
		case keySize:
			stat.size = parseUint(t, value)
		}
	}
}

func parsePair(t *testing.T, value string) (uint32, uint32) {
	t.Helper()

	sec, nsec, _ := strings.Cut(value, ":")

	return parseUint(t, sec), parseUint(t, nsec)
}

func parseUint(t *testing.T, value string) uint32 {
	t.Helper()

	n, err := strconv.ParseUint(value, 10, 32)
	if err != nil {
		t.Fatalf("parse %q: %v", value, err)
	}

	return uint32(n)
}

// TestParseIndexMatchesGit checks every format against what git itself lists.
func TestParseIndexMatchesGit(t *testing.T) {
	t.Parallel()

	for _, tcase := range indexCases() {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			repo := tcase.build(t)
			parsed, _ := tcase.read(t, repo)

			if parsed.version != tcase.version {
				t.Errorf("version = %d, want %d", parsed.version, tcase.version)
			}

			if parsed.zeroSum != tcase.zeroSum {
				t.Errorf("zero trailer = %v, want %v", parsed.zeroSum, tcase.zeroSum)
			}

			if !slices.Contains(parsed.exts, "TREE") {
				t.Errorf("extensions = %q, want the cache tree among them", parsed.exts)
			}

			got := make([]string, 0, len(parsed.entries))

			for _, entry := range parsed.entries {
				got = append(got, fmt.Sprintf("%06o %x %d\t%s", entry.mode, entry.oid, entry.stage(), entry.name))
			}

			want := strings.Split(strings.TrimSuffix(mustGit(t, repo, "ls-files", "-s"), "\n"), "\n")
			if !slices.Equal(got, want) {
				t.Errorf("entries:\n%q\ngit lists:\n%q", got, want)
			}
		})
	}
}

// TestIndexPatchRoundTrip overwrites the stat data of every entry, as the real
// patch does for the files that it verified, and has git read the result.
func TestIndexPatchRoundTrip(t *testing.T) {
	t.Parallel()

	for _, tcase := range indexCases() {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			repo := tcase.build(t)
			patched, before := tcase.read(t, repo)
			tailBefore := bytes.Clone(patched.tail())

			for num := range patched.entries {
				patched.setStat(num, synthStat(num))
			}

			patched.seal()

			err := os.WriteFile(filepath.Join(repo.dir, ".git", "index"), patched.data, 0o600)
			if err != nil {
				t.Fatal(err)
			}

			assertGitReadsPatched(t, repo, tcase, patched)

			reread, err := parseIndex(patched.data, tcase.hashLen)
			if err != nil {
				t.Fatal(err)
			}

			if !bytes.Equal(reread.tail(), tailBefore) {
				t.Error("the extensions changed")
			}

			assertOnlyStatChanged(t, before, patched.data, patched)
		})
	}
}

// assertGitReadsPatched checks that git reads the stat that setStat wrote, keeps the
// zero trailer if there was one, and finds the index sound.
func assertGitReadsPatched(t *testing.T, repo git, tcase indexCase, patched *index) {
	t.Helper()

	if patched.zeroSum != tcase.zeroSum {
		t.Errorf("zero trailer = %v after sealing, want %v", patched.zeroSum, tcase.zeroSum)
	}

	got := debugStats(t, repo)

	for num, entry := range patched.entries {
		if want := synthStat(num); got[string(entry.name)] == nil || *got[string(entry.name)] != want {
			t.Errorf("git reads the stat of %.20q as %+v, want %+v", entry.name, got[string(entry.name)], want)
		}
	}

	mustGit(t, repo, "fsck", "--no-dangling")

	// An intent-to-add entry is in the index but not in HEAD, which only that case differs in.
	if tcase.name != nameIntentToAdd {
		mustGit(t, repo, "diff-index", "--cached", "--quiet", "HEAD")
	}
}

// assertOnlyStatChanged checks that after differs from before in the stat fields
// of the entries and the trailer only: the stat is ctime, mtime, dev, ino, uid, gid
// and size, and the mode, the object ID, the flags and the names stay.
func assertOnlyStatChanged(t *testing.T, before, after []byte, parsed *index) {
	t.Helper()

	if len(before) != len(after) {
		t.Fatalf("the index grew from %d to %d bytes", len(before), len(after))
	}

	const modeOff, modeLen = 24, 4

	changed := make([]bool, len(before))

	for _, entry := range parsed.entries {
		for off := entry.off; off < entry.off+modeOff; off++ {
			changed[off] = true
		}

		for off := entry.off + modeOff + modeLen; off < entry.off+entryFixedLen; off++ {
			changed[off] = true
		}
	}

	if !parsed.zeroSum {
		for off := len(before) - parsed.hashLen; off < len(before); off++ {
			changed[off] = true
		}
	}

	for off := range before {
		if before[off] != after[off] && !changed[off] {
			t.Fatalf("byte %d changed, and no stat field or trailer covers it", off)
		}
	}
}

func TestIndexSealComputesTheTrailer(t *testing.T) {
	t.Parallel()

	for _, tcase := range indexCases() {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			repo := tcase.build(t)
			parsed, _ := tcase.read(t, repo)

			err := parsed.checkTrailer()
			if err != nil {
				t.Errorf("git's own index: %v", err)
			}

			parsed.setStat(0, synthStat(0))

			if !tcase.zeroSum && parsed.checkTrailer() == nil {
				t.Error("the trailer still matches after the stat changed")
			}

			parsed.seal()

			err = parsed.checkTrailer()
			if err != nil {
				t.Errorf("sealed index: %v", err)
			}
		})
	}
}

// TestParseIndexRefuses covers the indexes that the patch must leave to git's own
// refresh: the extensions that make the entries incomplete, a version this code
// doesn't know, and bytes that are no index.
func TestParseIndexRefuses(t *testing.T) {
	t.Parallel()

	build := indexCase{name: "v2", init: nil, config: nil, prep: nil, version: 2, hashLen: 20, zeroSum: false}
	repo := build.build(t)
	_, data := build.read(t, repo)

	withVersion := func(version uint32) []byte {
		out := bytes.Clone(data)
		binary.BigEndian.PutUint32(out[4:], version)

		return reseal(out)
	}

	cases := []struct {
		name string
		data []byte
	}{
		{"split index", withExtension(data, "link", []byte{0, 0, 0, 0})},
		{"sparse index", withExtension(data, "sdir", nil)},
		{"unknown required extension", withExtension(data, "xyzw", nil)},
		{"version 1", withVersion(1)},
		{"version 5", withVersion(5)},
		{"bad signature", append([]byte("DIRX"), data[4:]...)},
		{"no bytes", nil},
	}

	for _, tcase := range cases {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			_, err := parseIndex(tcase.data, build.hashLen)
			if err == nil {
				t.Fatal("parseIndex accepted the index")
			}
		})
	}

	// An optional extension that this code doesn't know is kept, as git keeps it.
	parsed, err := parseIndex(withExtension(data, "XYZW", []byte("payload")), build.hashLen)
	if err != nil || !slices.Contains(parsed.exts, "XYZW") {
		t.Errorf("optional extension: %v, extensions %q", err, parsed.exts)
	}
}

// withExtension returns data with an extension added before the trailer, and the
// trailer computed again.
func withExtension(data []byte, sig string, payload []byte) []byte {
	body := bytes.Clone(data[:len(data)-sha1cd.Size])
	body = append(body, sig...)
	body = binary.BigEndian.AppendUint32(body, uint32(len(payload))) //nolint:gosec // A few bytes.
	body = append(body, payload...)

	return reseal(append(body, make([]byte, sha1cd.Size)...))
}

// reseal computes the SHA-1 trailer of data again.
func reseal(data []byte) []byte {
	sum, _ := sha1cd.Sum(data[:len(data)-sha1cd.Size])
	copy(data[len(data)-sha1cd.Size:], sum[:])

	return data
}

// TestParseIndexTruncated cuts a real index at every length. The parser must say
// that it is no index, and never read past what it was given.
func TestParseIndexTruncated(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"v2", "v4", "sha256 v4"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tcase := indexCases()[slices.IndexFunc(indexCases(), func(c indexCase) bool { return c.name == name })]
			repo := tcase.build(t)
			_, data := tcase.read(t, repo)

			// Every length near the ends, and a sample of the rest: the path that is too long
			// for its field makes the index large.
			for length := range data {
				if length > 300 && len(data)-length > 300 && length%61 != 0 {
					continue
				}

				parsed, err := parseIndex(data[:length], tcase.hashLen)
				if err == nil {
					// Cut where the entries end, the last bytes pass for a trailer.
					err = parsed.checkTrailer()
				}

				if err == nil {
					t.Fatalf("parseIndex accepted %d of %d bytes", length, len(data))
				}
			}
		})
	}
}

func TestIndexEntryCountMustMatch(t *testing.T) {
	t.Parallel()

	tcase := indexCases()[0]
	repo := tcase.build(t)
	_, data := tcase.read(t, repo)

	more := bytes.Clone(data)
	binary.BigEndian.PutUint32(more[8:], binary.BigEndian.Uint32(more[8:])+1)

	_, err := parseIndex(reseal(more), tcase.hashLen)
	if err == nil {
		t.Error("parseIndex accepted an index that has fewer entries than its header says")
	}

	if err != nil && !errors.Is(err, errIndexMalformed) {
		t.Errorf("error = %v, want one that wraps errIndexMalformed", err)
	}
}

func TestStatDataOf(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "f")

	err := os.WriteFile(file, []byte("12345"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	// A time that no clock of the test run gives, with nanoseconds that every file system keeps.
	when := time.Unix(1_700_000_123, 456_789_000)

	err = os.Chtimes(file, when, when)
	if err != nil {
		t.Fatal(err)
	}

	stat := lstatOf(t, file)

	got := statDataOf(&stat)
	if got.size != 5 || got.mtimeSec != 1_700_000_123 || got.mtimeNsec != 456_789_000 {
		t.Errorf("statDataOf = %+v, want the size 5 and the mtime 1700000123.456789000", got)
	}

	if got.ino == 0 || got.uid != stat.Uid || got.gid != stat.Gid || got.ctimeSec == 0 {
		t.Errorf("statDataOf = %+v, want the inode, owner and ctime of the file (%d, %d, %d)",
			got, stat.Ino, stat.Uid, stat.Gid)
	}
}

// TestStatDataOfKeepsThe32LowBits: git keeps the low 32 bits, as fill_stat_data
// does for a file above 4 GiB.
func TestStatDataOfKeepsThe32LowBits(t *testing.T) {
	t.Parallel()

	var stat unix.Stat_t

	stat.Size = 1<<32 + 7

	if got := statDataOf(&stat); got.size != 7 {
		t.Errorf("size of 2^32+7 bytes = %d, want 7", got.size)
	}
}

// tail returns the bytes between the entries and the trailer: the extensions.
func (ix *index) tail() []byte {
	return ix.data[ix.entriesEnd : len(ix.data)-ix.hashLen]
}
