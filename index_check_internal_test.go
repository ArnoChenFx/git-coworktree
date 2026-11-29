//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// gitView returns what git prints for the index of repo, parsed.
func gitView(t *testing.T, repo git) []gitEntry {
	t.Helper()

	entries, err := parseGitEntries([]byte(mustGit(t, repo, "ls-files", "-s", "--debug", "-z")))
	if err != nil {
		t.Fatal(err)
	}

	return entries
}

// TestCompareWithGitAgreesWithEveryFormat has git read each format's index, as git
// wrote it and then with the stat of every entry patched, and expects the comparison
// to find nothing: path, mode, object ID, stage and flags as parsed, and the stat
// as set says it should be.
func TestCompareWithGitAgreesWithEveryFormat(t *testing.T) {
	t.Parallel()

	for _, tcase := range indexCases() {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			repo := tcase.build(t)
			parsed, _ := tcase.read(t, repo)

			none := patchSet{entry: nil, stat: nil, assumeValid: false, before: parsed.states()}

			err := compareWithGit(gitView(t, repo), parsed, &none)
			if err != nil {
				t.Fatalf("as git wrote it: %v", err)
			}

			set := patchSet{entry: nil, stat: nil, assumeValid: false, before: parsed.states()}

			for num := range parsed.entries {
				set.add(num, synthStat(num))
				parsed.setStat(num, synthStat(num))
			}

			parsed.seal()

			err = os.WriteFile(filepath.Join(repo.dir, ".git", "index"), parsed.data, 0o600)
			if err != nil {
				t.Fatal(err)
			}

			err = compareWithGit(gitView(t, repo), parsed, &set)
			if err != nil {
				t.Errorf("patched: %v", err)
			}
		})
	}
}

// TestCompareWithGitSeesAssumeValid sets the assume-valid bit of every entry but the
// first of each format's index, extended flags and version 4 names included, and has
// git read it: git must print the bit for exactly the entries that set covers, and
// the comparison must find the bit that set promises and refuse a file that lacks it,
// or has it on an entry that set doesn't cover, or without a promise.
func TestCompareWithGitSeesAssumeValid(t *testing.T) {
	t.Parallel()

	for _, tcase := range indexCases() {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			repo := tcase.build(t)
			parsed, _ := tcase.read(t, repo)
			set := patchSet{entry: nil, stat: nil, assumeValid: true, before: parsed.states()}

			// The first entry stays as git wrote it.
			for num := 1; num < len(parsed.entries); num++ {
				set.add(num, synthStat(num))
				parsed.setStat(num, synthStat(num))
				parsed.setAssumeValid(num)
			}

			parsed.seal()

			err := os.WriteFile(filepath.Join(repo.dir, ".git", "index"), parsed.data, 0o600)
			if err != nil {
				t.Fatal(err)
			}

			view := gitView(t, repo)

			for num, entry := range view {
				if got, want := entry.flags&flagValid != 0, num > 0; got != want {
					t.Fatalf("git reads entry %d with the assume-valid bit = %v, want %v: flags %x", num, got, want, entry.flags)
				}
			}

			err = compareWithGit(view, parsed, &set)
			if err != nil {
				t.Errorf("assume-valid, as promised: %v", err)
			}

			set.assumeValid = false

			if compareWithGit(view, parsed, &set) == nil {
				t.Error("git reads the bit that set doesn't promise, and the comparison found nothing")
			}

			set.assumeValid = true
			view[1].flags &^= flagValid

			if compareWithGit(view, parsed, &set) == nil {
				t.Error("git reads no bit where set promises one, and the comparison found nothing")
			}

			view[1].flags |= flagValid
			view[0].flags |= flagValid

			if compareWithGit(view, parsed, &set) == nil {
				t.Error("git reads the bit on an entry that set doesn't cover, and the comparison found nothing")
			}
		})
	}
}

// TestCompareWithGitRefuses changes one thing in what git printed, or in what was
// meant to be written, and requires the comparison to say so.
func TestCompareWithGitRefuses(t *testing.T) {
	t.Parallel()

	tcase := indexCases()[0]
	repo := tcase.build(t)
	parsed, _ := tcase.read(t, repo)
	view := gitView(t, repo)

	none := patchSet{entry: nil, stat: nil, assumeValid: false, before: parsed.states()}

	// What git printed for the third entry, changed in one way.
	changes := map[string]func(entry *gitEntry){
		"path":   func(entry *gitEntry) { entry.path += "x" },
		"mode":   func(entry *gitEntry) { entry.mode ^= 0o111 },
		"oid":    func(entry *gitEntry) { entry.oid = strings.Repeat("0", len(entry.oid)) },
		"stage":  func(entry *gitEntry) { entry.stage = 1 },
		"flags":  func(entry *gitEntry) { entry.flags = 0x10 },
		keyCtime: func(entry *gitEntry) { entry.stat.ctimeNsec++ },
		keyMtime: func(entry *gitEntry) { entry.stat.mtimeSec++ },
		"device": func(entry *gitEntry) { entry.stat.dev++ },
		"inode":  func(entry *gitEntry) { entry.stat.ino++ },
		"owner":  func(entry *gitEntry) { entry.stat.uid++ },
		"group":  func(entry *gitEntry) { entry.stat.gid++ },
		keySize:  func(entry *gitEntry) { entry.stat.size++ },
	}

	for name, change := range changes {
		changed := slices.Clone(view)
		change(&changed[2])

		if compareWithGit(changed, parsed, &none) == nil {
			t.Errorf("%s: the comparison found nothing", name)
		}
	}

	if compareWithGit(view[:len(view)-1], parsed, &none) == nil {
		t.Error("fewer entries: the comparison found nothing")
	}

	// A stat that set records is what git must read, whatever the bytes say.
	set := patchSet{entry: nil, stat: nil, assumeValid: false, before: parsed.states()}

	set.add(2, synthStat(2))

	if compareWithGit(view, parsed, &set) == nil {
		t.Error("git reads the stat that the file had, but set says another")
	}

	// An entry that set doesn't cover is what read-tree wrote, whatever the patched
	// index says: a change to it in memory, written to the file, must not pass.
	parsed.setStat(3, synthStat(3))
	parsed.setAssumeValid(3)

	changed := slices.Clone(view)
	changed[3].stat = synthStat(3)
	changed[3].flags |= flagValid

	if compareWithGit(changed, parsed, &none) == nil {
		t.Error("an entry that set doesn't cover changed in the patched index, and the comparison found nothing")
	}
}

// debugRecord is one entry as git prints it, for the cases of TestParseGitEntries.
func debugRecord(lines ...string) string {
	return "100644 " + strings.Repeat("a", 40) + " 0\tdir/file name\n" + "\x00" + strings.Join(lines, "")
}

// goodDebug are the five lines that --debug prints.
func goodDebug() []string {
	return []string{
		"  ctime: 1:2\n", "  mtime: 3:4\n", "  dev: 5\tino: 6\n", "  uid: 7\tgid: 8\n", "  size: 9\tflags: 4000\n",
	}
}

func TestParseGitEntries(t *testing.T) {
	t.Parallel()

	got, err := parseGitEntries([]byte(debugRecord(goodDebug()...) + debugRecord(goodDebug()...)))
	if err != nil || len(got) != 2 {
		t.Fatalf("two good entries: %v, %d entries", err, len(got))
	}

	want := statData{ctimeSec: 1, ctimeNsec: 2, mtimeSec: 3, mtimeNsec: 4, dev: 5, ino: 6, uid: 7, gid: 8, size: 9}
	if got[0].stat != want || got[0].flags != 0x4000 || got[0].mode != 0o100644 || got[0].path != "dir/file name\n" {
		t.Errorf("entry = %+v, want the stat %+v, flags 0x4000, mode 100644 and the path with its newline", got[0], want)
	}
}

// TestParseGitEntriesRefuses: the format of --debug is documented as unstable, so
// whatever isn't the layout this code knows must be an error, never a guess.
func TestParseGitEntriesRefuses(t *testing.T) {
	t.Parallel()

	replace := func(index int, line string) string {
		lines := goodDebug()
		lines[index] = line

		return debugRecord(lines...)
	}

	cases := map[string]string{
		"no debug lines":             debugRecord(),
		"a line missing":             debugRecord(goodDebug()[:4]...),
		"a line cut short":           debugRecord(goodDebug()[:4]...) + "  size: 9\tflags: 0",
		"an unknown key":             replace(2, "  dev: 5\tinode: 6\n"),
		"keys in other order":        replace(3, "  gid: 8\tuid: 7\n"),
		"an extra field":             replace(4, "  size: 9\tflags: 0\textra: 1\n"),
		"a missing field":            replace(4, "  size: 9\n"),
		"a signed number":            replace(2, "  dev: -5\tino: 6\n"),
		"a number too big":           replace(2, "  dev: 4294967296\tino: 6\n"),
		"a time without nanoseconds": replace(0, "  ctime: 1\n"),
		"flags in decimal":           replace(4, "  size: 9\tflags: zz\n"),
		"no indent":                  replace(1, "mtime: 3:4\n"),
		"no NUL":                     "100644 " + strings.Repeat("a", 40) + " 0\tfile\n",
		"no tab":                     "100644 " + strings.Repeat("a", 40) + " 0 file\x00" + strings.Join(goodDebug(), ""),
		"a bad mode":                 "10064x " + strings.Repeat("a", 40) + " 0\tfile\x00" + strings.Join(goodDebug(), ""),
		"a bad stage":                "100644 " + strings.Repeat("a", 40) + " x\tfile\x00" + strings.Join(goodDebug(), ""),
	}

	for name, out := range cases {
		_, err := parseGitEntries([]byte(out))
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
