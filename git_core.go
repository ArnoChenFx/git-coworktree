package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// exitError reports that a git subprocess exited unsuccessfully. main exits
// with the same status.
type exitError struct {
	args string
	code int
}

func (e *exitError) Error() string {
	return fmt.Sprintf("git %s: exit status %d", e.args, e.code)
}

// git runs one git binary in one place. The zero dir and nil env inherit this
// process's working directory and environment, which keeps "git -C", "git -c"
// and GIT_DIR semantics identical to native git for commands that target the
// user's repository.
type git struct {
	bin string
	dir string
	env []string
}

// newGit resolves the git binary. $GIT_EXEC_PATH/git is the git that started
// this program as "git coworktree", so prefer it over whichever git PATH finds
// first. On Windows that git is git.exe, which Git for Windows keeps in the
// same directory.
func newGit(execPath string) (git, error) {
	if execPath != "" {
		name := "git"
		if runtime.GOOS == "windows" {
			name = "git.exe"
		}

		bin := filepath.Join(execPath, name)

		info, err := os.Stat(bin) //nolint:gosec // GIT_EXEC_PATH is set by the git that started this program.
		if err == nil && !info.IsDir() {
			return git{bin: bin, dir: "", env: nil}, nil
		}
	}

	bin, err := exec.LookPath("git")
	if err != nil {
		return git{}, fmt.Errorf("find git: %w", err)
	}

	return git{bin: bin, dir: "", env: nil}, nil
}
