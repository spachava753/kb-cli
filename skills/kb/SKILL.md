---
name: kb
description: Read and update the user's Markdown wiki through the kb CLI, which isolates each edit in a temporary Git worktree, validates it, and commits it as a work-log entry. Use whenever reading, updating, checking links or backlinks in, or viewing the work log of the user's wiki (kb).
---

# Markdown wiki (`kb`)

The user keeps a wiki of Markdown notes in a Git repository, and every change goes through the `kb` CLI. This file is a short pointer: the CLI prints the full workflow with this machine's paths and this wiki's rules filled in, so it can't go stale.

## Start here

Before your first edit in a session, load the live workflow:

```sh
kb guide              # where the wiki lives, the edit loop, commit and area rules, recovery
kb areas              # valid commit areas for this wiki
kb help <command>     # flags and examples for any command
```

`kb config` shows where the wiki checkout is (`repo:`), if you need the path.

## Rules

- **Reading:** Read files directly from the main checkout shown by `kb guide`. You don't need `kb sync` before routine reads unless the user says the checkout isn't kept fresh.
- **Wiki instructions:** Before reading or writing in a folder, read the root `AGENTS.md` and every nested `AGENTS.md` down to that folder. When reading across an area, check its subfolders for `AGENTS.md` files too.
- **Editing:** Never edit the main checkout directly or leave wiki edits uncommitted. Make each change in a temporary worktree, one area per commit: `WT=$(kb begin <slug>)` (in PowerShell, `$WT = kb begin <slug>`), edit in `"$WT"`, then `kb finish "$WT" --area <area> --summary "..." --why "..." --agent "<your name>"`, or `kb abort "$WT"` to drop it.
- **Work log:** `--summary` says what changed and `--why` says why, plus any follow-ups. Use `kb log` to see what was done recently before starting related work.
- **Commit subject:** `<area>: <summary>` must be 72 characters or fewer, so the summary gets 70 minus the area's length, and the summary must start with a capital letter or digit.
- **Worktree path:** Don't `cd` into `"$WT"`; use paths under it. `kb finish` deletes it on success, which would leave your shell in a missing directory.
- **Failures:** If `kb finish` reports issues, `"$WT"` is kept: fix them there and run it again. If you lost the path, reuse the one `kb begin` printed or find it with `git -C <wiki checkout> worktree list` (the checkout is `repo:` in `kb config`). After a rebase conflict or a post-rebase failure, fix the files and run `kb finish --continue "$WT"`.
