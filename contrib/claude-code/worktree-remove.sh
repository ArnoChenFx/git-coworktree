#!/bin/sh
# Claude Code WorktreeRemove hook: remove a worktree without --force.
#
# Reads the hook JSON on stdin. Exit 0 means the worktree is gone, so a
# refusal exits non-zero and explains itself on stderr.

set -eu

exec 1>&2

die() {
	echo "worktree-remove: $*" >&2
	exit 1
}

command -v jq >/dev/null 2>&1 || die "jq is required"

path=$(jq -r '.worktree_path // empty') || die "stdin is not valid JSON"
[ -n "$path" ] || die "input has no worktree_path"

# Record the branch first: it's unknown once the worktree is gone. Run git from
# the main worktree, so the command doesn't run inside the one it removes.
branch=$(git -C "$path" symbolic-ref -q --short HEAD 2>/dev/null || true)
main=$(git -C "$path" worktree list --porcelain 2>/dev/null | sed -n '1s/^worktree //p' || true)

if ! err=$(git -C "${main:-.}" worktree remove "$path" 2>&1); then
	printf '%s\n' "$err"
	echo "worktree-remove: kept $path"
	echo "  If it has changes, commit, stash or remove them, or discard them with: git worktree remove --force $path"
	echo "  If it is locked, unlock it first: git worktree unlock $path"
	exit 1
fi

case $branch in
worktree-*)
	if ! err=$(git -C "${main:-.}" branch -d "$branch" 2>&1); then
		printf '%s\n' "$err"
		echo "worktree-remove: kept branch $branch; git branch -D $branch would delete it with its unmerged commits"
	fi
	;;
esac
