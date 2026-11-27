package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// git is the git binary that git-coworktree runs.
type git struct {
	bin string
}

// newGit resolves the git binary. $GIT_EXEC_PATH/git is the git that started
// this program as "git coworktree", so prefer it over whichever git PATH finds
// first.
func newGit(execPath string) (git, error) {
	if execPath != "" {
		bin := filepath.Join(execPath, "git")

		info, err := os.Stat(bin) //nolint:gosec // GIT_EXEC_PATH is set by the git that started this program.
		if err == nil && !info.IsDir() {
			return git{bin: bin}, nil
		}
	}

	bin, err := exec.LookPath("git")
	if err != nil {
		return git{}, fmt.Errorf("find git: %w", err)
	}

	return git{bin: bin}, nil
}
