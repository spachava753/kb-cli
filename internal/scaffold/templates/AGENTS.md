# AGENTS.md

This repo is a wiki of plain Markdown notes, edited by people and by AI agents. Follow these conventions so it stays organized.

## Editing

- Never edit the main checkout directly. Every change goes through the `kb` CLI: `WT=$(kb begin <slug>)`, edit files in `"$WT"`, then `kb finish "$WT" --area <area> --summary "..." --why "..." --agent "<your name>"`. Run `kb guide` for the full workflow.
- One area per commit. An area is a top-level folder (`travel`), a subfolder (`travel/japan`), or a root scope listed by `kb areas`.
- The commit message is the work log: `--summary` says what changed, `--why` says why and any follow-ups. Read history with `kb log`.

## Structure

- Every top-level folder has a `README.md` that indexes its notes, and the root [README.md](README.md) links to every top-level folder.
- When you add, rename, move, or delete a note, update the `README.md` of its folder in the same change.
- File and folder names are lowercase with underscores or hyphens (`trip_planning.md`). `README.md`, `AGENTS.md`, `CLAUDE.md`, and `SKILL.md` stay uppercase.
- Use relative Markdown links: `[Title](../folder/note.md)`. Every note must be linked from at least one other page.
- A folder may have its own `AGENTS.md` with extra rules. Read every `AGENTS.md` from the root down to the folder you work in.

## What doesn't belong here

- Passwords, API keys, tokens, and full account numbers. Reference where they are stored instead.
- Large binaries (anything over the size limit in `.kb.json`, 1 MiB by default). Store them elsewhere and write down where.
