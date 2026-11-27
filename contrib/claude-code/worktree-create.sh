#!/bin/sh
# Claude Code WorktreeCreate hook: create a worktree with git coworktree.
#
# Reads the hook JSON on stdin. The last stdout line is the worktree path;
# everything else goes to stderr, because Claude Code reads the path from
# stdout. See README.md for the settings this script honors.

set -eu

# Keep the real stdout on fd 3 for the path, and send every command's stdout
# to stderr.
exec 3>&1 1>&2

die() {
	echo "worktree-create: $*" >&2
	exit 1
}

# safe_rel reports whether $1 is a repo-root-relative path that stays inside
# the repo.
safe_rel() {
	case $1 in
	/*) return 1 ;;
	esac
	case "/$1/" in
	*/./* | */../* | *//*) return 1 ;;
	esac
}

command -v jq >/dev/null 2>&1 || die "jq is required"

input=$(cat)
name=$(printf '%s' "$input" | jq -r '.name // empty') || die "stdin is not valid JSON"
cwd=$(printf '%s' "$input" | jq -r '.cwd // empty')

[ -n "$name" ] || die "input has no name"
safe_rel "$name" || die "invalid worktree name: $name"
git check-ref-format "refs/heads/worktree-$name" || die "name can't be part of a branch name: $name"

# Claude Code rejects a worktree path that contains . or .. segments or goes
# through a symlink, so use the canonical root.
root=
for dir in "${CLAUDE_PROJECT_DIR:-}" "$cwd"; do
	[ -n "$dir" ] || continue
	top=$(git -C "$dir" rev-parse --show-toplevel 2>/dev/null) || continue
	root=$(cd "$top" && pwd -P) && break
done
[ -n "$root" ] || die "no git work tree found from CLAUDE_PROJECT_DIR or cwd"

branch=worktree-$name
path=$root/.claude/worktrees/$name

# Reopen an existing worktree of this name, as the built-in does.
if [ -d "$path" ] && git -C "$root" worktree list --porcelain -z | tr '\0' '\n' | grep -Fxq "worktree $path"; then
	printf '%s\n' "$path" >&3
	exit 0
fi

mkdir -p "$root/.claude/worktrees"
[ "$(cd "$root/.claude/worktrees" && pwd -P)" = "$root/.claude/worktrees" ] ||
	die "$root/.claude/worktrees goes through a symlink"

# Settings, highest precedence first. The first file that sets a key wins.
if [ -n "${COWORKTREE_MANAGED_SETTINGS:-}" ]; then
	managed=$COWORKTREE_MANAGED_SETTINGS
elif [ "$(uname -s)" = Darwin ]; then
	managed="/Library/Application Support/ClaudeCode/managed-settings.json"
else
	managed=/etc/claude-code/managed-settings.json
fi

set --
for file in "$managed" "$root/.claude/settings.local.json" "$root/.claude/settings.json" "${CLAUDE_CONFIG_DIR:-${HOME:?HOME is not set}/.claude}/settings.json"; do
	[ -f "$file" ] || continue
	if jq -e 'type == "object"' "$file" >/dev/null 2>&1; then
		set -- "$@" "$file"
	else
		echo "warning: ignoring $file: not a readable JSON object" >&2
	fi
done

# /dev/null keeps jq from reading stdin when no settings file exists.
settings=$(jq -n -c '
	[inputs] as $docs
	| def pick($key): first($docs[] | try .worktree[$key] catch empty | select(. != null)) // null;
	{
		baseRef: pick("baseRef"),
		symlinkDirectories: pick("symlinkDirectories"),
		sparsePaths: pick("sparsePaths")
	}
' /dev/null "$@")

# list_paths prints the usable entries of the worktree.$1 array, one per line.
list_paths() {
	printf '%s' "$settings" | jq -r --arg key "$1" '.[$key] | arrays | .[] | strings' |
		while IFS= read -r entry; do
			entry=${entry%/}
			if safe_rel "$entry"; then
				printf '%s\n' "$entry"
			else
				echo "warning: ignoring worktree.$1 entry '$entry': not a path inside the repo" >&2
			fi
		done
}

baseref=$(printf '%s' "$settings" | jq -r '.baseRef | strings')
case $baseref in
head | fresh | '') ;;
*) echo "warning: unknown worktree.baseRef '$baseref'; using \"fresh\"" >&2 ;;
esac

# Never fetch: "fresh" uses the cached origin/HEAD, or HEAD without one.
base=HEAD
if [ "$baseref" != head ]; then
	remote_head=$(git -C "$root" symbolic-ref -q refs/remotes/origin/HEAD || true)
	if [ -n "$remote_head" ] && git -C "$root" rev-parse -q --verify "$remote_head^{commit}" >/dev/null; then
		base=$remote_head
	fi
fi

symlink_dirs=$(list_paths symlinkDirectories)
sparse_paths=$(list_paths sparsePaths)

set --
while IFS= read -r entry; do
	[ -n "$entry" ] || continue
	set -- "$@" "$entry"
done <<EOF
$sparse_paths
EOF

if [ $# -eq 0 ]; then
	git -C "$root" coworktree add -b "$branch" -- "$path" "$base" || die "git coworktree add failed"
else
	# Sparse checkouts get no copy-on-write, so check out with plain git, then
	# run the same steps as add: checkout, includes, hook.
	git -C "$root" coworktree add --no-checkout -b "$branch" -- "$path" "$base" || die "git coworktree add failed"

	if ! git -C "$path" sparse-checkout set --cone -- "$@" ||
		! git -C "$path" reset --hard --no-recurse-submodules -q; then
		git -C "$root" worktree remove --force "$path" || true
		git -C "$root" branch -D "$branch" || true
		die "sparse checkout failed; removed $path and branch $branch"
	fi

	git -C "$root" coworktree include "$path" || echo "warning: .worktreeinclude was not applied" >&2

	oid=$(git -C "$path" rev-parse HEAD)
	case $(git -C "$path" rev-parse --show-object-format) in
	sha256) null=$(printf '%064d' 0) ;;
	*) null=$(printf '%040d' 0) ;;
	esac

	# A relative core.hooksPath, such as husky's .husky/_, names a different
	# directory in the new worktree, usually a missing one, where the hook would
	# silently not run. Point git at the repo's hooks directory instead.
	hooks=$(git -C "$root" rev-parse --path-format=absolute --git-path hooks)
	if [ "$hooks" = "$(git -C "$path" rev-parse --path-format=absolute --git-path hooks)" ]; then
		set --
	else
		set -- -c "core.hooksPath=$hooks"
	fi
	git -C "$path" "$@" hook run --ignore-missing post-checkout -- "$null" "$oid" 1 || die "post-checkout hook failed"
fi

# Link directories after any include placed its files, and never overwrite.
while IFS= read -r entry; do
	[ -n "$entry" ] || continue
	[ -e "$root/$entry" ] || continue
	if [ -e "$path/$entry" ] || [ -L "$path/$entry" ]; then
		echo "notice: symlinkDirectories: skipped $entry: destination exists"
		continue
	fi
	# A missing parent isn't created, so the link can't land in a directory
	# that the checkout or an include left out. A symlinked parent could lead
	# out of the worktree.
	parent=$path/$(dirname -- "$entry")
	if [ -d "$parent" ] && real=$(cd "$parent" && pwd -P) && case $real in "$path" | "$path"/*) true ;; *) false ;; esac; then
		ln -s "$root/$entry" "$path/$entry"
	else
		echo "notice: symlinkDirectories: skipped $entry: parent directory is missing or outside the worktree"
	fi
done <<EOF
$symlink_dirs
EOF

printf '%s\n' "$path" >&3
