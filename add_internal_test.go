//go:build !windows

package main

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// parseCase is one command line for parseAdd. args, rebuild and paths are
// space-separated words.
type parseCase struct {
	name    string
	args    string
	ok      bool
	rebuild string
	paths   string
}

// accepted is a command line that takes the copy-on-write path.
func accepted(name, args, rebuild, paths string) parseCase {
	return parseCase{name: name, args: args, ok: true, rebuild: rebuild, paths: paths}
}

// passedThrough is a command line that "git worktree add" must handle.
func passedThrough(name, args string) parseCase {
	return parseCase{name: name, args: args, ok: false, rebuild: "", paths: ""}
}

func acceptedCases() []parseCase {
	return []parseCase{
		accepted("path only", "../w", "", "../w"),
		accepted("path and commit-ish", "../w main", "", "../w main"),
		accepted("options between positionals", "../w -b x main", "-b x", "../w main"),
		accepted("-b separate", "-b feat ../w", "-b feat", "../w"),
		accepted("-b attached", "-bfoo ../w", "-b foo", "../w"),
		accepted("-b takes a dash value", "-b -x ../w", "-b -x", "../w"),
		accepted("-B", "-B feat ../w", "-B feat", "../w"),
		accepted("-b and -B", "-b a -B b ../w", "-b a -B b", "../w"),
		accepted("-ff", "-ff ../w", "--force --force", "../w"),
		accepted("-f -f --force", "-f -f --force ../w", "--force --force --force", "../w"),
		accepted("--no-force resets the count", "-ff --no-force -f ../w", "--force", "../w"),
		accepted("-qq", "-qq ../w", "--quiet --quiet", "../w"),
		accepted("--no-quiet resets the count", "-q --no-quiet ../w", "", "../w"),
		accepted("cluster -fq", "-fq ../w", "--force --quiet", "../w"),
		accepted("--detach", "--detach ../w", "--detach", "../w"),
		accepted("-d", "-d ../w", "--detach", "../w"),
		accepted("--detach --no-detach", "--detach --no-detach ../w", "", "../w"),
		accepted("--no-detach --detach", "--no-detach --detach ../w", "--detach", "../w"),
		accepted("double dash ends options", "-b x -- ../w main", "-b x", "../w main"),
		accepted("option-looking path after double dash", "-- -x", "", "-x"),
		accepted("-h as a path after double dash", "-- -h", "", "-h"),
		accepted("dash is a positional", "../w -", "", "../w -"),
		accepted("--orphan --no-orphan", "--orphan --no-orphan ../w", "", "../w"),
		accepted("--no-checkout --checkout", "--no-checkout --checkout ../w", "", "../w"),
		accepted("--lock", "--lock ../w", "--lock", "../w"),
		accepted("--lock with a reason", "--lock --reason x ../w", "--lock --reason x", "../w"),
		accepted("--reason before --lock", "--reason=x --lock ../w", "--lock --reason x", "../w"),
		accepted("--no-reason clears the reason", "--lock --reason x --no-reason ../w", "--lock", "../w"),
		accepted("--no-lock", "--lock --no-lock ../w", "", "../w"),
		accepted("--track", "--track -b x ../w origin/x", "-b x --track", "../w origin/x"),
		accepted("--no-track", "--no-track ../w", "--no-track", "../w"),
		accepted("last track form wins", "--no-track --track ../w", "--track", "../w"),
		accepted("--guess-remote", "--guess-remote ../w", "--guess-remote", "../w"),
		accepted("last guess-remote form wins", "--guess-remote --no-guess-remote ../w", "--no-guess-remote", "../w"),
		accepted("--relative-paths", "--relative-paths ../w", "--relative-paths", "../w"),
		accepted("--no-relative-paths", "--no-relative-paths ../w", "--no-relative-paths", "../w"),
		accepted("options keep a stable order", "--relative-paths -d --lock -q -f ../w",
			"--force --quiet --detach --lock --relative-paths", "../w"),
	}
}

func passedThroughCases() []parseCase {
	return []parseCase{
		passedThrough("no positional", "-b x"),
		passedThrough("three positional", "a b c"),
		passedThrough("-b equals names the branch =foo", "-b=foo ../w"),
		passedThrough("-b equals in a cluster", "-qb=foo ../w"),
		passedThrough("go test cluster, which pflag drops", "-test.x ../w"),
		passedThrough("go test cluster after a flag", "-qtest.x ../w"),
		passedThrough("--force with a value", "--force=2 ../w"),
		passedThrough("--detach with a value", "--detach=true ../w"),
		passedThrough("-d with a value", "-d=true ../w"),
		passedThrough("--lock with a value", "--lock=yes ../w"),
		passedThrough("--no-reason with a value", "--lock --no-reason=x ../w"),
		passedThrough("--track with a mode", "--track=direct ../w"),
		passedThrough("abbreviation", "--det ../w"),
		passedThrough("unknown option", "--frobnicate ../w"),
		passedThrough("unknown short option", "-x ../w"),
		passedThrough("--end-of-options", "--end-of-options ../w"),
		passedThrough("--orphan", "--orphan ../w"),
		passedThrough("--no-checkout", "--no-checkout ../w"),
		passedThrough("--checkout --no-checkout", "--checkout --no-checkout ../w"),
		passedThrough("-h", "-h"),
		passedThrough("--help", "--help ../w"),
		passedThrough("-h in a cluster", "-fh ../w"),
		passedThrough("--reason without --lock", "--reason x ../w"),
		passedThrough("--reason after --no-lock", "--lock --no-lock --reason x ../w"),
	}
}

func TestParseAdd(t *testing.T) {
	t.Parallel()

	for _, tcase := range slices.Concat(acceptedCases(), passedThroughCases()) {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			opts, ok := parseAdd(strings.Fields(tcase.args))
			if ok != tcase.ok {
				t.Fatalf("parseAdd(%q) ok = %v, want %v", tcase.args, ok, tcase.ok)
			}

			if !ok {
				return
			}

			if got := strings.Join(opts.rebuild(), " "); got != tcase.rebuild {
				t.Errorf("rebuild = %q, want %q", got, tcase.rebuild)
			}

			if got := strings.Join(opts.paths, " "); got != tcase.paths {
				t.Errorf("paths = %q, want %q", got, tcase.paths)
			}

			if want := !strings.Contains(tcase.rebuild, "--lock"); opts.ownsLock() != want {
				t.Errorf("ownsLock = %v, want %v", opts.ownsLock(), want)
			}
		})
	}
}

// TestParseAddKeepsEmptyReason covers what the space-separated table cannot:
// an empty --reason is a reason, and it differs from none.
func TestParseAddKeepsEmptyReason(t *testing.T) {
	t.Parallel()

	opts, ok := parseAdd([]string{"--lock", "--reason=", "../w"})
	if !ok {
		t.Fatal("parseAdd refused --lock --reason=")
	}

	if got, want := opts.rebuild(), []string{"--lock", "--reason", ""}; !slices.Equal(got, want) {
		t.Errorf("rebuild = %q, want %q", got, want)
	}
}

func TestAtLeast(t *testing.T) {
	t.Parallel()

	for _, tcase := range []struct {
		out  string
		want bool
	}{
		{out: "git version 2.50.1 (Apple Git-155)\n", want: true},
		{out: "git version 2.36.0\n", want: true},
		{out: "git version 2.35.9\n", want: false},
		{out: "git version 2.9.5\n", want: false},
		{out: "git version 3.0.0\n", want: true},
		{out: "git version 2.43.0.windows.1\n", want: true},
		{out: "git version 2.46.0-rc0\n", want: true},
		{out: "not git\n", want: false},
		{out: "", want: false},
	} {
		t.Run(tcase.out, func(t *testing.T) {
			t.Parallel()

			if got := atLeast(tcase.out, 2, 36); got != tcase.want {
				t.Errorf("atLeast(%q) = %v, want %v", tcase.out, got, tcase.want)
			}
		})
	}
}

// TestRemoveRegisteredWarnsWhenItCannotFindTheWorktree checks that a run that
// can't tell which worktree to remove says so, and removes nothing: the signal
// that triggered the cleanup then ends the run with no other message.
//
//nolint:paralleltest // It replaces os.Stderr, which the whole process shares.
func TestRemoveRegisteredWarnsWhenItCannotFindTheWorktree(t *testing.T) {
	runner, root := testRepo(t)

	removed := false

	var opts addOpts

	opts.paths = []string{filepath.Join(root, "missing")}
	opts.remove = func(git, string, bool) { removed = true }

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = reader.Close() }()

	stderr := os.Stderr
	os.Stderr = writer

	opts.removeRegistered(runner)

	os.Stderr = stderr

	err = writer.Close()
	if err != nil {
		t.Fatal(err)
	}

	got, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(string(got), "warning: could not remove the new worktree: ") {
		t.Errorf("stderr = %q, want the warning", got)
	}

	if removed {
		t.Error("removeRegistered removed a worktree it could not find")
	}
}
