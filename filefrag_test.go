//go:build !windows

package main_test

import (
	"slices"
	"strings"
	"testing"
)

// hasSharedExtent reports whether the output of "filefrag -v" marks an extent
// as shared.
func hasSharedExtent(out string) bool {
	return hasExtentFlag(out, "shared")
}

// hasInlineExtent reports whether the output of "filefrag -v" marks an extent as
// inline: btrfs keeps the data of a small file in its metadata, where an extent
// can't be shared.
func hasInlineExtent(out string) bool {
	return hasExtentFlag(out, "inline")
}

// hasExtentFlag reports whether the output of "filefrag -v" has flag in the flags
// column of an extent row. Only that column counts: the path of the file is in the
// output too, and may contain the word.
func hasExtentFlag(out, flag string) bool {
	for line := range strings.Lines(out) {
		fields := strings.Fields(line)
		if len(fields) < 2 || !strings.HasSuffix(fields[0], ":") || !isExtentIndex(fields[0]) {
			continue
		}

		// The flags are the last column, if the row has one: every other column
		// ends in a colon or in two dots and a number.
		flags := fields[len(fields)-1]
		if !strings.HasSuffix(flags, ":") && slices.Contains(strings.Split(flags, ","), flag) {
			return true
		}
	}

	return false
}

// isExtentIndex reports whether field is the "ext" column of an extent row,
// such as "0:" or "12:".
func isExtentIndex(field string) bool {
	digits := strings.TrimSuffix(field, ":")

	return digits != "" && strings.Trim(digits, "0123456789") == ""
}

// filefragOutput is "filefrag -v" for one file, with the extent line that the
// flags column ends.
func filefragOutput(path, flags string) string {
	return "Filesystem type is: 58465342\n" +
		"File size of " + path + " is 5 (1 block of 4096 bytes)\n" +
		" ext:     logical_offset:        physical_offset: length:   expected: flags:\n" +
		"   0:        0..       0:     123456..    123456:      1:             " + flags + "\n" +
		path + ": 1 extent found\n"
}

func TestHasSharedExtent(t *testing.T) {
	t.Parallel()

	for _, tcase := range []struct {
		name string
		out  string
		want bool
	}{
		{name: "shared extent", out: filefragOutput("/mnt/a", "last,shared,eof"), want: true},
		{name: "only shared", out: filefragOutput("/mnt/a", "shared"), want: true},
		{name: "unshared extent", out: filefragOutput("/mnt/a", "last,eof"), want: false},
		{name: "shared in the path", out: filefragOutput("/mnt/shared/file", "last,eof"), want: false},
		{name: "shared in the file name", out: filefragOutput("/mnt/shared-extents.txt", "last,eof"), want: false},
		{name: "shared in the path and the flags", out: filefragOutput("/mnt/shared/file", "shared,last"), want: true},
		{name: "no output", out: "", want: false},
		{name: "an inline extent is not shared", out: filefragOutput("/mnt/a", "last,not_aligned,inline,eof"), want: false},
	} {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			if got := hasSharedExtent(tcase.out); got != tcase.want {
				t.Errorf("hasSharedExtent = %v, want %v", got, tcase.want)
			}
		})
	}
}

func TestHasInlineExtent(t *testing.T) {
	t.Parallel()

	for _, tcase := range []struct {
		name string
		out  string
		want bool
	}{
		{name: "inline extent", out: filefragOutput("/mnt/a", "last,not_aligned,inline,eof"), want: true},
		{name: "a regular extent", out: filefragOutput("/mnt/a", "last,eof"), want: false},
		{name: "a shared extent", out: filefragOutput("/mnt/a", "last,shared,eof"), want: false},
		{name: "inline in the path", out: filefragOutput("/mnt/inline/file", "last,eof"), want: false},
		{name: "no output", out: "", want: false},
	} {
		t.Run(tcase.name, func(t *testing.T) {
			t.Parallel()

			if got := hasInlineExtent(tcase.out); got != tcase.want {
				t.Errorf("hasInlineExtent = %v, want %v", got, tcase.want)
			}
		})
	}
}
