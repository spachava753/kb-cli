package main

import (
	"fmt"
	"runtime"
	"strings"

	"github.com/spachava753/kb-cli/internal/config"
	"github.com/spachava753/kb-cli/internal/repo"
)

// renderGuide prints the agent workflow with this machine's settings and this
// wiki's rules filled in, so the guide can't drift from the installed binary.
func renderGuide(cfg repo.Config, w config.Wiki, wikiErr error) string {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	upstream := cfg.Remote + "/" + cfg.Branch

	p("# kb workflow guide\n\n")
	p("Wiki checkout: %s\n", cfg.RepoDir)
	p("Worktrees:     %s\n", cfg.WorktreesDir)
	p("Upstream:      %s\n", upstream)
	if wikiErr != nil {
		p("\nWarning: could not load %s (%v); showing default rules.\n", config.FileName, wikiErr)
	}

	if runtime.GOOS == "windows" {
		p(`
Commands below are written for a POSIX shell such as Git Bash. In PowerShell, start an
edit with $WT = kb begin <short-slug>, and put each command on one line.
`)
	}

	p(`
## Reading
- Read files directly from %[1]s. Keep it fresh with 'kb watch' running in the
  background, or run 'kb sync' when you need changes pushed from elsewhere right now.
- Read %[1]s/AGENTS.md and every nested AGENTS.md down to the folder you work in
  before reading or editing there.

## Editing (temporary worktree -> validated work-log commit -> %[2]s)
Never edit %[1]s directly. One area per commit.

1. Start a temporary detached worktree from the latest %[2]s:
     WT=$(kb begin <short-slug>)

2. Edit files inside "$WT", following the wiki's AGENTS.md files. Use paths under
   "$WT" (or git -C "$WT") rather than cd-ing into it: 'kb finish' removes it on success.
   (Windows can't remove a folder that a shell or program is still using.)
   Optional pre-checks:
     kb check "$WT"
     kb areas "$WT"

3. Validate, commit, rebase, push, remove "$WT", and sync the main checkout:
     kb finish "$WT" \
       --area <area-or-area/subarea> \
       --summary "<Imperative summary, capitalized, no trailing period>" \
       --why "<1-3 sentences: what happened, why, and any follow-ups>" \
       --agent "<your agent or model name>"

   Use --why-file - to read a multi-line body from stdin (not together with --why).

4. Recovering:
   - Validation failure before the commit: nothing was committed and "$WT" is kept.
     Fix the reported issues and re-run the same 'kb finish "$WT" ...'. If you lost
     the path, 'git -C %[1]s worktree list' shows it.
   - Rebase conflict: resolve the markers in "$WT", run git -C "$WT" add <files>,
     then: kb finish --continue "$WT"
   - Validation failure after the rebase, or a failed push: fix the reported issues
     in "$WT" (if any) and re-run: kb finish --continue "$WT"

5. Abandon an edit without committing:
     kb abort "$WT"

## Areas and commit rules
Run 'kb areas' to list the valid areas.
`, cfg.RepoDir, upstream)

	names := w.RootScopeNames()
	if len(names) == 0 {
		p("- Root scopes: none configured, so root-level files can only change as ride-along files.\n")
	} else {
		p("- Root scopes (closed; each may change only the root-level files listed):\n")
		for _, n := range names {
			p("  - %s: %s\n", n, strings.Join(w.RootScopes[n], ", "))
		}
	}
	p("- Folder areas: any top-level folder (<area>) or subfolder (<area>/<subarea>).\n")
	if len(w.RideAlongFiles) > 0 {
		p("  - Root files that may ride along with any folder commit: %s.\n", strings.Join(w.RideAlongFiles, ", "))
	}
	p(`  - Sub-area commits may also change <area>/README.md.
  - Renames and moves must keep both the old and new path inside the area.
  - Changes across unrelated folders must be split into separate commits.
- The subject '<area>: <Summary>' must be at most 72 characters (so the summary gets
  70 minus the area's length), start with a capital letter or digit, and not end with
  a period.
- --why is required (at least 15 characters) and must add context beyond the summary.
- --agent (or $KB_AGENT) is required and becomes the Agent trailer.
`)
	if len(cfg.UserTrailers) > 0 {
		p("- Extra trailers from this machine's user config:\n")
		for _, t := range cfg.UserTrailers {
			src := []string{}
			if t.Env != "" {
				src = append(src, "$"+t.Env)
			}
			if len(t.Command) > 0 {
				src = append(src, "command "+strings.Join(t.Command, " "))
			}
			line := fmt.Sprintf("  - %s from %s", t.Key, strings.Join(src, ", then "))
			if t.WhenEnv != "" {
				line += fmt.Sprintf(", when $%s is set", t.WhenEnv)
			}
			if t.Required {
				line += " (required)"
			}
			p("%s\n", line)
		}
	}

	p(`
## Guardrails enforced by 'kb check' and 'kb finish'
- Broken relative Markdown links (including #heading anchors), absolute links, and
  links that leave the wiki.
- Orphan files not linked from any page (README.md, AGENTS.md, CLAUDE.md, SKILL.md and
  root dotfiles such as .gitignore and %[1]s are exempt`, config.FileName)
	if len(w.IndexExemptDirs) > 0 {
		p(", as are %s", dirList(w.IndexExemptDirs))
	}
	p(").\n- Every top-level folder has a README.md linked from the root README.md")
	if len(w.IndexExemptDirs) > 0 {
		p(" (except %s)", dirList(w.IndexExemptDirs))
	}
	p(".\n")
	if w.Naming.Enabled {
		p("- Names are lowercase with underscores or hyphens")
		if len(w.Naming.UppercaseAllowed) > 0 {
			p("; only %s stay uppercase", strings.Join(w.Naming.UppercaseAllowed, ", "))
		}
		if len(w.Naming.ExemptDirs) > 0 {
			p(" (%s exempt)", dirList(w.Naming.ExemptDirs))
		}
		p(".\n")
	}
	p(`- Markdown hygiene: valid UTF-8, LF line endings, trailing newline, closed code
  fences, a space after '#' in headings, no space in '[text] (url)', consistent table
  columns, and no conflict markers.
- File safety: regular files only (no symlinks), at most %d bytes, and no
  recognizable secrets (private keys and common API token formats), dotfiles included.
`, w.MaxFileBytes)
	return b.String()
}

func dirList(dirs []string) string {
	out := make([]string, len(dirs))
	for i, d := range dirs {
		out[i] = d + "/"
	}
	return strings.Join(out, ", ")
}
