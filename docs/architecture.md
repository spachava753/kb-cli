# Architecture

`kb` is a single Go binary that drives Git. It keeps no state of its own outside the wiki's Git directory, so any Git tool can still inspect or repair a wiki.

## Layout of the code

| Package | What it does |
| --- | --- |
| `cmd/kb` | Argument parsing, help text, the `kb guide` text, and output formatting. |
| `internal/config` | Loading and validating the user config and the wiki's `.kb.json`, and resolving trailers from the user config. |
| `internal/check` | Every content check (links, anchors, orphans, indexes, Markdown, naming, file safety, secrets), backlinks, area discovery, and commit validation. It reads files and runs `git ls-files`, but never changes anything. |
| `internal/repo` | The Git workflow: worktrees, the session file, finish, rebase and push, sync, watch, log, and init. |
| `internal/proc` | Running a command so that a timeout kills everything it started. |
| `internal/scaffold` | The starter files `kb init` writes. |

Markdown is parsed with [goldmark](https://github.com/yuin/goldmark) and its GitHub Flavored Markdown extension, so links, headings and tables are found the way GitHub renders them.

## Commands

| Command | Changes anything? | Summary |
| --- | --- | --- |
| `kb init [path]` | Creates a repo | Runs `git init`, writes `README.md`, `AGENTS.md`, `.gitattributes` and `.kb.json`, and makes the first commit. |
| `kb config` | No | Prints resolved settings and effective wiki rules. |
| `kb guide` | No | Prints the agent workflow with this machine's paths and this wiki's rules. |
| `kb begin <slug>` | Creates a worktree | Fetches upstream and creates a detached worktree for one edit. |
| `kb finish <worktree> ...` | Commits and pushes | Validates, commits, rebases, validates again, pushes, removes the worktree, syncs. |
| `kb finish --continue <worktree>` | Commits and pushes | Resumes after a conflict or a failed push or check. |
| `kb abort <worktree>` | Removes a worktree | Drops an edit. |
| `kb check [path]` | No | Runs every content check on a checkout or worktree. |
| `kb backlinks <path>` | No | Lists Markdown pages that link to a file or folder. |
| `kb areas [path]` | No | Lists root scopes and folder areas. |
| `kb sync` | Fast-forwards the checkout | Brings the main checkout up to date if it is strictly behind. |
| `kb watch` | Fast-forwards the checkout | Runs sync on an interval until stopped. |
| `kb log` | No | Prints the history as a work log. |

Exit codes: 0 for success, 1 when the command ran and failed (including check failures, and `kb backlinks` finding nothing), 2 for usage errors and invalid paths.

## Worktree lifecycle

```text
kb begin ──► edit files ──► kb finish ──► pushed, worktree removed, checkout synced
                │                │
                │                ├─► check failure: fix files, run kb finish again
                │                └─► conflict or post-rebase failure: fix, kb finish --continue
                └─► kb abort: worktree removed, nothing committed
```

### `kb begin`

1. Takes the sync lock and runs `git fetch <remote> <branch>` in the main checkout.
2. Creates a detached worktree at `<worktrees>/edit-<slug>-<6 hex chars>` from `<remote>/<branch>`. The slug is lowercased, reduced to `a-z`, `0-9` and `-`, and cut to 40 characters.
3. Writes a session file, `kb-session.json`, into the worktree's own Git directory (`.git/worktrees/<name>/`). It records the base commit and start time.
4. Prints the worktree path.

The session file is how `kb finish` and `kb abort` know a worktree is theirs to manage. They refuse the main checkout, worktrees of other repositories, and worktrees without a session file. Because the file sits inside Git's metadata, it is never committed and disappears with the worktree.

### `kb finish`

1. **Ownership and state.** Confirms the worktree belongs to the configured repository and has a session. Refuses to run while a rebase is in progress (that needs `--continue`), and refuses worktrees with commits that `kb finish` didn't make.
2. **Catch up.** Fetches upstream and, if the worktree has no commit yet and is strictly behind upstream, fast-forwards it with `git merge --ff-only`, keeping the uncommitted edits. The edit is then checked against the wiki and the `.kb.json` rules it will land on, not the snapshot from `kb begin`, so rule changes and other agents' pushes since then are taken into account before anything is committed. The fast-forward is skipped when any uncommitted path (staged, unstaged or untracked) is also changed upstream, because Git would otherwise silently undo a local deletion or rename of that file, or absorb an identical edit before the "already applied" check can see it; those edits go through the commit and rebase in step 8 instead. The target is recorded in the session before merging, and HEAD is read afterwards rather than trusting Git's exit code, so a crash, timeout or failing `post-merge` hook mid-way is reconciled on the next run instead of looking like a manual commit.
3. **File safety before staging.** Checks every tracked and untracked, non-ignored file for symlinks, special files, size, and secrets *before* `git add`, so a rejected file never enters `.git/objects`.
4. **Stage.** `git add -A`.
5. **Validate.** Checks the commit metadata (area, scope of the staged files, summary, body), resolves the trailers, and runs every content check on the whole wiki. All problems are reported together, followed by the worktree path and the command to run again; nothing has been committed yet and the worktree is kept. A subject that is too long is reported with how many characters the summary may have for that area.
6. **Record intent.** Marks the session as having a pending commit, with the area, summary, body, agent and the keys of the trailers it is writing, written atomically (temp file, fsync, rename).
7. **Commit.** `git commit` with the work-log message. If Git reports an error but the commit exists (for example a failing `post-commit` hook), the session already says so and `--continue` picks it up.
8. **Rebase, validate, push**, up to 5 times:
   1. Fetch upstream under the sync lock.
   2. `git rebase --reapply-cherry-picks <remote>/<branch>`. A conflict stops here with instructions; resolve, `git add`, then `kb finish --continue`.
   3. If the rebase dropped the commit because upstream already has the same change, remove the worktree, sync, and report "already applied upstream".
   4. Refuse to push more than one commit.
   5. Validate the exact outgoing commit again: subject format, the area against the files the commit actually changes, that it still has every trailer recorded in the session, and every content check on the rebased tree, using the rules in the committed `.kb.json`. This catches changes that are fine alone but broken together, such as a new link to a page another agent just deleted.
   6. `git push <remote> HEAD:refs/heads/<branch>`. If another push won the race (non-fast-forward), start over from the fetch.
9. **Clean up.** Remove the worktree and run `kb sync` on the main checkout. A sync that is skipped (for example because the checkout has local edits) is a warning, not a failure: the commit is already pushed.

### `kb finish --continue`

- **During a rebase:** checks that no conflicted files remain, validates the resolved tree and staged files while still inside the rebase (so a bad resolution can still be fixed), then runs `git rebase --continue` and goes to step 8.
- **After a failed check or push:** if the worktree has new edits, runs the file-safety check, stages them, validates the whole change against the commit's parent, and amends the commit. Then goes to step 8.
- **If the earlier `kb finish` stopped before creating the commit:** says to run `kb finish` with the original flags again.

### `kb abort`

Checks ownership the same way and runs `git worktree remove --force`.

## Checks

`kb check` and `kb finish` run the same checks. `kb finish` runs them on the worktree, and again on the rebased commit.

The files checked are those `git ls-files` reports as tracked or as untracked and not ignored, dotfiles included. A `.gitignore` entry is the way to keep local files out of the checks.

| Category | What it catches |
| --- | --- |
| `link` | Relative links to missing files or folders, broken `#heading` anchors (same page or another page, using GitHub's slug rules including `-1` suffixes for repeated headings), empty link targets, absolute paths (`/x.md`, `C:/x.md`), and links that leave the wiki. Links with a URL scheme (`https:`, `mailto:`) are not followed. A link to a folder counts as a link to its `README.md`. |
| `orphan` | Files no page links to. `README.md`, `AGENTS.md`, `CLAUDE.md`, `SKILL.md`, `.gitignore`, `.gitattributes`, `.kb.json` and folders in `index_exempt_dirs` are exempt. |
| `structure` | Top-level folders without a `README.md`, or whose `README.md` the root `README.md` doesn't link to. |
| `markdown` | Invalid UTF-8, CRLF line endings, a missing final newline, unclosed code fences, `#heading` without a space, `[text] (url)` with a space, table rows with the wrong number of columns, and Git conflict markers. Code blocks and inline code are skipped. |
| `naming` | Folder and file names that aren't lowercase with `_` or `-`, except names in `naming.uppercase_allowed` and folders in `naming.exempt_dirs`. |
| `file` | Symlinks and Windows junctions (including paths through a linked folder), special files, embedded Git repositories and submodules. Files are opened through [`os.OpenRoot`](https://pkg.go.dev/os#OpenRoot) so a check can never read outside the wiki. |
| `size` | Files over `max_file_bytes`. The size is checked before the file is read, and reads are capped. |
| `secret` | Private key blocks and common token formats: GitHub personal and fine-grained tokens, OpenAI project keys, Anthropic keys, AWS access key IDs, and Slack tokens. |

Commit checks:

| Category | Rule |
| --- | --- |
| `area` | The area is a root scope or an existing folder area (or a folder the change creates). Every changed path, including both sides of a rename, is inside the area or is an allowed ride-along file. Areas go at most two levels deep. |
| `commit` | There is something to commit. The summary is one line, starts with an uppercase letter or digit, has no trailing period, and `<area>: <summary>` fits in 72 characters. The body (`--why`) is at least 15 characters and doesn't just repeat the summary. `--agent` or `KB_AGENT` is set. Required trailers have values. |

## Commit and work-log format

```text
<area>: <Summary>

<why: what changed, why, follow-ups>

<Configured-Trailer>: <value>
Agent: <agent>
```

The subject's area prefix lets `kb log --area travel` find every `travel` and `travel/*` entry. The body is the `--why` text as given. Trailers come last, as one paragraph, so `git interpret-trailers` and other Git tools read them too.

`kb log` reads `<remote>/<branch>` (or `HEAD` if that ref doesn't exist), groups entries by commit date, and prints each subject with its short hash, any trailers that have a `log_format`, and the agent. It treats the last paragraph of a message as trailers only if every line in it looks like `Key: value`, so a body that starts with `Note:` is left alone. For commits that `kb` didn't make, it falls back to `Co-Authored-By` for the agent.

## Concurrency and locking

Several agents on one machine can run `kb begin` and `kb finish` at the same time, and several machines can push to the same remote.

- **One worktree per edit.** Agents never share a working tree, so they can't overwrite each other's files or staged changes.
- **Sync lock.** Fetches update the shared remote-tracking ref in the main repository, and Git fails if two processes update it at once. `kb` takes an exclusive lock (`flock`, or `LockFileEx` on Windows) on `kb-sync.lock` in the repository's common Git directory around every fetch, and around the fast-forward in `kb sync`. Waiting for the lock respects the command's timeout.
- **Push races.** The push is a plain fast-forward push. If someone else pushed first, `kb` fetches, rebases, validates again, and retries, up to 5 times.
- **Crash safety.** The session file is written atomically before the commit, so after a crash `kb finish` can tell whether the commit was made and resume with `--continue` without making a second one.

### `kb sync`

1. Compares the checkout's `HEAD` with `git ls-remote <remote> refs/heads/<branch>`. If they match, it's done, without taking the lock or fetching.
2. Takes the lock and fetches.
3. Checks the checkout is still on `<branch>` (someone may have switched branches during the fetch) and compares it with upstream.
4. Fast-forwards with `git merge --ff-only` only if the checkout is strictly behind. If it is ahead, has diverged, is on another branch or a detached `HEAD`, or has local edits that block the merge, it reports why and changes nothing.

### Timeouts

Each Git command has a 60 second timeout, `kb sync` has 25 seconds in total, and each `kb watch` tick has at most 25 seconds (less for short intervals). Git runs in its own process group (a job object on Windows), and on timeout the whole group is killed, so a hung SSH connection can't outlive `kb`. `GIT_TERMINAL_PROMPT=0`, `GCM_INTERACTIVE=never` and SSH `BatchMode` keep Git from waiting for a password.

### Line endings

The Markdown checks require LF, but Git for Windows sets `core.autocrlf=true` by default, which checks files out with CRLF. `kb` therefore runs Git in edit worktrees with `core.autocrlf=false` and `core.eol=lf`: files are checked out as they were committed, and what gets committed is byte for byte what was checked, unless the wiki's `.gitattributes` says otherwise. The fast-forward of the main checkout follows your own Git settings, because Git would treat files it had checked out with CRLF as locally modified under different ones.

## Platform support

`kb` runs on Linux, macOS and Windows, and CI tests all three. The parts that differ are the process-tree kill in `internal/proc` and the file lock and atomic rename in `internal/repo/platform_*.go`. On Windows it needs [Git for Windows](https://gitforwindows.org); the Git packaged by MSYS2 or Cygwin prints paths such as `/c/Users/you` that `kb` can't use. `kb` prints paths with forward slashes there too, so they can be pasted into Git Bash, PowerShell or `cmd`.
