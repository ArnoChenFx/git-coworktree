//go:build !windows

package main_test

import (
	"slices"
	"testing"
)

// judgeCase is the states of two files, and how many problems and notes judging
// them gives.
type judgeCase struct {
	name     string
	states   []blockState
	want     bool
	problems int
	notes    int
}

func judgeCases() []judgeCase {
	shared, inline, separate, unknown := blocksShared, blocksInline, blocksSeparate, blocksUnknown

	return []judgeCase{
		{name: "both shared", states: []blockState{shared, shared}, want: true, problems: 0, notes: 0},
		{name: "one separate", states: []blockState{shared, separate}, want: true, problems: 1, notes: 0},
		{name: "inline and shared", states: []blockState{inline, shared}, want: true, problems: 0, notes: 1},
		{name: "only inline checks nothing", states: []blockState{inline, inline}, want: true, problems: 1, notes: 2},
		{name: "inline and separate", states: []blockState{inline, separate}, want: true, problems: 1, notes: 1},
		{name: "unknown says nothing", states: []blockState{unknown, unknown}, want: true, problems: 0, notes: 0},
		{name: "inline and unknown", states: []blockState{inline, unknown}, want: true, problems: 1, notes: 1},
		{name: "unshared and separate", states: []blockState{separate, separate}, want: false, problems: 0, notes: 0},
		{name: "unshared, only inline", states: []blockState{inline, inline}, want: false, problems: 0, notes: 3},
		{name: "unshared, inline and separate", states: []blockState{inline, separate}, want: false, problems: 0, notes: 1},
		{name: "unshared, inline and shared", states: []blockState{inline, shared}, want: false, problems: 1, notes: 1},
		{name: "unshared, inline and unknown", states: []blockState{inline, unknown}, want: false, problems: 0, notes: 2},
		{name: "unshared and unknown", states: []blockState{unknown, unknown}, want: false, problems: 0, notes: 0},
		{name: "unshared but shared", states: []blockState{separate, shared}, want: false, problems: 1, notes: 0},
	}
}

func TestJudgeSharing(t *testing.T) {
	t.Parallel()

	files := []string{"a", "b"}

	for _, tcase := range judgeCases() {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			problems, notes := judgeSharing(slices.Clone(files), tcase.states, tcase.want)
			if len(problems) != tcase.problems || len(notes) != tcase.notes {
				t.Errorf("judgeSharing = %d problems %q, %d notes %q; want %d and %d",
					len(problems), problems, len(notes), notes, tcase.problems, tcase.notes)
			}
		})
	}
}
