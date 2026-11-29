//go:build !windows

package main_test

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// ranGit reports whether cmds has a command that starts with the words of cmd.
func ranGit(cmds []string, cmd string) bool {
	return slices.ContainsFunc(cmds, func(c string) bool { return c == cmd || strings.HasPrefix(c, cmd+" ") })
}

// readsIndexWithGit is the beginning of the arguments of the check that has git read
// the index that the patch wrote.
const readsIndexWithGit = "ls-files -s --debug"

// traceEnv makes every git process of a run write trace2 events to the sandbox's
// trace file.
func traceEnv(sbx *sandbox) []string {
	return []string{"GIT_TRACE2_EVENT=" + sbx.path("trace2.json")}
}

// tracedCommands returns the arguments of every git process that the sandbox's
// trace file records, from the subcommand on.
func tracedCommands(t *testing.T, sbx *sandbox) []string {
	t.Helper()

	data, err := os.ReadFile(sbx.path("trace2.json"))
	if err != nil {
		t.Fatal(err)
	}

	var cmds []string

	for line := range bytes.Lines(data) {
		var event struct {
			Event string   `json:"event"`
			Argv  []string `json:"argv"`
		}

		err = json.Unmarshal(line, &event)
		if err != nil {
			t.Fatalf("trace line %q: %v", line, err)
		}

		if event.Event == "start" && len(event.Argv) > 1 {
			cmds = append(cmds, strings.Join(event.Argv[1:], " "))
		}
	}

	return cmds
}

// TestAddRecordsClonesTheWayTheSetupAllows runs "git coworktree add" through the
// built binary, and reads the git commands that it ran: the clones are recorded by
// patching the index that read-tree wrote, with a check by git after it, or, where
// the patch gives way, by git's refresh, which then is the child that trace2 shows.
func TestAddRecordsClonesTheWayTheSetupAllows(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		setup func(*testing.T, *sandbox)
		pre   []string
		// refresh says that the refresh child must run, and no check by git.
		refresh bool
	}{
		{"default", setupBasic, nil, false},
		{"index.version=4", withConfig(setupBasic, "index.version", "4"), nil, false},
		{"index.skipHash", withConfig(setupBasic, "index.skipHash", "true"), nil, false},
		{"feature.manyFiles", withConfig(setupBasic, "feature.manyFiles", "true"), nil, false},
		{"core.untrackedCache", withConfig(setupBasic, "core.untrackedCache", "true"), nil, false},
		{"core.splitIndex", withConfig(setupBasic, "core.splitIndex", "true"), nil, false},
		{"core.checkStat=minimal", withConfig(setupBasic, "core.checkStat", "minimal"), nil, false},
		{"core.trustctime=false", withConfig(setupBasic, "core.trustctime", "false"), nil, false},
		{"fsmonitor hook", withFsmonitorHook(setupBasic), nil, false},
		{"SHA-256 repository", setupSHA256, nil, false},
		{"post-index-change hook", withIndexHook(setupBasic), nil, false},
		{"post-index-change hook defined in the configuration", withConfigHook(setupBasic), nil, false},
		{"kill switch from -c", setupBasic, []string{"-c", "coworktree.patchIndex=false"}, true},
		{"kill switch from the repository's config", withConfig(setupBasic, "coworktree.patchIndex", "false"), nil, true},
		{"core.ignoreStat", withIgnoreStat(setupBasic), nil, false},
		{
			"core.ignoreStat with the kill switch", withIgnoreStat(setupBasic),
			[]string{"-c", "coworktree.patchIndex=false"}, true,
		},
		{"-c turns the patch back on", withConfig(setupBasic, "coworktree.patchIndex", "false"),
			[]string{"-c", "coworktree.patchIndex=true"}, false},
	}

	for _, tcase := range cases {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			scen := addScenario(tcase.name, tcase.setup, "../w").withPre(tcase.pre...).withEnv(traceEnv)
			sbx := newSandbox(t, "A")

			scen.setup(t, sbx)

			if !canClone(t, sbx.root) {
				t.Skipf("%s can't clone files, so nothing is recorded", sbx.root)
			}

			got := scen.run(t, sbx, "coworktree")
			if got.code != 0 {
				t.Fatalf("add failed: %+v", got)
			}

			cmds := tracedCommands(t, sbx)
			refreshed := ranGit(cmds, "update-index")

			if refreshed != tcase.refresh || ranGit(cmds, readsIndexWithGit) == tcase.refresh {
				t.Errorf("git ran %q: refresh = %v, want %v (and the check by git exactly when it isn't)",
					cmds, refreshed, tcase.refresh)
			}
		})
	}
}

// TestAddKillSwitchChangesNothingButTheRefresh adds the same worktree with and
// without coworktree.patchIndex, and requires the same files, index and status:
// the setting only chooses who records the clones.
func TestAddKillSwitchChangesNothingButTheRefresh(t *testing.T) {
	t.Parallel()

	scen := addScenario("kill switch", setupDirs, "../w").withEnv(traceEnv).
		sharing(bigFile, "pure/a.txt", "pure/sub/deep/c.txt", "a.txt")
	patched, refreshed := newSandbox(t, "A"), newSandbox(t, "B")

	scen.setup(t, patched)
	scen.setup(t, refreshed)

	if !canClone(t, patched.root) {
		t.Skipf("%s can't clone files", patched.root)
	}

	for _, run := range []struct {
		sbx *sandbox
		scn scenario
	}{{patched, scen}, {refreshed, scen.withPre("-c", "coworktree.patchIndex=false")}} {
		if got := run.scn.run(t, run.sbx, "coworktree"); got.code != 0 {
			t.Fatalf("add failed: %+v", got)
		}
	}

	if cmds := tracedCommands(t, patched); ranGit(cmds, "update-index") {
		t.Errorf("the patched run ran the refresh: %q", cmds)
	}

	if cmds := tracedCommands(t, refreshed); !ranGit(cmds, "update-index") {
		t.Errorf("the run with the kill switch skipped the refresh: %q", cmds)
	}

	compareStates(t, scen,
		capture(t, patched, scen, func(s string) string { return s }),
		capture(t, refreshed, scen, refreshed.rewriteTo(patched)), true)

	assertBlocks(t, scen, patched)
	assertBlocks(t, scen, refreshed)
}
