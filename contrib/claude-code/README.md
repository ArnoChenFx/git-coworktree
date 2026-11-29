# Claude Code adapter

Three POSIX `sh` scripts that map Claude Code's worktree hooks onto
`git coworktree add` and `git worktree remove`, so worktrees that Claude Code
creates share disk blocks with the repo. The binary knows nothing about Claude
Code; everything agent-specific is here. The scripts aren't supported on
Windows: Claude Code's built-in worktrees apply `.worktreeinclude` there, and
`git coworktree` doesn't.

- `worktree-create.sh` is the `WorktreeCreate` hook.
- `worktree-remove.sh` is the `WorktreeRemove` hook.
- `worktree-cleanup.sh` is a manual script for worktrees that Claude Code
  leaves behind.

## Install

1. Put `git-coworktree` on `PATH`, so that `git coworktree` works, and install
   `jq`.
2. Copy the `hooks` block of `settings.example.json` into
   `.claude/settings.json` (shared) or `.claude/settings.local.json`, and
   replace `/ABSOLUTE/PATH/TO/git-coworktree` with the path of this checkout.
   The scripts must stay executable.
3. Start a new Claude Code session.

With a `WorktreeCreate` hook set, Claude Code doesn't process
`.worktreeinclude`. `git coworktree` applies it instead.

### Install with an agent

Paste this into Claude Code to set up the hooks:

```text
Set up git-coworktree's Claude Code hooks, so that the worktrees you create
share disk blocks with the repository:
https://github.com/dwisiswant0/git-coworktree/tree/base/contrib/claude-code

1. Stop if this isn't Claude Code, or if this machine runs Windows.
2. Check that `git coworktree list` works and that `jq` is installed. If
   either is missing, tell me and stop.
3. Clone https://github.com/dwisiswant0/git-coworktree to
   ~/.local/share/git-coworktree, at its latest release tag, or at the
   default branch if there's no release yet. If the clone exists, update it
   the same way.
4. Ask me which settings file to use: .claude/settings.local.json (only me,
   this repository), .claude/settings.json (everyone using this repository)
   or ~/.claude/settings.json (me, every repository).
5. Merge the "hooks" block of contrib/claude-code/settings.example.json into
   that file, with /ABSOLUTE/PATH/TO/git-coworktree replaced by the clone's
   absolute path. Keep every other setting and hook already there.
6. Tell me to start a new session, and that Claude Code then leaves
   .worktreeinclude to git coworktree.
```

## What the hooks do

`worktree-create.sh` creates `<repo>/.claude/worktrees/<name>` on the branch
`worktree-<name>`, the same defaults as the built-in. A name that's already a
worktree is reopened. The last line of stdout is the absolute path, and
everything else goes to stderr. Any failure exits non-zero with the reason on
stderr.

I find `<repo>` with `git rev-parse --show-toplevel`, from
`$CLAUDE_PROJECT_DIR` and then from the hook's `cwd`. A session that starts
inside a linked worktree therefore nests new worktrees under that worktree.

`worktree-remove.sh` runs `git worktree remove` without `--force`. Ignored
files, such as an included `node_modules/`, don't block it; modified and
untracked files and a lock do. A refusal exits non-zero and says on stderr how
to force it, so Claude Code reports the removal as failed. When the branch is
named `worktree-*`, the script then runs `git branch -d`. If git refuses
because the branch is unmerged, the branch stays, stderr says how to delete
it, and the script exits 0, because the worktree is gone.

## Settings

I read `worktree.*` from these files. The highest scope that sets a key wins.

1. Managed: `/Library/Application Support/ClaudeCode/managed-settings.json` on
   macOS, `/etc/claude-code/managed-settings.json` on Linux. Set
   `COWORKTREE_MANAGED_SETTINGS` to read another file. I don't read
   `managed-settings.d/`.
2. Local: `<repo>/.claude/settings.local.json`.
3. Project: `<repo>/.claude/settings.json`.
4. User: `$CLAUDE_CONFIG_DIR/settings.json`, or `~/.claude/settings.json`.

A file that isn't a JSON object is skipped with a warning.

| Key | What I do |
| --- | --- |
| `worktree.baseRef` | `"head"` starts from the local `HEAD`. `"fresh"`, the default, starts from the cached `refs/remotes/origin/HEAD`, and from `HEAD` when that ref is missing or dangling. I never fetch. |
| `worktree.symlinkDirectories` | After creation, each directory that exists in the repo becomes a symlink to it in the worktree. I skip it, with a notice, when the destination exists, for example because `.worktreeinclude` placed it, and when its parent directory is missing. I never create parents. |
| `worktree.sparsePaths` | The worktree is checked out in cone mode with these directories, with plain git and no copy-on-write. `git coworktree include` then applies `.worktreeinclude`, which skips entries outside the cone, and the `post-checkout` hook runs last. If the checkout fails, I remove the worktree and its new branch. |
| `worktree.location`, `worktree.bgIsolation` | Not honored. |

For the two arrays, the highest scope's array replaces the lower ones. Claude
Code's own merge of them across scopes is unverified.

Entries in the two arrays must be relative paths inside the repo. I ignore
absolute paths and paths with `.` or `..` segments, with a warning.

## Clean up subagent worktrees

Claude Code keeps the worktrees of subagents and doesn't run `WorktreeRemove`
for them. `worktree-cleanup.sh` removes them:

```sh
cd /path/to/repo
/path/to/git-coworktree/contrib/claude-code/worktree-cleanup.sh
```

It lists the registered worktrees under `<repo>/.claude/worktrees/` and passes
each to `worktree-remove.sh`, so it never uses `--force`. It leaves worktrees
with changes and locked worktrees alone, and prints one line for each worktree:
`removed`, `removed` with the branch kept, or `kept` with the reason. It exits
non-zero if it kept any.

Don't run it while a Claude Code session works in one of these worktrees. A
clean worktree in use is removed.

## Limits

- `"fresh"` doesn't fetch. The built-in can fetch for up to 5 seconds when the
  repo is stale, so a stale `origin/HEAD` gives an older base. Git sets the new
  branch to track `origin/<default>` when it starts from that ref.
- Sparse worktrees get no copy-on-write.
- Subagent worktrees stay until you run `worktree-cleanup.sh`: Claude Code
  2.1.332 didn't call `WorktreeRemove` for one (see below).
- A branch kept by `worktree-remove.sh` blocks `git coworktree add -b` with the
  same name, because `worktree-<name>` already exists.
- `worktree.location` and `worktree.bgIsolation` aren't honored.
- Whether Claude Code merges the `worktree.*` arrays across scopes is
  unverified.
- The tests pin this adapter's side of Claude Code's hook contract, as
  documented on 2026-11-28. They can't notice a change in Claude Code.

## Verified against Claude Code

On 2026-11-28 I ran `claude -p` (Claude Code 2.1.332, model `sonnet`,
`--max-turns 6`) in a scratch repo with both hooks installed. The prompt started
a subagent with `isolation: "worktree"`.

- Claude Code called `WorktreeCreate` once, with `name` set to
  `agent-a11ff47905f31d128`, and didn't call `WorktreeRemove`.
- The worktree stayed at `.claude/worktrees/agent-a11ff47905f31d128` on the
  branch `worktree-agent-a11ff47905f31d128`.
- `.worktreeinclude` placed the ignored `.env` in it. Otherwise `git status` was
  clean.
- `worktree-cleanup.sh` printed `removed <path>` and exited 0. The worktree and
  its branch were gone.
