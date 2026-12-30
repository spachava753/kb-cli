# kb

`kb` is a command-line tool for keeping a personal wiki of Markdown notes in Git when AI agents do most of the writing.

## The idea

An LLM-first wiki is a folder of plain Markdown notes that your agents read before they act and update after they learn something. You stop keeping a second brain by hand: you ask an agent to plan a trip, research a decision, or set up a machine, and it records what it found, what was decided, and why, in the right note.

That only works if many agents can write to the same wiki without making a mess. `kb` gives every edit the same path:

1. `kb begin` makes a temporary Git worktree from the latest upstream commit, so agents never edit the main checkout or each other's files.
2. The agent edits Markdown in that worktree.
3. `kb finish` checks the whole wiki (broken links and anchors, orphan pages, missing indexes, Markdown problems, naming, file size, committed secrets), checks that the change stays inside one area, commits it with a message that says what changed and why, rebases onto upstream, checks again, pushes, removes the worktree, and fast-forwards your checkout.

The Git history becomes a work log. `kb log` reads it back:

```text
## 2026-11-30
- travel/japan: Add Kyoto rail pass comparison (3f2c1ab [Claude Code])
  Compared the JR Pass with regional passes for the April itinerary; the
  Kansai pass is cheaper for our route. Follow-up: book seats once dates are set.
```

Notes stay plain Markdown with relative links, so they also read well on GitHub, in an editor, or in any Markdown viewer.

## Install

You need Git and Go 1.24 or newer. `kb` runs on Linux, macOS and Windows (with [Git for Windows](https://gitforwindows.org)).

```sh
go install github.com/spachava753/kb-cli/cmd/kb@latest
```

This puts a `kb` binary in `$(go env GOPATH)/bin` (usually `~/go/bin`), which should be on your `PATH`.

The commands on this page are written for a POSIX shell. On Windows, run them in Git Bash, or see [Windows](docs/configuration.md#windows) for PowerShell and line endings.

## Quick start

Create a wiki and give it an upstream. `kb` syncs through a Git remote, so use any empty repository you can push to: a private GitHub repository, or a bare repository on your own machine.

```sh
kb init ~/kb                                   # starter files, .kb.json, first commit
git init --bare ~/kb.git                       # or create an empty private repo on a Git host
git -C ~/kb remote add origin ~/kb.git
git -C ~/kb push -u origin main
```

`~/kb` is the default location. To keep the wiki elsewhere, set `KB_REPO` or add it to the [user config](docs/configuration.md#user-config).

Add the skill to your agents so they know to use `kb`. The skill is in [skills/kb/SKILL.md](skills/kb/SKILL.md):

```sh
# Any agent supported by the skills CLI (Claude Code, Codex, Cursor, Gemini CLI, ...)
npx skills add spachava753/kb-cli --skill kb -g

# Or copy it by hand
git clone https://github.com/spachava753/kb-cli
cp -R kb-cli/skills/kb ~/.claude/skills/    # Claude Code
cp -R kb-cli/skills/kb ~/.agents/skills/    # Codex and other agents that read ~/.agents/skills
```

If your agent doesn't support skills, paste the rules from the skill into its global instructions file (for example `AGENTS.md`).

Then try the loop yourself:

```sh
WT=$(kb begin first-note)
mkdir -p "$WT/recipes"
printf '# Recipes\n\n- [Bread](bread.md)\n' > "$WT/recipes/README.md"
printf '# Bread\n\nFlour, water, salt, time.\n' > "$WT/recipes/bread.md"
printf '# Wiki\n\n- [Recipes](recipes/README.md)\n' > "$WT/README.md"

kb finish "$WT" --area recipes \
  --summary "Add bread recipe" \
  --why "Started a recipes section with a basic loaf." \
  --agent "human"

kb log
```

If `kb finish` finds problems, it lists them and leaves the worktree in place. Fix the files and run the same command again. `kb abort "$WT"` throws an edit away.

Agents learn the full workflow from `kb guide`, which prints it with your paths and your wiki's rules filled in.

To keep the main checkout current while agents push from other worktrees or machines, run `kb watch` in the background. [docs/configuration.md](docs/configuration.md#keeping-the-checkout-fresh) has systemd, launchd and Windows Task Scheduler examples.

## Configuration

There are two kinds of settings.

**Machine settings** say where things are: the wiki checkout, the folder for temporary worktrees, the remote and the branch. Set them with flags (`--repo`, `--worktrees`, `--remote`, `--branch`), environment variables (`KB_REPO`, `KB_WORKTREES_DIR`, `KB_REMOTE`, `KB_BRANCH`), or `~/.config/kb/config.json`. The defaults are `~/kb`, `~/kb-worktrees`, `origin` and `main`. The user config can also add [commit trailers](docs/configuration.md#trailers) taken from environment variables or commands, for example to tag each commit with the agent session it came from.

**The wiki's rules** live in `.kb.json` at the wiki root, so every machine and agent uses the same ones. For example, a wiki that keeps a to-do list at the root and exempts a tooling folder from the index and naming checks:

```json
{
  "root_scopes": {
    "wiki": ["AGENTS.md", "README.md", ".gitignore", ".kb.json"],
    "tasks": ["tasks.md"]
  },
  "ride_along_files": ["README.md", "tasks.md"],
  "index_exempt_dirs": ["tools"],
  "naming": { "exempt_dirs": ["tools"] }
}
```

Run `kb config` to see the settings in effect. The [configuration reference](docs/configuration.md) covers every field.

## Documentation

- [Configuration](docs/configuration.md): settings, `.kb.json` fields, commit trailers, and running `kb watch` as a service.
- [Architecture](docs/architecture.md): commands, the worktree lifecycle, what `kb finish` does step by step, the checks, the commit and work-log format, and locking.

## License

[MIT](LICENSE)
