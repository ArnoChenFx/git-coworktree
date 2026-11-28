# git-coworktree

`git coworktree` is `git worktree` with copy-on-write checkouts. Its `add` makes the new worktree share data blocks with an existing one, so another worktree of a large repository costs a fraction of the repository's size on disk. Every other subcommand is `git worktree` itself.

It trades time for disk: `add` is slower than `git worktree add`. The numbers are under [The trade](#the-trade).

## Install

```sh
go install go.dw1.io/git-coworktree@latest
```

Git runs any `git-<name>` program on `PATH` as `git <name>`, so `$(go env GOPATH)/bin` must be on `PATH`.

Copy-on-write needs git 2.36 or later, and macOS (APFS) or a Linux filesystem with reflink support, such as btrfs or XFS. Elsewhere, `add` runs plain `git worktree add`.

## Usage

Use it as you'd use `git worktree`:

```sh
git coworktree add -b feature ../feature
git coworktree list
git coworktree remove ../feature
```

`add` takes the options of `git worktree add` and prints the same output.

## `.worktreeinclude` and `include`

A checkout leaves out ignored files such as `.env` or `node_modules/`. If the source worktree has a `.worktreeinclude` file at its root, `add` also places the ignored files it lists in the new worktree. It does so before the `post-checkout` hook runs, so a hook such as `npm ci` can use them. The file uses `.gitignore` syntax. An entry is placed only if it's both listed and ignored, so tracked files are never duplicated.

```gitignore
.env
node_modules/
config/local.json
```

- Nothing is overwritten. An entry whose destination already exists is skipped, with one `notice:` line naming it.
- An entry is also skipped when the new worktree lacks a directory above it that either worktree's index tracks, such as a directory outside a sparse checkout's cone.
- Entries that hold other worktrees are left out.
- Each entry is cloned where the filesystem can clone, and copied where it can't, with one `notice:` line that says how many entries and bytes were copied. Without copy-on-write, a large `node_modules/` costs its full size. An entry keeps its permissions, modification times and extended attributes. A copy keeps extended attributes only where the volume stores them natively, such as APFS and HFS+. On FAT, exFAT and SMB volumes it leaves them out, rather than have macOS store them in `._*` files. On Linux, only `user.*` attributes are kept. An attribute that the destination volume can't hold, because it's too large or the volume is full, is left out.
- An entry appears under its real name only once it's complete, so an interrupted run leaves no partial entry.
- A failure prints one `warning:` line and keeps the new worktree.

`add` applies `.worktreeinclude` only when it doesn't pass through to git.

`git coworktree include <path>` applies the source's `.worktreeinclude` to a worktree that already exists, such as one made by plain `git worktree add`. It's the one subcommand that `git worktree` doesn't have. A second run places only the entries that are still missing, which also finishes an interrupted one.

## Coding agents

The binary knows nothing about any agent. [`contrib/`](contrib/) has thin adapter scripts that map an agent's worktree hooks onto `git coworktree`.

### `AGENTS.md`

To have agents use it, add this to the repository's `AGENTS.md`:

```markdown
## Worktrees

- Create worktrees with `git coworktree add` instead of `git worktree add`.
  It takes the same options and prints the same output, and where the
  filesystem supports it, the new worktree shares disk blocks with this one.
- `git coworktree add` also places the ignored files that `.worktreeinclude`
  lists, such as `.env`, in the new worktree. Don't copy them by hand.
- For a worktree made another way, run `git coworktree include <path>` to
  place them.
```

## How `add` saves disk

1. Git creates the worktree without checking it out, locked as `initializing` so that `git worktree prune` leaves it alone.
2. git-coworktree clones every tracked file that's unmodified in the source worktree into the new one. On APFS it clones a whole directory with one call when everything in it qualifies, and single files elsewhere. On Linux it clones single files.
3. `git update-index --really-refresh` hashes each clone and accepts only those that match the commit.
4. `git reset --hard`, the step `git worktree add` runs internally, writes whatever is missing or wrong.

The files, index, `ORIG_HEAD`, reflog and output all come from git. Cloning only decides how many files share blocks with the source. It never copies untracked files or uncommitted changes. If cloning hits an error, `add` prints one `warning:` line and git writes the remaining files.

The source is the worktree you run the command in. Outside a worktree, such as in a bare repository, it's a linked worktree at the same commit as the new one, or else the first one `git worktree list` shows.

A file is cloned only if checkout would write exactly its bytes and metadata. Git writes the files it converts on checkout: anything with a `filter` (including Git LFS), `ident`, `working-tree-encoding`, or CRLF line endings. It also writes symlinks, submodules, assume-unchanged and skip-worktree entries, and files whose mode, extended attributes or BSD flags differ from what git would create.

`add` runs plain `git worktree add` when:

- `--no-checkout` or `--orphan` is in effect, including the `--orphan` that git infers in a repository without commits;
- an option is abbreviated, such as `--det`, or isn't one that `git worktree add` 2.50 has;
- `GIT_INDEX_FILE` is set;
- git is older than 2.36.

It makes no clones when the filesystem can't clone, when the new worktree is on a different filesystem from the source, or when the new worktree uses sparse checkout. Git then checks out every file, as usual.

## The trade

I measured `git coworktree add` against `git worktree add` on an Apple M5 Pro, on APFS under macOS 26.7.3, with a warm page cache. Times are medians of 10 runs after a warmup. Disk is how much free space `df` reports gone after one `add`, over two runs. `du` counts a clone as a full copy, so it can't measure this.

| Repository (tracked files) | New worktree's commit | `git worktree add` | `git coworktree add` | Disk used |
|---|---|---|---|---|
| next.js (35,498) | The source's | 3.78 s | 7.92 s (2.1×) | 313 MiB → 22–37 MiB |
| next.js | `HEAD~200` | 3.51 s | 5.45 s (1.6×) | 298 MiB → 76–92 MiB |
| linux v6.12 (86,680) | The source's | 9.10 s | 16.66 s (1.8×) | 1,653 MiB → 38–39 MiB |
| rust (64,963) | The source's | 5.31 s | 7.75 s (1.5×) | 459 MiB → 31–32 MiB |
| rust | `HEAD~200` | 5.00 s | 9.49 s (1.9×) | 447 MiB → 149–152 MiB |

`HEAD~200` follows first parents: it's 200 commits back on next.js, but 6,444 on rust, which merges. The laptop was in use during the runs, at a load average of 5 to 10, so single runs varied by up to 9.4 seconds, with standard deviations of 0.6 to 3.1 s, and the ratios are rough.

Most of the extra time is `git update-index --really-refresh`, which hashes every clone on one thread: about 3.8 s of a next.js `add`. The savings shrink as the new worktree's commit diverges from the source's, because only files that are the same in both get cloned. Whole-directory clones also need every file in a directory to match. They held 99.8% of the cloned files on rust at the source's commit, and 24% at `HEAD~200`.

On Linux, I measured the same way on XFS with `reflink=1`, on a GitHub Actions runner with 2 vCPUs, kernel 7.0 and git 2.56.1. The file system was on a loop-mounted image. Both disk runs gave the same figure.

| Repository (tracked files) | New worktree's commit | `git worktree add` | `git coworktree add` | Disk used |
|---|---|---|---|---|
| next.js (35,509) | The source's | 2.09 s | 5.35 s (2.6×) | 304 MiB → 34 MiB |
| next.js | `HEAD~200` | 1.96 s | 5.21 s (2.7×) | 304 MiB → 83 MiB |
| linux v6.12 (86,680) | The source's | 9.25 s | 11.76 s (1.3×) | 1,667 MiB → 63 MiB |

On XFS, `add` on next.js takes more than 2.5 times as long as native, for two reasons. In a profiled run, `git update-index --really-refresh` took as long as a whole native `add`. And Linux can't clone a whole directory, so the single-file clones took almost as long again. The linux tree's ratio is rough: native's runs ranged from 8.6 to 14.3 s.

## Differences from `git worktree add`

- `add` is slower; see [The trade](#the-trade).
- The `post-checkout` hook runs through `git hook run`. It sees `GIT_DIR`, set to the new worktree's admin directory, which native `add` unsets, and an empty `GIT_PREFIX` where native `add` passes the subdirectory you ran it from. When `core.hooksPath` is relative, `add` passes the hooks directory that git would use with `-c`, so the hook also sees it in `GIT_CONFIG_PARAMETERS`.
- Native `add` runs the `post-index-change` hook once. `add` runs it up to three times; I counted them with a logging hook on git 2.50.1. The runs come after `read-tree` puts the commit's entries in the index, after `update-index` records the clones, and after `reset --hard`, which is the one native `add` also makes. If `add` runs `read-tree` but clones no file, there's no `update-index`, so the hook runs twice. If it stops before `read-tree`, because no file of the source is one that the commit has unchanged or because it doesn't seed, such as under `core.autocrlf=true`, it runs once.
- Like native `add`, a `SIGINT`, `SIGHUP`, `SIGTERM`, `SIGQUIT` or `SIGPIPE` before the checkout finishes removes the new worktree. `add` removes only a worktree that its own `git worktree add` reported making, so a signal that arrives while git creates the worktree takes effect once git has finished. A second signal goes to that git and stops it, for example when a hook hangs; git's own cleanup then removes what it made, and `add` removes nothing. After `SIGQUIT` or `SIGPIPE`, `add` exits with status 128 plus the signal number instead of dying from the signal; a shell reports both the same way. On macOS, a `SIGPIPE` sent with `kill` while files are cloned doesn't stop `add`, because the Go runtime doesn't deliver it.
- A `SIGKILL` leaves a worktree locked as `initializing`, as it does for native `add`. If a source file was being edited while it was cloned, that worktree can hold the uncommitted content. A signal sent to the whole process group, such as Control+C in a terminal, or a second signal sent to `add`, can leave an empty one in a rare case: when it reaches git just after git made the worktree. `git worktree remove --force --force <path>` removes either.
- On APFS, two tracked names that differ only in Unicode normalization share one file, and the one left on disk can differ from native.
- On APFS, a clone keeps the source file's modification time, while a file that git writes gets the current time, so a new worktree can hold both.
- If a tracked file in the source gains an extended attribute during `add`, its clone can carry it.
- `include` isn't a `git worktree` subcommand. If git ever adds one, `git coworktree include` still runs this one.

## License

Apache 2.0.

Copyright (C) 2026 Dwi Siswanto.

See [LICENSE](/LICENSE).
