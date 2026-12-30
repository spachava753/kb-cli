package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/spachava753/kb-cli/internal/check"
	"github.com/spachava753/kb-cli/internal/config"
	"github.com/spachava753/kb-cli/internal/repo"
	"github.com/spachava753/kb-cli/internal/scaffold"
)

const usageText = `kb - keep an LLM-first Markdown wiki in Git, one validated work-log commit per edit

Usage:
  kb [global flags] <command> [args]

Global flags:
  --repo <path>        Main wiki checkout (default $KB_REPO, user config, or ~/kb)
  --worktrees <path>   Folder for temporary edit worktrees (default $KB_WORKTREES_DIR,
                       user config, or <repo>-worktrees next to the checkout)
  --remote <name>      Git remote to sync with (default $KB_REMOTE, user config, or origin)
  --branch <name>      Git branch to sync with (default $KB_BRANCH, user config, or main)

Environment variables:
  KB_REPO, KB_WORKTREES_DIR, KB_REMOTE, KB_BRANCH, KB_AGENT, KB_CONFIG

Commands:
  init [path]             Create a new wiki with starter files and rules
  config                  Show resolved settings and the wiki's effective rules
  guide                   Print the agent workflow, commit rules and guardrails
  begin <slug>            Create a temporary worktree at the latest <remote>/<branch>
  finish <worktree>       Validate, commit, rebase, push, remove the worktree, and sync
  abort <worktree>        Remove a temporary worktree without committing
  check [path]            Run all link, Markdown, naming, size and secret checks
  backlinks <path>        List pages that link to <path>
  sync                    Fast-forward the main checkout if it is behind (lock-safe)
  watch [--interval 30s]  Run sync periodically in the foreground
  log [flags]             Show the commit history as a work log
  areas [path]            List valid commit areas and root scopes
  help [command]          Show help for kb or a command
`

var cmdHelpText = map[string]string{
	"init": `Usage: kb init [path]

Create a new wiki at path (default: the configured repo, ~/kb unless set). The
folder must not exist or must be empty. kb init runs git init on the configured
branch, writes a starter README.md, AGENTS.md, .gitattributes (LF line endings on
every platform) and .kb.json, and makes the first commit with your Git identity. It does not add a remote; do that next:

  git -C <path> remote add origin <url>
  git -C <path> push -u origin main
`,
	"config": `Usage: kb config

Print where kb looks for the wiki and its worktrees, the remote and branch, which
config files were read, the wiki's effective rules as JSON (defaults merged with
.kb.json from the main checkout), and any trailers from the user config.
`,
	"guide": `Usage: kb guide

Print the workflow for agents: how to read, the begin/edit/finish loop, commit and
area rules, conflict recovery, and the guardrails, filled in with this wiki's settings.
`,
	"begin": `Usage: kb begin <slug>

Fetch <remote>/<branch> (serialized with a lock) and create a detached worktree at
<worktrees>/edit-<slug>-<random>. Prints the absolute worktree path.

Example:
  WT=$(kb begin add-flight-notes)      # sh, bash, zsh, Git Bash
  $WT = kb begin add-flight-notes      # PowerShell
`,
	"finish": `Usage:
  kb finish <worktree> --area <area> --summary <summary> --why <why> [--agent <agent>]
  kb finish <worktree> --area <area> --summary <summary> --why-file <path|-> [--agent <agent>]
  kb finish --continue <worktree>

Bring the worktree up to the latest <remote>/<branch> when it can fast-forward,
validate the whole wiki, create one work-log commit with trailers, rebase onto
<remote>/<branch> and validate again, push (retrying when another push wins the race),
remove the temporary worktree, and fast-forward the main checkout. If validation
fails before the commit, the worktree is kept: fix the issues and run the same
command again.

Flags:
  --area <area>         Area or area/subarea prefix (see 'kb areas')
  --summary <text>      Imperative summary without the area prefix (capitalized, no period;
                        '<area>: <summary>' must fit in 72 characters)
  --why <text>          Body explaining why the change was made
  --why-file <path|->   Read the body from a file, or '-' for stdin (not with --why)
  --agent <name>        Who made the change, for the Agent trailer (or set $KB_AGENT)
  --continue            Resume after resolving a rebase conflict or fixing a post-rebase error
`,
	"abort": `Usage: kb abort <worktree>

Force-remove a temporary worktree created by 'kb begin' without committing or pushing.
Refuses to touch the main checkout or any worktree kb did not create.
`,
	"check": `Usage: kb check [path]

Run all repo-wide checks: relative links and #heading anchors, orphan pages,
top-level READMEs, Markdown hygiene, naming, symlinks, file size, and secret scanning.
Path must be a wiki checkout or worktree root (default: the configured repo).
`,
	"backlinks": `Usage: kb backlinks <path>

List every Markdown page in the wiki that links to <path> (file or folder).
Relative paths are resolved against the main checkout; absolute paths inside a
kb worktree are checked against that worktree.
Exits 0 if backlinks are found, 1 if none are found, 2 on invalid path or usage.
`,
	"sync": `Usage: kb sync

Check with git ls-remote whether <remote>/<branch> moved; if the main checkout is
strictly behind, take the sync lock and fast-forward it. Skips without error if the
checkout is ahead, has diverged, is on another branch, or has conflicting local edits.
`,
	"watch": `Usage: kb watch [--interval 30s]

Run 'kb sync' now and then on every interval (minimum 5s) until interrupted. Each
run has a timeout so a stalled connection is cancelled and retried on the next tick.
Run it under a service manager (systemd, launchd, Windows Task Scheduler) to keep a
checkout fresh.
`,
	"log": `Usage: kb log [--since <spec>] [--area <area>] [--trailer <key=value>]... [-n <count>]

Show the commit history of <remote>/<branch> (or HEAD if there is no remote branch)
as a work log grouped by date.

Flags:
  --since <spec>          Git --since expression (e.g. '7 days ago', '2026-01-01')
  --area <area>           Only entries for <area> and its sub-areas
  --trailer <key=value>   Only entries with this trailer value (repeatable, e.g. Agent=human)
  -n <count>              Maximum entries to print (default 20; 0 for no limit)
`,
	"areas": `Usage: kb areas [path]

Print the root scopes from .kb.json and the folder areas found in the wiki.
Path must be a wiki checkout or worktree root (default: the configured repo).
`,
	"help": `Usage: kb help [command]

Show global usage or detailed help for a command.
`,
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	global := flag.NewFlagSet("kb", flag.ContinueOnError)
	global.SetOutput(io.Discard)
	flagRepo := global.String("repo", "", "path to the main wiki checkout")
	flagWorktrees := global.String("worktrees", "", "folder for temporary worktrees")
	flagRemote := global.String("remote", "", "git remote name")
	flagBranch := global.String("branch", "", "git branch name")

	if err := global.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usageText)
			return 0
		}
		fmt.Fprintf(stderr, "error: %v\n\n%s", err, usageText)
		return 2
	}
	rest := global.Args()
	if len(rest) == 0 {
		fmt.Fprint(stderr, usageText)
		return 2
	}

	cmd := rest[0]
	cmdArgs := rest[1:]
	if cmd == "help" {
		return cmdHelp(cmdArgs, stdout, stderr)
	}
	if _, ok := cmdHelpText[cmd]; !ok {
		fmt.Fprintf(stderr, "unknown command %q\n\n%s", cmd, usageText)
		return 2
	}

	cfg, err := repo.LoadConfig(repo.Flags{
		Repo:         *flagRepo,
		WorktreesDir: *flagWorktrees,
		Remote:       *flagRemote,
		Branch:       *flagBranch,
	})
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}

	switch cmd {
	case "init":
		return cmdInit(cfg, cmdArgs, stdout, stderr)
	case "config":
		return cmdConfig(cfg, cmdArgs, stdout, stderr)
	case "guide":
		return cmdGuide(cfg, cmdArgs, stdout, stderr)
	case "begin":
		return cmdBegin(cfg, cmdArgs, stdout, stderr)
	case "finish":
		return cmdFinish(cfg, cmdArgs, stdin, stdout, stderr)
	case "abort":
		return cmdAbort(cfg, cmdArgs, stdout, stderr)
	case "check":
		return cmdCheck(cfg, cmdArgs, stdout, stderr)
	case "backlinks":
		return cmdBacklinks(cfg, cmdArgs, stdout, stderr)
	case "sync":
		return cmdSync(cfg, cmdArgs, stdout, stderr)
	case "watch":
		return cmdWatch(cfg, cmdArgs, stdout, stderr)
	case "log":
		return cmdLog(cfg, cmdArgs, stdout, stderr)
	case "areas":
		return cmdAreas(cfg, cmdArgs, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n%s", cmd, usageText)
		return 2
	}
}

func newSubFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func parseSubFlags(name string, fs *flag.FlagSet, args []string, stdout, stderr io.Writer) (done bool, code int) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, cmdHelpText[name])
			return true, 0
		}
		fmt.Fprintf(stderr, "error: %v\n\n%s", err, cmdHelpText[name])
		return true, 2
	}
	return false, 0
}

func cmdHelp(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, usageText)
		return 0
	}
	if len(args) > 1 {
		fmt.Fprint(stderr, cmdHelpText["help"])
		return 2
	}
	if txt, ok := cmdHelpText[args[0]]; ok {
		fmt.Fprint(stdout, txt)
		return 0
	}
	fmt.Fprintf(stderr, "unknown command %q\n\n%s", args[0], usageText)
	return 2
}

func cmdGuide(cfg repo.Config, args []string, stdout, stderr io.Writer) int {
	fs := newSubFlagSet("guide")
	if done, code := parseSubFlags("guide", fs, args, stdout, stderr); done {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "error: unexpected arguments: %s\n\n%s", strings.Join(fs.Args(), " "), cmdHelpText["guide"])
		return 2
	}
	w, err := cfg.WikiConfig(cfg.RepoDir)
	if err != nil {
		w = config.DefaultWiki()
	}
	fmt.Fprint(stdout, renderGuide(cfg, w, err))
	return 0
}

func cmdInit(cfg repo.Config, args []string, stdout, stderr io.Writer) int {
	fs := newSubFlagSet("init")
	if done, code := parseSubFlags("init", fs, args, stdout, stderr); done {
		return code
	}
	if fs.NArg() > 1 {
		fmt.Fprint(stderr, cmdHelpText["init"])
		return 2
	}
	target := cfg.RepoDir
	if fs.NArg() == 1 {
		target = fs.Arg(0)
	}
	files, err := scaffold.Files()
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	dir, err := repo.Init(target, cfg.Branch, files)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "created wiki at %s\n\nNext steps:\n", dir)
	fmt.Fprintf(stdout, "  git -C %s remote add %s <url-of-an-empty-repo>\n", shellQuote(dir), cfg.Remote)
	fmt.Fprintf(stdout, "  git -C %s push -u %s %s\n", shellQuote(dir), cfg.Remote, cfg.Branch)
	if dir != cfg.RepoDir {
		if runtime.GOOS == "windows" {
			// Every Windows shell sets environment variables differently.
			fmt.Fprintf(stdout, "  set \"repo\": \"%s\" in %s (or the KB_REPO environment variable)\n", dir, cfg.UserConfigPath)
		} else {
			fmt.Fprintf(stdout, "  export KB_REPO=%s   # or set \"repo\" in %s\n", shellQuote(dir), cfg.UserConfigPath)
		}
	}
	fmt.Fprintln(stdout, "  kb guide")
	return 0
}

func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r == '/' || r == '.' || r == '_' || r == '-' || r == '~' || r == ':' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func cmdConfig(cfg repo.Config, args []string, stdout, stderr io.Writer) int {
	fs := newSubFlagSet("config")
	if done, code := parseSubFlags("config", fs, args, stdout, stderr); done {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "error: unexpected arguments: %s\n\n%s", strings.Join(fs.Args(), " "), cmdHelpText["config"])
		return 2
	}
	exists := func(p string) string {
		if p == "" {
			return "(none)"
		}
		if _, err := os.Stat(p); err != nil {
			return p + " (not found)"
		}
		return p
	}
	fmt.Fprintf(stdout, "repo:          %s\n", cfg.RepoDir)
	fmt.Fprintf(stdout, "worktrees_dir: %s\n", cfg.WorktreesDir)
	fmt.Fprintf(stdout, "remote:        %s\n", cfg.Remote)
	fmt.Fprintf(stdout, "branch:        %s\n", cfg.Branch)
	fmt.Fprintf(stdout, "user config:   %s\n", exists(cfg.UserConfigPath))
	wikiPath := filepath.ToSlash(filepath.Join(cfg.RepoDir, config.FileName))
	fmt.Fprintf(stdout, "wiki config:   %s\n", exists(wikiPath))
	w, err := cfg.WikiConfig(cfg.RepoDir)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	data, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "\nEffective wiki rules:\n%s\n", data)
	if len(cfg.UserTrailers) > 0 {
		data, err := json.MarshalIndent(cfg.UserTrailers, "", "  ")
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "\nTrailers (from the user config):\n%s\n", data)
	}
	return 0
}

func cmdBegin(cfg repo.Config, args []string, stdout, stderr io.Writer) int {
	fs := newSubFlagSet("begin")
	if done, code := parseSubFlags("begin", fs, args, stdout, stderr); done {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprint(stderr, cmdHelpText["begin"])
		return 2
	}
	wt, err := repo.Begin(cfg, fs.Arg(0))
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, wt)
	return 0
}

func cmdFinish(cfg repo.Config, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := newSubFlagSet("finish")
	area := fs.String("area", "", "area or area/subarea prefix")
	summary := fs.String("summary", "", "commit summary without area prefix")
	why := fs.String("why", "", "body explaining why this change was made")
	whyFile := fs.String("why-file", "", "read --why body from file (use '-' for stdin)")
	agent := fs.String("agent", "", "agent name for Agent trailer (or $KB_AGENT)")
	cont := fs.Bool("continue", false, "continue after resolving a rebase conflict")

	// Allow positional <worktree> either before or after flags; stop reordering after `--`.
	var reordered []string
	var positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			reordered = append(reordered, a)
			if !strings.Contains(a, "=") && a != "--continue" && a != "-continue" && a != "-h" && a != "--help" && i+1 < len(args) {
				i++
				reordered = append(reordered, args[i])
			}
		} else {
			positional = append(positional, a)
		}
	}
	if done, code := parseSubFlags("finish", fs, reordered, stdout, stderr); done {
		return code
	}
	positional = append(positional, fs.Args()...)
	if len(positional) != 1 {
		fmt.Fprint(stderr, cmdHelpText["finish"])
		return 2
	}

	if *why != "" && *whyFile != "" {
		fmt.Fprintln(stderr, "error: pass either --why or --why-file, not both")
		return 2
	}

	whyText := *why
	if *whyFile != "" {
		var data []byte
		var err error
		if *whyFile == "-" {
			data, err = io.ReadAll(stdin)
		} else {
			data, err = os.ReadFile(*whyFile)
		}
		if err != nil {
			fmt.Fprintf(stderr, "error reading --why-file: %v\n", err)
			return 1
		}
		// Strip a UTF-8 BOM and normalize CRLF from Windows editors.
		whyText = strings.ReplaceAll(strings.TrimPrefix(string(data), "\ufeff"), "\r\n", "\n")
	}

	res, err := repo.Finish(cfg, repo.FinishOptions{
		Worktree: positional[0],
		Area:     *area,
		Summary:  *summary,
		Why:      whyText,
		Agent:    *agent,
		Continue: *cont,
	})
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}

	if res.AlreadyApplied {
		fmt.Fprintln(stdout, "already applied upstream; no new work-log entry")
	} else {
		fmt.Fprintf(stdout, "committed and pushed %s %s\n", res.CommitHash, res.Subject)
	}
	if res.SyncErr != nil {
		fmt.Fprintf(stderr, "warning: local sync failed: %v\n", res.SyncErr)
	} else if res.SyncResult.Skipped {
		fmt.Fprintf(stderr, "warning: local sync skipped: %s\n", res.SyncResult.Reason)
	}
	return 0
}

func cmdAbort(cfg repo.Config, args []string, stdout, stderr io.Writer) int {
	fs := newSubFlagSet("abort")
	if done, code := parseSubFlags("abort", fs, args, stdout, stderr); done {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprint(stderr, cmdHelpText["abort"])
		return 2
	}
	if err := repo.Abort(cfg, fs.Arg(0)); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "removed worktree %s\n", fs.Arg(0))
	return 0
}

func cmdCheck(cfg repo.Config, args []string, stdout, stderr io.Writer) int {
	fs := newSubFlagSet("check")
	if done, code := parseSubFlags("check", fs, args, stdout, stderr); done {
		return code
	}
	if fs.NArg() > 1 {
		fmt.Fprint(stderr, cmdHelpText["check"])
		return 2
	}
	target := cfg.RepoDir
	if fs.NArg() == 1 {
		target = fs.Arg(0)
	}
	root, err := repo.VerifyRepoRoot(target)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}

	w, err := cfg.WikiConfig(root)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	issues, err := check.CheckRepo(root, w)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if len(issues) == 0 {
		fmt.Fprintln(stdout, "ok: 0 issues")
		return 0
	}
	for _, iss := range issues {
		fmt.Fprintln(stdout, iss.String())
	}
	fmt.Fprintf(stderr, "%d issue(s) found\n", len(issues))
	return 1
}

func cmdBacklinks(cfg repo.Config, args []string, stdout, stderr io.Writer) int {
	fs := newSubFlagSet("backlinks")
	if done, code := parseSubFlags("backlinks", fs, args, stdout, stderr); done {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprint(stderr, cmdHelpText["backlinks"])
		return 2
	}
	target := fs.Arg(0)
	root := cfg.RepoDir
	if filepath.IsAbs(target) {
		if wtRoot, ok := findGitRoot(filepath.Dir(target)); ok && repo.SameRepo(cfg.RepoDir, wtRoot) {
			root = wtRoot
		}
	}
	w, err := cfg.WikiConfig(root)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	sources, err := check.Backlinks(root, target, w)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	for _, s := range sources {
		fmt.Fprintln(stdout, s)
	}
	if len(sources) == 0 {
		return 1
	}
	return 0
}

func findGitRoot(dir string) (string, bool) {
	cur := dir
	for {
		if _, err := os.Lstat(filepath.Join(cur, ".git")); err == nil {
			return cur, true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false
		}
		cur = parent
	}
}

func cmdSync(cfg repo.Config, args []string, stdout, stderr io.Writer) int {
	fs := newSubFlagSet("sync")
	if done, code := parseSubFlags("sync", fs, args, stdout, stderr); done {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "error: unexpected arguments: %s\n\n%s", strings.Join(fs.Args(), " "), cmdHelpText["sync"])
		return 2
	}
	res, err := repo.Sync(cfg)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	switch {
	case res.UpToDate:
		fmt.Fprintf(stdout, "up to date (%s)\n", res.NewHash)
	case res.Synced:
		fmt.Fprintf(stdout, "synced %s..%s\n", res.OldHash, res.NewHash)
	case res.Skipped:
		fmt.Fprintf(stderr, "skipped: %s\n", res.Reason)
	}
	return 0
}

func cmdWatch(cfg repo.Config, args []string, stdout, stderr io.Writer) int {
	fs := newSubFlagSet("watch")
	interval := fs.Duration("interval", 30*time.Second, "poll interval")
	if done, code := parseSubFlags("watch", fs, args, stdout, stderr); done {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "error: unexpected arguments: %s\n\n%s", strings.Join(fs.Args(), " "), cmdHelpText["watch"])
		return 2
	}
	if *interval < 5*time.Second {
		fmt.Fprintln(stderr, "error: --interval must be at least 5s")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := repo.Watch(ctx, cfg, *interval, stdout); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

func cmdLog(cfg repo.Config, args []string, stdout, stderr io.Writer) int {
	fs := newSubFlagSet("log")
	since := fs.String("since", "", "git --since filter")
	area := fs.String("area", "", "filter by area prefix")
	var trailerFilters trailerFlag
	fs.Var(&trailerFilters, "trailer", "filter by trailer key=value (repeatable)")
	limit := fs.Int("n", 20, "maximum number of entries (0 for unlimited)")
	if done, code := parseSubFlags("log", fs, args, stdout, stderr); done {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "error: unexpected arguments: %s\n\n%s", strings.Join(fs.Args(), " "), cmdHelpText["log"])
		return 2
	}
	if *limit < 0 {
		fmt.Fprintln(stderr, "error: -n must be 0 or more")
		return 2
	}
	entries, err := repo.Log(cfg, repo.LogOptions{
		Since:    *since,
		Area:     *area,
		Trailers: trailerFilters.m,
		Limit:    *limit,
	})
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	// Trailers with a log_format in the user config are shown next to the hash.
	lastDate := ""
	for _, e := range entries {
		if e.Date != lastDate {
			if lastDate != "" {
				fmt.Fprintln(stdout)
			}
			fmt.Fprintf(stdout, "## %s\n", e.Date)
			lastDate = e.Date
		}
		meta := e.Hash
		for _, t := range cfg.UserTrailers {
			if s := t.FormatLog(e.Trailer(t.Key)); s != "" {
				meta += " " + s
			}
		}
		if e.Agent != "" {
			meta += " [" + e.Agent + "]"
		}
		fmt.Fprintf(stdout, "- %s (%s)\n", e.Subject, meta)
		if e.Body != "" {
			for _, line := range strings.Split(e.Body, "\n") {
				fmt.Fprintf(stdout, "  %s\n", line)
			}
		}
	}
	return 0
}

func cmdAreas(cfg repo.Config, args []string, stdout, stderr io.Writer) int {
	fs := newSubFlagSet("areas")
	if done, code := parseSubFlags("areas", fs, args, stdout, stderr); done {
		return code
	}
	if fs.NArg() > 1 {
		fmt.Fprint(stderr, cmdHelpText["areas"])
		return 2
	}
	target := cfg.RepoDir
	if fs.NArg() == 1 {
		target = fs.Arg(0)
	}
	root, err := repo.VerifyRepoRoot(target)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	w, err := cfg.WikiConfig(root)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	cat, err := check.DiscoverAreas(root, nil)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	fmt.Fprint(stdout, cat.FormatAnnotated(w))
	return 0
}

// trailerFlag collects repeated --trailer key=value filters.
type trailerFlag struct{ m map[string]string }

func (f *trailerFlag) String() string { return "" }

func (f *trailerFlag) Set(v string) error {
	k, val, ok := strings.Cut(v, "=")
	k = strings.TrimSpace(k)
	if !ok || k == "" {
		return fmt.Errorf("--trailer must be key=value, got %q", v)
	}
	if f.m == nil {
		f.m = map[string]string{}
	}
	f.m[k] = strings.TrimSpace(val)
	return nil
}
