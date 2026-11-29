//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Recorded from "git worktree list --porcelain -z" (git 2.50.1), with the
// repository root rewritten to /p. The main worktree is first. "gone" was
// deleted without "git worktree remove", so git marks it prunable; w3 is locked
// with a reason.
const (
	recordedLinked = "worktree /p/r\x00HEAD f0dbf743863050aa47ad0674942ecf29ac0b19b7\x00branch refs/heads/main\x00\x00" +
		"worktree /p/gone\x00HEAD f0dbf743863050aa47ad0674942ecf29ac0b19b7\x00branch refs/heads/b4\x00" +
		"prunable gitdir file points to non-existent location\x00\x00" +
		"worktree /p/w1\x00HEAD 7a50143e3a394448e03ba7688b43cddc553dc714\x00branch refs/heads/b1\x00\x00" +
		"worktree /p/w2\x00HEAD f0dbf743863050aa47ad0674942ecf29ac0b19b7\x00detached\x00\x00" +
		"worktree /p/w3\x00HEAD f0dbf743863050aa47ad0674942ecf29ac0b19b7\x00branch refs/heads/b3\x00locked why not\x00\x00"
	// A bare repository lists itself without a HEAD.
	recordedBare = "worktree /p/bare.git\x00bare\x00\x00" +
		"worktree /p/bw\x00HEAD f0dbf743863050aa47ad0674942ecf29ac0b19b7\x00branch refs/heads/bw2\x00\x00"
)

const (
	headNew   = "f0dbf743863050aa47ad0674942ecf29ac0b19b7"
	headOlder = "7a50143e3a394448e03ba7688b43cddc553dc714"
)

func TestParseWorktrees(t *testing.T) {
	t.Parallel()

	for _, tcase := range []struct {
		name string
		out  string
		want []worktree
	}{
		{name: "empty", out: "", want: nil},
		{name: "linked worktrees", out: recordedLinked, want: []worktree{
			{path: "/p/r", head: headNew, bare: false, prunable: false},
			{path: "/p/gone", head: headNew, bare: false, prunable: true},
			{path: "/p/w1", head: headOlder, bare: false, prunable: false},
			{path: "/p/w2", head: headNew, bare: false, prunable: false},
			{path: "/p/w3", head: headNew, bare: false, prunable: false},
		}},
		{name: "bare repository", out: recordedBare, want: []worktree{
			{path: "/p/bare.git", head: "", bare: true, prunable: false},
			{path: "/p/bw", head: headNew, bare: false, prunable: false},
		}},
		{name: "path with a newline", out: "worktree /p/a\nb\x00HEAD " + headNew + "\x00\x00", want: []worktree{
			{path: "/p/a\nb", head: headNew, bare: false, prunable: false},
		}},
	} {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			got := parseWorktrees([]byte(tcase.out))
			if !slices.Equal(got, tcase.want) {
				t.Errorf("parseWorktrees = %+v, want %+v", got, tcase.want)
			}
		})
	}
}

func TestFindCreatedResolvesSymlinks(t *testing.T) {
	t.Parallel()

	root := t.TempDir()

	err := os.MkdirAll(filepath.Join(root, "real", "w"), 0o750)
	if err != nil {
		t.Fatal(err)
	}

	err = os.Symlink("real", filepath.Join(root, "link"))
	if err != nil {
		t.Fatal(err)
	}

	list := []worktree{
		{path: filepath.Join(root, "real", "main"), head: "", bare: false, prunable: false},
		{path: filepath.Join(root, "real", "w"), head: "", bare: false, prunable: false},
	}

	got, err := findCreated(list, filepath.Join(root, "link", "w"))
	if err != nil {
		t.Fatal(err)
	}

	if got.path != list[1].path {
		t.Errorf("findCreated = %q, want %q", got.path, list[1].path)
	}

	_, err = findCreated(list, filepath.Join(root, "real"))
	if err == nil {
		t.Error("findCreated matched a directory that is not a worktree")
	}
}
