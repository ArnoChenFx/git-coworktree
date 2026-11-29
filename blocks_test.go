//go:build !windows

package main_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// assertBlocks checks what scen says about cloning, in the sandbox that
// git-coworktree ran in: the source is the repository, and the new worktree is
// the scenario's target. Without it, a suite would pass with seeding silently
// off, because a worktree that git wrote and one that was cloned look the same.
//
// It does nothing for a scenario that says nothing, and it skips, saying so in
// the log, where the file system can't clone: both outcomes look the same there.
func assertBlocks(t *testing.T, scen scenario, box *sandbox) {
	t.Helper()

	if len(scen.shared) == 0 && len(scen.unshared) == 0 && !scen.noSharing {
		return
	}

	if !canClone(t, box.root) {
		t.Logf("not checking block sharing: %s can't clone files", box.root)

		return
	}

	source, target := box.path(scen.repo), box.path(scen.target)

	assertSharing(t, source, target, scen.shared, true)
	assertSharing(t, source, target, scen.unshared, false)

	if scen.noSharing {
		assertNothingShared(t, box, source, target, scen.target)
	}
}

// blockState is what a comparison of a file of the new worktree with the source's
// found out.
type blockState int

const (
	// blocksUnknown: the platform can't tell, or filefrag isn't installed.
	blocksUnknown blockState = iota
	// blocksInline: the new file's data is in the file system's metadata, which
	// shares nothing. btrfs does that for a small file.
	blocksInline
	// blocksSeparate: the new file has blocks of its own.
	blocksSeparate
	// blocksShared: the new file shares its blocks with the source's.
	blocksShared
)

// assertSharing checks that each file of files is cloned (want), or is not.
func assertSharing(t *testing.T, source, target string, files []string, want bool) {
	t.Helper()

	states := make([]blockState, 0, len(files))
	for _, rel := range files {
		states = append(states, sharing(t, source, target, rel))
	}

	problems, notes := judgeSharing(files, states, want)

	for _, note := range notes {
		t.Log(note)
	}

	for _, problem := range problems {
		t.Error(problem)
	}
}

// judgeSharing says what is wrong with the states that files were found in, if
// want is that they are cloned, or not. It also returns what is worth a log line.
//
// An inline file can't be cloned, so a comparison of it shows nothing either way:
// it is not shared because it can't be, not because seeding left it to git. It
// counts as not checkable, and is logged. If that leaves nothing checked, the
// assertion would pass without having looked at a file. For want that is a
// problem: the scenario has to name a file that is big enough. For not want it
// is only logged, because on btrfs every small file is unobservable that way.
func judgeSharing(files []string, states []blockState, want bool) ([]string, []string) {
	var problems, notes []string

	checked, inline := 0, 0

	for i, rel := range files {
		verdict := judgeFile(rel, states[i], want)

		checked += verdict.checked
		inline += verdict.inline

		problems = append(problems, verdict.problems...)
		notes = append(notes, verdict.notes...)
	}

	if checked == 0 && inline > 0 {
		if want {
			problems = append(problems, fmt.Sprintf(
				"every file named for sharing is inline (%q), so nothing was checked; name a larger one", files))
		} else {
			notes = append(notes, fmt.Sprintf(
				"nothing could be checked: every file named as not cloned is inline (%q)", files))
		}
	}

	return problems, notes
}

// verdict is what judgeFile says about one file.
type verdict struct {
	checked  int
	inline   int
	problems []string
	notes    []string
}

// judgeFile judges one file, as judgeSharing explains.
func judgeFile(rel string, state blockState, want bool) verdict {
	var out verdict

	switch {
	case state == blocksUnknown:
	case state == blocksInline:
		out.inline = 1
		out.notes = []string{"not checking block sharing of " + rel + ": its data is inline"}
	case state == blocksSeparate && want:
		out.checked = 1
		out.problems = []string{rel + " doesn't share blocks with the source's, so it wasn't cloned"}
	case state == blocksShared && !want:
		out.checked = 1
		out.problems = []string{rel + " shares blocks with the source's, so it was cloned"}
	default:
		out.checked = 1
	}

	return out
}

// assertNothingShared checks every tracked file of the new worktree.
func assertNothingShared(t *testing.T, box *sandbox, source, target, dir string) {
	t.Helper()

	for rel := range strings.SplitSeq(strings.TrimSuffix(box.git(t, dir, "ls-files", "-z"), "\x00"), "\x00") {
		if !isRegularFile(filepath.Join(source, rel)) || !isRegularFile(filepath.Join(target, rel)) {
			continue
		}

		if sharing(t, source, target, rel) == blocksShared {
			t.Errorf("%s shares blocks with the source's, so it was cloned", rel)
		}
	}
}

// sharing compares the file rel of the new worktree with the source's.
func sharing(t *testing.T, source, target, rel string) blockState {
	t.Helper()

	src, dst := filepath.Join(source, rel), filepath.Join(target, rel)

	info, err := os.Lstat(dst)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		t.Fatalf("%s is no regular file with content in the new worktree (%v)", rel, err)
	}

	if !isRegularFile(src) {
		return blocksSeparate
	}

	if isInline(t, dst) {
		return blocksInline
	}

	shared, checked := sharesBlocks(t, src, dst)

	switch {
	case !checked:
		t.Logf("not checking block sharing of %s: this platform can't tell", rel)

		return blocksUnknown
	case shared:
		return blocksShared
	default:
		return blocksSeparate
	}
}

func isRegularFile(path string) bool {
	info, err := os.Lstat(path)

	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}
