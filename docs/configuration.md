# Configuration

`kb` reads two kinds of settings:

- **Machine settings** say where the wiki checkout is, where temporary worktrees go, which remote and branch to sync with, and which extra trailers to add to commits. They come from flags, environment variables, or the user config file.
- **Wiki rules** say which commit areas exist, which files may ride along, which folders skip which checks, and the size limit. They live in `.kb.json` at the wiki root and are committed with the wiki.

`kb config` prints the resolved machine settings, which config files were found, the effective wiki rules as JSON, and any trailers.

## Machine settings

Each setting is taken from the first source that sets it:

1. Command-line flag
2. Environment variable
3. User config file
4. Default

| Setting | Flag | Environment variable | User config key | Default |
| --- | --- | --- | --- | --- |
| Wiki checkout | `--repo` | `KB_REPO` | `repo` | `~/kb` |
| Worktree folder | `--worktrees` | `KB_WORKTREES_DIR` | `worktrees_dir` | `<checkout>-worktrees`, next to the checkout (`~/kb-worktrees`) |
| Remote | `--remote` | `KB_REMOTE` | `remote` | `origin` |
| Branch | `--branch` | `KB_BRANCH` | `branch` | `main` |

Global flags go before the command: `kb --repo ~/notes log`.

Other environment variables:

- `KB_AGENT`: default for `kb finish --agent`.
- `KB_CONFIG`: path of the user config file, instead of the default location.
- `GIT_SSH_COMMAND`: passed through to Git. When it is unset, `kb` runs SSH with `BatchMode=yes` and a 10 second connect timeout so a remote that wants a password fails instead of hanging. (If `GIT_SSH` is set, `kb` leaves SSH alone. Note that `GIT_SSH_COMMAND` overrides Git's `core.sshCommand`, so if you rely on `core.sshCommand`—for example Windows OpenSSH or 1Password's SSH agent—set `GIT_SSH_COMMAND` instead.)
- `GCM_INTERACTIVE`: passed through to Git. When it is unset, `kb` sets it to `never`, so [Git Credential Manager](https://github.com/git-ecosystem/git-credential-manager) uses saved credentials but never opens a sign-in window. Sign in once with plain `git fetch` or `git push`.

### User config

The user config file is `$XDG_CONFIG_HOME/kb/config.json`, which is usually `~/.config/kb/config.json` (`%USERPROFILE%\.config\kb\config.json` on Windows). It is optional.

```json
{
  "repo": "~/notes",
  "worktrees_dir": "~/.cache/kb-worktrees",
  "remote": "origin",
  "branch": "main",
  "trailers": []
}
```

All keys are optional. A leading `~/` is expanded. `trailers` is described in [Trailers](#trailers).

Unknown keys are an error, so typos don't go unnoticed.

## Wiki rules: `.kb.json`

`.kb.json` sits at the wiki root. Every field is optional; a field you leave out keeps its default, and a field you set replaces the default entirely (lists and maps are not merged). A wiki without `.kb.json` uses all the defaults. `kb init` writes a `.kb.json` with every default spelled out.

`kb` reads `.kb.json` from the tree it is checking: `kb finish` uses the copy in the worktree, so a change to the rules is validated by the rules it introduces, and the change shows up in the work log like any other. A `.kb.json` that Git ignores is an error, because its rules would apply on one machine but never reach the committed wiki. The final check before pushing reads `.kb.json` from the commit itself.

The defaults:

```json
{
  "root_scopes": { "wiki": ["*"] },
  "ride_along_files": ["README.md"],
  "index_exempt_dirs": [],
  "naming": {
    "enabled": true,
    "uppercase_allowed": ["README.md", "AGENTS.md", "CLAUDE.md", "SKILL.md"],
    "exempt_dirs": []
  },
  "max_file_bytes": 1048576,
  "hints": {
    "large_file": "store large files outside the wiki and link to where they live",
    "secret": "store secrets in a password manager and reference them by name"
  }
}
```

### `root_scopes`

Every commit has one area, given with `kb finish --area`. Folder areas come from the wiki's folders: a top-level folder (`travel`) or one of its subfolders (`travel/japan`). Root scopes are areas for files at the wiki root, which belong to no folder.

`root_scopes` maps each scope name to glob patterns (Go [`path.Match`](https://pkg.go.dev/path#Match) syntax) of root-level files that scope may change. A commit under a root scope may change only matching root files, nothing in any folder.

The default has one scope, `wiki`, that covers every root file. A stricter wiki can split it up:

```json
"root_scopes": {
  "wiki": ["AGENTS.md", "CLAUDE.md", "README.md", ".gitignore", ".kb.json"],
  "tasks": ["tasks.md"],
  "reading_list": ["reading_list.md"]
}
```

With this setting, `kb finish --area tasks` may change only `tasks.md`, and root files that match no scope can only change as ride-along files.

Root scopes don't get ride-along files. A new root file must be linked from the root `README.md` in the same commit (the orphan check), so create root files before you narrow the scopes, or give the scope `README.md` as well.

Scope names are lowercase letters, digits, `_` and `-`. If a scope has the same name as a top-level folder, the scope wins and `kb areas` marks the folder as shadowed. Make sure some scope covers `.kb.json`, or nobody can change the rules through `kb`.

### `ride_along_files`

Root-level files (glob patterns) that any folder-area commit may also change. The default lets every commit update the root `README.md`, which indexes the top-level folders. Add files that many changes touch, such as a shared to-do list.

A sub-area commit (`travel/japan`) may also change its parent's `README.md` (`travel/README.md`).

### `index_exempt_dirs`

Top-level folders that skip two checks: the orphan check (every file must be linked from some page) and the rule that each top-level folder has a `README.md` linked from the root `README.md`. Use it for folders that aren't notes, such as `tools/` with scripts or `skills/` with agent skills.

### `naming`

- `enabled`: turn the naming check on or off. When on, every folder and file name must be lowercase letters, digits, `_`, `-` and (in file names) `.`.
- `uppercase_allowed`: file names that may keep uppercase letters anywhere in the wiki.
- `exempt_dirs`: top-level folders whose contents aren't name-checked, for example a `tools/` folder with Go or JavaScript code.

`.gitignore`, `.gitattributes` and `.kb.json` at the root are always exempt.

### `max_file_bytes`

The largest file the wiki accepts, in bytes, up to 1 GiB (files are read into memory to be checked). Files are checked before `kb finish` stages anything, so an oversized file never enters Git's object store.

### `hints`

Advice appended to size and secret failures, for example where your large files or credentials belong instead. Set a hint to `""` to leave it out.

## Trailers

Extra [Git trailers](https://git-scm.com/docs/git-interpret-trailers) that `kb finish` adds to each commit, after the body and before the `Agent` trailer. Use them to tie a commit to the agent session, ticket, or host it came from. They go in the `trailers` list of the [user config](#user-config):

```json
{
  "trailers": [
    { "key": "Session", "env": "AGENT_SESSION_ID", "log_format": "session:{value}" },
    { "key": "Session-Project", "env": "AGENT_PROJECT_ID", "when_env": "AGENT_SESSION_ID", "required": true }
  ]
}
```

| Field | Meaning |
| --- | --- |
| `key` | Trailer name: letters, digits and `-`, starting with a letter. `Agent` is reserved. |
| `env` | Environment variable that supplies the value. Only its first line is used. |
| `command` | A program and its arguments, run when `env` is unset or empty; the first non-empty line it prints is the value. It has 5 seconds, after which it and any programs it started are killed. |
| `when_env` | The trailer applies only when this environment variable is set and non-empty. |
| `required` | When the trailer applies and has no value, `kb finish` fails. Without `required`, a trailer with no value is left out. |
| `log_format` | Show the trailer in `kb log` next to the commit hash. `{value}` is replaced with the value. |

`kb finish` remembers which trailers it wrote and checks that the commit still has them just before pushing, so none can be lost during a rebase. That check doesn't look at the environment again, so `kb finish --continue` can be run from another shell.

Trailers can't be set in `.kb.json`. Their values come from your environment or from running programs, so if the wiki could define them, anyone who can push to the wiki could copy a local secret such as an API token into a pushed commit message, or make every agent that runs `kb finish` execute a program.

`kb log --trailer Key=value` filters the work log by any trailer, for example `kb log --trailer Session=abc123` or `kb log --trailer Agent=human`. Keys are compared without regard to case.

### Example: tagging commits with an agent host's session

Some agent hosts export the current session in environment variables. This user config adds the session ID, the project, and the session title (read from the host's CLI) to every commit made inside a session, requires all three there, and adds none outside it:

```json
{
  "trailers": [
    { "key": "Host-Session", "env": "HOST_SESSION_ID", "log_format": "@session:{value}" },
    { "key": "Host-Project", "env": "HOST_PROJECT_ID", "when_env": "HOST_SESSION_ID", "required": true },
    {
      "key": "Host-Session-Title",
      "env": "HOST_SESSION_TITLE",
      "command": ["sh", "-c", "host-cli status | sed -n 's/^ *Title: *//p'"],
      "when_env": "HOST_SESSION_ID",
      "required": true
    }
  ]
}
```

Replace `HOST_*` and `host-cli` with what your agent host provides. The command runs directly, not through a shell. On Windows `sh` is usually not on `PATH`; use `["powershell", "-NoProfile", "-Command", "..."]` or the full path of Git's `sh.exe`.

## Keeping the checkout fresh

Agents read from the main checkout, and `kb finish` fast-forwards it after each push from that machine. Pushes from other machines arrive only when something syncs. `kb watch` runs `kb sync` on an interval (default 30 seconds) until it is stopped; run it under your service manager.

### systemd (Linux)

`~/.config/systemd/user/kb-watch.service`:

```ini
[Unit]
Description=Keep the kb wiki checkout in sync

[Service]
ExecStart=%h/go/bin/kb watch --interval 30s
Restart=always
RestartSec=10

[Install]
WantedBy=default.target
```

```sh
systemctl --user daemon-reload
systemctl --user enable --now kb-watch.service
journalctl --user -u kb-watch.service    # logs
```

If the wiki isn't at `~/kb`, add `Environment=KB_REPO=%h/path/to/wiki` under `[Service]`, or set `repo` in the user config.

### launchd (macOS)

`~/Library/LaunchAgents/com.example.kb-watch.plist`, with `/Users/you` replaced by your home folder:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.example.kb-watch</string>
  <key>ProgramArguments</key>
  <array>
    <string>/Users/you/go/bin/kb</string>
    <string>watch</string>
    <string>--interval</string>
    <string>30s</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>/tmp/kb-watch.log</string>
  <key>StandardErrorPath</key><string>/tmp/kb-watch.log</string>
</dict>
</plist>
```

```sh
launchctl load ~/Library/LaunchAgents/com.example.kb-watch.plist
```

### Task Scheduler (Windows)

In PowerShell:

```powershell
$user = [Security.Principal.WindowsIdentity]::GetCurrent().Name
$action = New-ScheduledTaskAction -Execute "$env:USERPROFILE\go\bin\kb.exe" -Argument "watch --interval 30s"
$trigger = New-ScheduledTaskTrigger -AtLogOn -User $user
$settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1)
Register-ScheduledTask -TaskName "kb watch" -Action $action -Trigger $trigger -Settings $settings
Start-ScheduledTask -TaskName "kb watch"
```

The task runs in a console window, which you can minimize. Closing the window stops it until you next log on.

The service needs Git and SSH credentials that work without a prompt, such as an SSH key in the agent or a credential helper.

## Guarding the main checkout

Agents sometimes edit the main checkout directly by mistake. A dirty checkout blocks `kb sync`, so it's worth catching early. One option is a `pre-commit` hook that refuses commits made in the main checkout. Worktrees share the repository's hooks, so the hook checks where it runs and lets commits from `kb` worktrees through:

```sh
cat > ~/kb/.git/hooks/pre-commit <<'EOF'
#!/bin/sh
# Only kb worktrees may commit; the main checkout is read-only for agents.
if [ "$(git rev-parse --git-dir)" = "$(git rev-parse --git-common-dir)" ]; then
  echo "Commits in the main wiki checkout are blocked. Use kb begin / kb finish." >&2
  exit 1
fi
EOF
chmod +x ~/kb/.git/hooks/pre-commit
```

## Windows

`kb` needs [Git for Windows](https://gitforwindows.org). It works from Git Bash, PowerShell and `cmd`. The examples in these docs and in `kb guide` use POSIX shell syntax; in PowerShell, start an edit with:

```powershell
$WT = kb begin first-note
```

Put each command on one line there, instead of ending lines with `\`.

**Line endings.** Pages must use LF, so set your editor to save with LF. Git for Windows converts files to CRLF on checkout by default. Edit worktrees from `kb begin` aren't affected, but `kb check` on the main checkout then reports every page. Wikis made with `kb init` have a `.gitattributes` that prevents this. For an older wiki, add this line to a `.gitattributes` file at the wiki root:

```text
* text=auto eol=lf
```

or clone it with `git clone -c core.autocrlf=false <url>`. A checkout that already has CRLF files needs to be cloned again.

**Files in use.** Windows can't delete a folder that a program has open. If a shell or editor is still in the worktree when `kb finish` ends, the commit is pushed but `kb finish` reports that it couldn't remove the worktree; close the program and delete the folder.

**Long paths.** If Git reports `Filename too long`, run `git config --global core.longpaths true`, or set `worktrees_dir` to a shorter path.
