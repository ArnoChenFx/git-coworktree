//go:build !windows

package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Recorded from "git ls-files -z -v -s -m" and "git ls-tree -r -l -z HEAD" (git
// 2.50.1) in a repository where:
//
//	a.txt   is clean
//	b.txt   is assume-unchanged (tag h)
//	c.txt   is skip-worktree (tag S)
//	d.txt   has unstaged changes (a second record, tag C)
//	e.txt   has staged and unstaged changes (the index has another blob, and tag C)
//	link    is a symlink
//	mod     is a gitlink whose directory was removed (tag C)
//	run.sh  is executable
const (
	recordedIndexList = "H 100644 78981922613b2afb6025042ff6bd878ac1994e85 0\ta.txt\x00" +
		"h 100644 61780798228d17af2d34fce4cfbdf35556832472 0\tb.txt\x00" +
		"S 100644 f2ad6c76f0115a6ba5b00456a849810e7ec0af20 0\tc.txt\x00" +
		"H 100644 4bcfe98e640c8284511312660fb8709b0afa888e 0\td.txt\x00" +
		"C 100644 4bcfe98e640c8284511312660fb8709b0afa888e 0\td.txt\x00" +
		"H 100644 1c507261389e25abfe3620ddd348c73f4eb3b91e 0\te.txt\x00" +
		"C 100644 1c507261389e25abfe3620ddd348c73f4eb3b91e 0\te.txt\x00" +
		"H 120000 8d14cbf983b3fad683171c9418998d9f68340823 0\tlink\x00" +
		"H 160000 0123456789012345678901234567890123456789 0\tmod\x00" +
		"C 160000 0123456789012345678901234567890123456789 0\tmod\x00" +
		"H 100755 1a2485251c33a70432394c93fb89330ef214bfc9 0\trun.sh\x00" +
		"H 100644 587be6b4c3f93f93c489c0111bba5596147a26cb 0\tsub/x y\x00"

	recordedTreeList = "100644 blob 78981922613b2afb6025042ff6bd878ac1994e85       2\ta.txt\x00" +
		"100644 blob 61780798228d17af2d34fce4cfbdf35556832472       2\tb.txt\x00" +
		"100644 blob f2ad6c76f0115a6ba5b00456a849810e7ec0af20       2\tc.txt\x00" +
		"100644 blob 4bcfe98e640c8284511312660fb8709b0afa888e       2\td.txt\x00" +
		"100644 blob d905d9da82c97264ab6f4920e20242e088850ce9       2\te.txt\x00" +
		"120000 blob 8d14cbf983b3fad683171c9418998d9f68340823       5\tlink\x00" +
		"160000 commit 0123456789012345678901234567890123456789       -\tmod\x00" +
		"100755 blob 1a2485251c33a70432394c93fb89330ef214bfc9      10\trun.sh\x00" +
		"100644 blob 587be6b4c3f93f93c489c0111bba5596147a26cb       2\tsub/x y\x00"

	// An unmerged path has one record per stage, each followed by a C record.
	recordedUnmerged = "M 100644 df967b96a579e45a18b8251732d16804b2e56a55 1\tf\x00" +
		"C 100644 df967b96a579e45a18b8251732d16804b2e56a55 1\tf\x00" +
		"M 100644 975fbec8256d3e8a3797e7a3611380f27c49f4ac 2\tf\x00" +
		"C 100644 975fbec8256d3e8a3797e7a3611380f27c49f4ac 2\tf\x00" +
		"M 100644 587be6b4c3f93f93c489c0111bba5596147a26cb 3\tf\x00" +
		"C 100644 587be6b4c3f93f93c489c0111bba5596147a26cb 3\tf\x00"
)

const (
	oidA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	oidB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	pathF    = "f"
	pathRun  = "run.sh"
	pathPlus = "a/b"
	pathAX   = "a/x"

	valueSet = "set"

	pathPlain = "plain"
	pathDirX  = "dir/x"
	pathDirY  = "dir/y"
)

// indexRec builds a record of "git ls-files -z -v -s -m" for the blob oidA.
func indexRec(tag, mode, stage, path string) string {
	return fmt.Sprintf("%s %s %s %s\t%s\x00", tag, mode, oidA, stage, path)
}

// treeRec builds a record of "git ls-tree -r -l -z".
func treeRec(mode, typ, oid string, size int, path string) string {
	return fmt.Sprintf("%s %s %s %7d\t%s\x00", mode, typ, oid, size, path)
}

// describeFiles returns "path:size", or "path:size:x" for an executable.
func describeFiles(files []seedFile) []string {
	got := make([]string, 0, len(files))

	for _, file := range files {
		desc := fmt.Sprintf("%s:%d", file.path, file.size)
		if file.exec {
			desc += ":x"
		}

		got = append(got, desc)
	}

	return got
}

// selectCase is one call of selectFiles on two recorded listings.
type selectCase struct {
	name  string
	index string
	tree  string
	want  []string
}

func sel(name, index, tree string, want ...string) selectCase {
	return selectCase{name: name, index: index, tree: tree, want: want}
}

func selectCases() []selectCase {
	plainF := treeRec(modeFile, "blob", oidA, 1, pathF)

	return []selectCase{
		sel("recorded: tags, modes and OIDs", recordedIndexList, recordedTreeList,
			"a.txt:2", "run.sh:10:x", "sub/x y:2"),
		sel("recorded: unmerged paths in every stage", recordedUnmerged, plainF),
		sel("a record with another stage disqualifies the path",
			indexRec("H", modeFile, "0", pathF)+indexRec("M", modeFile, "2", pathF), plainF),
		sel("stage 1 with tag H", indexRec("H", modeFile, "1", pathF), plainF),
		sel("the target has another blob", indexRec("H", modeFile, "0", pathF),
			treeRec(modeFile, "blob", oidB, 1, pathF)),
		sel("the target gains the exec bit", indexRec("H", modeFile, "0", pathF),
			treeRec(modeExec, "blob", oidA, 1, pathF)),
		sel("the target loses the exec bit", indexRec("H", modeExec, "0", pathF), plainF),
		sel("the target is a symlink at the path", indexRec("H", modeFile, "0", pathF),
			treeRec("120000", "blob", oidA, 1, pathF)),
		sel("the target lacks the path", indexRec("H", modeFile, "0", pathF),
			treeRec(modeFile, "blob", oidA, 1, "g")),
		sel("a symlink in both is never cloned", indexRec("H", "120000", "0", "l"),
			treeRec("120000", "blob", oidA, 1, "l")),
		sel("a gitlink in both is never cloned", indexRec("H", "160000", "0", "m"),
			treeRec("160000", "commit", oidA, -1, "m")),
		sel("the blob size comes from the target", indexRec("H", modeFile, "0", pathF),
			treeRec(modeFile, "blob", oidA, 1234567, pathF), "f:1234567"),
		sel("a path with a tab and a newline", indexRec("H", modeFile, "0", "a\tb\nc"),
			treeRec(modeFile, "blob", oidA, 3, "a\tb\nc"), "a\tb\nc:3"),
	}
}

func TestSelectFiles(t *testing.T) {
	t.Parallel()

	for _, tcase := range selectCases() {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			files, err := selectFiles([]byte(tcase.index), []byte(tcase.tree), false)
			if err != nil {
				t.Fatal(err)
			}

			if got := describeFiles(files); !slices.Equal(got, tcase.want) {
				t.Errorf("selectFiles = %q, want %q", got, tcase.want)
			}
		})
	}
}

func TestSelectFilesSortsByPath(t *testing.T) {
	t.Parallel()

	var index, tree strings.Builder

	for _, path := range []string{"z", pathPlus, "a-c", "a", "m/n/o"} {
		index.WriteString(indexRec("H", modeFile, "0", path))
		tree.WriteString(treeRec(modeFile, "blob", oidA, 1, path))
	}

	files, err := selectFiles([]byte(index.String()), []byte(tree.String()), false)
	if err != nil {
		t.Fatal(err)
	}

	if got, want := describeFiles(files), []string{"a:1", "a-c:1", "a/b:1", "m/n/o:1", "z:1"}; !slices.Equal(got, want) {
		t.Errorf("order = %q, want %q", got, want)
	}
}

// collisionCase has files that are clean in the source and in the commit, and
// others that only the commit has, and says which of the first stay under
// core.ignoreCase.
type collisionCase struct {
	name  string
	files []string
	// others are paths of the commit that seeding never clones, such as symlinks.
	others []string
	// want are the files that stay, which are all of files without core.ignoreCase.
	want []string
}

func collisionCases() []collisionCase {
	return []collisionCase{
		{
			name: "two files", files: []string{"A.txt", "a.txt", pathPlain}, others: nil,
			want: []string{pathPlain},
		},
		{
			name: "directories of equal files", files: []string{"Dir/x", pathDirX, pathPlain}, others: nil,
			want: []string{pathPlain},
		},
		{
			name: "a file in a directory that another spells differently", files: []string{"Dir/x", pathDirY, pathPlain},
			others: nil, want: []string{pathPlain},
		},
		{
			name: "a file and a directory", files: []string{"Foo", "foo/bar", pathPlain}, others: nil,
			want: []string{pathPlain},
		},
		{
			name: "directories that differ below the top", files: []string{"A/b/c", "a/B/d", "ok/z"}, others: nil,
			want: []string{"ok/z"},
		},
		{
			name: "a file and a symlink", files: []string{"Name", pathPlain}, others: []string{"NAME"},
			want: []string{pathPlain},
		},
		{
			name: "one spelling of every name", files: []string{pathDirX, pathDirY, "Other/z"}, others: nil,
			want: []string{"Other/z", pathDirX, pathDirY},
		},
	}
}

func TestSelectFilesCaseCollisions(t *testing.T) {
	t.Parallel()

	for _, tcase := range collisionCases() {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			var index, tree strings.Builder

			for _, path := range tcase.files {
				index.WriteString(indexRec("H", modeFile, "0", path))
				tree.WriteString(treeRec(modeFile, "blob", oidA, 1, path))
			}

			for _, path := range tcase.others {
				tree.WriteString(treeRec("120000", "blob", oidB, 1, path))
			}

			for _, ignoreCase := range []bool{false, true} {
				want := slices.Sorted(slices.Values(tcase.files))
				if ignoreCase {
					want = tcase.want
				}

				files, err := selectFiles([]byte(index.String()), []byte(tree.String()), ignoreCase)
				if err != nil {
					t.Fatal(err)
				}

				paths := make([]string, 0, len(files))
				for _, file := range files {
					paths = append(paths, file.path)
				}

				if !slices.Equal(paths, want) {
					t.Errorf("ignoreCase=%v: selectFiles = %q, want %q", ignoreCase, paths, want)
				}
			}
		})
	}
}

func TestSelectFilesMalformed(t *testing.T) {
	t.Parallel()

	goodIndex := indexRec("H", modeFile, "0", pathF)
	goodTree := treeRec(modeFile, "blob", oidA, 1, pathF)

	for _, tcase := range []struct {
		name  string
		index string
		tree  string
	}{
		{name: "index record without a tab", index: "H 100644 " + oidA + " 0 f\x00", tree: goodTree},
		{name: "index record without a stage", index: "H 100644 " + oidA + "\tf\x00", tree: goodTree},
		{name: "index record without a tag", index: "100644 " + oidA + " 0\tf\x00", tree: goodTree},
		{name: "tree record without a tab", index: goodIndex, tree: "100644 blob " + oidA + " 1 f\x00"},
		{name: "tree record without a size", index: goodIndex, tree: "100644 blob " + oidA + "\tf\x00"},
		{name: "tree record with a size that isn't a number", index: goodIndex, tree: "100644 blob " + oidA + " big\tf\x00"},
	} {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			_, err := selectFiles([]byte(tcase.index), []byte(tcase.tree), false)
			if !errors.Is(err, errMalformed) {
				t.Errorf("selectFiles error = %v, want errMalformed", err)
			}
		})
	}
}

// attrCase is the value that "git check-attr" prints for one attribute, and
// whether seeding must leave the file to git.
type attrCase struct {
	attr  string
	value string
	want  bool
}

func attrCases() []attrCase {
	return []attrCase{
		{attr: attrFilter, value: attrUnspecified, want: false},
		{attr: attrFilter, value: attrUnset, want: false},
		{attr: attrFilter, value: "lfs", want: true},
		{attr: attrFilter, value: valueSet, want: true},
		{attr: attrIdent, value: attrUnspecified, want: false},
		{attr: attrIdent, value: attrUnset, want: false},
		{attr: attrIdent, value: valueSet, want: true},
		{attr: attrEncoding, value: attrUnspecified, want: false},
		{attr: attrEncoding, value: attrUnset, want: false},
		{attr: attrEncoding, value: "UTF-16", want: true},
		{attr: attrCRLF, value: attrUnspecified, want: false},
		{attr: attrCRLF, value: attrUnset, want: false},
		{attr: attrCRLF, value: valueSet, want: true},
		{attr: attrCRLF, value: "input", want: true},
		{attr: attrEOL, value: attrUnspecified, want: false},
		{attr: attrEOL, value: valueLF, want: false},
		{attr: attrEOL, value: valueCRLF, want: true},
		{attr: attrEOL, value: attrUnset, want: true},
		{attr: attrEOL, value: valueSet, want: true},
	}
}

func TestConvertedPaths(t *testing.T) {
	t.Parallel()

	for _, tcase := range attrCases() {
		t.Run(tcase.attr+"="+tcase.value, func(t *testing.T) {
			t.Parallel()

			got, err := convertedPaths([]byte("p\x00" + tcase.attr + "\x00" + tcase.value + "\x00"))
			if err != nil {
				t.Fatal(err)
			}

			if got["p"] != tcase.want {
				t.Errorf("convertedPaths(%s=%s)[p] = %v, want %v", tcase.attr, tcase.value, got["p"], tcase.want)
			}
		})
	}
}

func TestConvertedPathsRecorded(t *testing.T) {
	t.Parallel()

	// "git check-attr -z --stdin filter ident working-tree-encoding crlf eol"
	// (git 2.50.1) with these attributes: "*.txt eol=lf -crlf", "b.txt filter=lfs",
	// "c.txt ident working-tree-encoding=UTF-16" and "sub/* text=auto eol=crlf".
	attrs := func(path string, values ...string) string {
		var out strings.Builder

		for i, name := range conversionAttrs() {
			out.WriteString(path + "\x00" + name + "\x00" + values[i] + "\x00")
		}

		return out.String()
	}
	none, unset := attrUnspecified, attrUnset
	out := attrs("a.txt", none, none, none, unset, valueLF) +
		attrs("b.txt", "lfs", none, none, unset, valueLF) +
		attrs("c.txt", none, valueSet, "UTF-16", unset, valueLF) +
		attrs(pathRun, none, none, none, none, none) +
		attrs("sub/x y", none, none, none, none, valueCRLF)

	got, err := convertedPaths([]byte(out))
	if err != nil {
		t.Fatal(err)
	}

	wantConverted := map[string]bool{"a.txt": false, "b.txt": true, "c.txt": true, pathRun: false, "sub/x y": true}

	for path, want := range wantConverted {
		if got[path] != want {
			t.Errorf("converted[%q] = %v, want %v", path, got[path], want)
		}
	}
}

func TestConvertedPathsMalformed(t *testing.T) {
	t.Parallel()

	for _, out := range []string{"p\x00filter\x00", "p\x00filter\x00unspecified\x00ident\x00"} {
		_, err := convertedPaths([]byte(out))
		if !errors.Is(err, errMalformed) {
			t.Errorf("convertedPaths(%q) error = %v, want errMalformed", out, err)
		}
	}
}

func TestLFOutput(t *testing.T) {
	t.Parallel()

	for _, tcase := range []struct {
		autocrlf bool
		eol      string
		want     bool
	}{
		{autocrlf: false, eol: "", want: true},
		{autocrlf: true, eol: "", want: false},
		{autocrlf: false, eol: valueCRLF, want: false},
		{autocrlf: false, eol: "CRLF", want: false},
		{autocrlf: false, eol: "Crlf", want: false},
		{autocrlf: false, eol: valueLF, want: true},
		{autocrlf: false, eol: "native", want: true},
		{autocrlf: false, eol: "garbage", want: true},
		{autocrlf: true, eol: valueLF, want: false},
	} {
		t.Run(fmt.Sprintf("autocrlf=%v eol=%q", tcase.autocrlf, tcase.eol), func(t *testing.T) {
			t.Parallel()

			if got := lfOutput(tcase.autocrlf, tcase.eol); got != tcase.want {
				t.Errorf("lfOutput = %v, want %v", got, tcase.want)
			}
		})
	}
}

func TestSeedFilePerm(t *testing.T) {
	t.Parallel()

	if got := (seedFile{path: pathF, size: 0, exec: false}).perm(); got != 0o666 {
		t.Errorf("perm of a plain file = %o, want 666", got)
	}

	if got := (seedFile{path: pathF, size: 0, exec: true}).perm(); got != 0o777 {
		t.Errorf("perm of an executable = %o, want 777", got)
	}
}

func TestGroupByDir(t *testing.T) {
	t.Parallel()

	files := []seedFile{
		{path: "z.txt", size: 1, exec: false},
		{path: "a/b/c", size: 2, exec: false},
		{path: pathAX, size: 3, exec: false},
		{path: "a/b/d", size: 4, exec: false},
	}
	batches := groupByDir(files)
	got := make([]string, 0, len(batches))

	for _, work := range batches {
		names := make([]string, 0, len(work.files))
		for _, file := range work.files {
			names = append(names, file.path)
		}

		got = append(got, work.dir+": "+strings.Join(names, ","))
	}

	want := []string{".: z.txt", "a: " + pathAX, "a/b: a/b/c,a/b/d"}
	if !slices.Equal(got, want) {
		t.Errorf("groupByDir = %q, want %q", got, want)
	}
}

func TestSeedWarning(t *testing.T) {
	t.Parallel()

	got := seedWarning(fmt.Errorf("git ls-files: exit status 128: fatal: a\n  b: %w", errMalformed))
	want := "warning: copy-on-write seeding stopped; git writes the remaining files: " +
		"git ls-files: exit status 128: fatal: a b: " + errMalformed.Error()

	if got != want {
		t.Errorf("seedWarning = %q, want %q", got, want)
	}
}
