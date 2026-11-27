package main_test

import "testing"

func TestPassthrough(t *testing.T) {
	t.Parallel()

	for _, scen := range []scenario{
		newScenario("list", setupLinked, "list"),
		newScenario("list porcelain", setupLinked, "list", "--porcelain"),
		newScenario("list verbose", setupLinked, "list", "-v"),
		newScenario("prune", setupLinked, "prune", "-v"),
		newScenario("prune dry run", setupLinked, "prune", "-n", "-v"),
		newScenario("lock", setupLinked, "lock", "../w"),
		newScenario("lock with reason", setupLinked, "lock", "--reason", "because", "../w"),
		newScenario("unlock unlocked", setupLinked, "unlock", "../w"),
		newScenario("move", setupLinked, "move", "../w", "../moved"),
		newScenario("remove", setupLinked, "remove", "../w"),
		newScenario("repair", setupLinked, "repair"),
		newScenario("add help", setupLinked, "add", "-h"),
		newScenario("include", setupLinked, "include", "../w"),
		newScenario("invalid subcommand", setupLinked, "frobnicate"),
		newScenario("no arguments", setupLinked),
	} {
		t.Run(scen.name, func(t *testing.T) {
			t.Parallel()
			compareScenario(t, scen)
		})
	}
}
