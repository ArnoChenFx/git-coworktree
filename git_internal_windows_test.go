package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestNewGitFindsGitExe checks that newGit finds the git.exe that Git for Windows
// keeps in GIT_EXEC_PATH.
func TestNewGitFindsGitExe(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	want := filepath.Join(dir, "git.exe")

	err := os.WriteFile(want, nil, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	got, err := newGit(dir)
	if err != nil || got.bin != want {
		t.Errorf("newGit(%q) = %q, %v; want %q", dir, got.bin, err, want)
	}
}
