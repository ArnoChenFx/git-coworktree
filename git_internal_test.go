package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestNewGit(t *testing.T) {
	t.Parallel()

	pathGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}

	withGit := t.TempDir()

	err = os.WriteFile(filepath.Join(withGit, "git"), []byte("#!/bin/sh\n"), 0o755) //nolint:gosec // executable stand-in
	if err != nil {
		t.Fatal(err)
	}

	for _, tcase := range []struct {
		name     string
		execPath string
		want     string
	}{
		{name: "exec path holds git", execPath: withGit, want: filepath.Join(withGit, "git")},
		{name: "exec path has no git", execPath: t.TempDir(), want: pathGit},
		{name: "exec path unset", execPath: "", want: pathGit},
	} {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			got, err := newGit(tcase.execPath)
			if err != nil {
				t.Fatal(err)
			}

			if got.bin != tcase.want {
				t.Errorf("bin = %q, want %q", got.bin, tcase.want)
			}
		})
	}
}
