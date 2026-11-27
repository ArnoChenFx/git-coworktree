package main_test

import (
	"os"
	"testing"
)

// passthroughSetup builds a repository with one commit, a linked worktree "w"
// and a registered worktree "gone" whose directory was deleted.
func passthroughSetup(t *testing.T, sbx *sandbox) {
	t.Helper()

	err := os.MkdirAll(sbx.path("repo"), 0o750)
	if err != nil {
		t.Fatal(err)
	}

	sbx.git(t, "init", "-q", "-b", "main")
	sbx.write(t, "repo/a.txt", "a\n")
	sbx.git(t, "add", "a.txt")
	sbx.git(t, "commit", "-q", "-m", "first")
	sbx.git(t, "worktree", "add", "-q", "-b", "wb", "../w")
	sbx.git(t, "worktree", "add", "-q", "-b", "gb", "../gone")

	err = os.RemoveAll(sbx.path("gone"))
	if err != nil {
		t.Fatal(err)
	}
}

func TestPassthrough(t *testing.T) {
	t.Parallel()

	for _, scen := range []scenario{
		newScenario("list", passthroughSetup, "list"),
		newScenario("list porcelain", passthroughSetup, "list", "--porcelain"),
		newScenario("list verbose", passthroughSetup, "list", "-v"),
		newScenario("prune", passthroughSetup, "prune", "-v"),
		newScenario("prune dry run", passthroughSetup, "prune", "-n", "-v"),
		newScenario("lock", passthroughSetup, "lock", "../w"),
		newScenario("lock with reason", passthroughSetup, "lock", "--reason", "because", "../w"),
		newScenario("unlock unlocked", passthroughSetup, "unlock", "../w"),
		newScenario("move", passthroughSetup, "move", "../w", "../moved"),
		newScenario("remove", passthroughSetup, "remove", "../w"),
		newScenario("repair", passthroughSetup, "repair"),
		newScenario("add", passthroughSetup, "add", "-q", "../added"),
		newScenario("add help", passthroughSetup, "add", "-h"),
		newScenario("include", passthroughSetup, "include", "../w"),
		newScenario("invalid subcommand", passthroughSetup, "frobnicate"),
		newScenario("no arguments", passthroughSetup),
	} {
		t.Run(scen.name, func(t *testing.T) {
			t.Parallel()
			compareScenario(t, scen)
		})
	}
}
