package repo

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spachava753/kb-cli/internal/check"
	"github.com/spachava753/kb-cli/internal/config"
	"github.com/spachava753/kb-cli/internal/proc"
)

// DefaultGitTimeout bounds each Git command. It is a variable so tests can shorten it.
var DefaultGitTimeout = 60 * time.Second

const (
	MaxPushRetries     = 5
	DefaultSyncTimeout = 25 * time.Second
	sessionFileName    = "kb-session.json"
)

// Config holds machine-local settings: where the wiki lives, where temporary
// worktrees go, and which remote and branch to sync with.
type Config struct {
	RepoDir      string
	WorktreesDir string
	Remote       string
	Branch       string
	// UserTrailers are trailers defined in the user config file.
	UserTrailers []config.Trailer
	// UserConfigPath is the user config file that was consulted (it may not exist).
	UserConfigPath string
}

// Flags holds values given on the command line; empty means "not set".
type Flags struct {
	Repo         string
	WorktreesDir string
	Remote       string
	Branch       string
}

// Defaults used when no flag, environment variable, or user config sets a value.
const (
	DefaultRemote = "origin"
	DefaultBranch = "main"
)

// LoadConfig resolves settings with this precedence: command-line flag, then
// environment variable (KB_REPO, KB_WORKTREES_DIR, KB_REMOTE, KB_BRANCH), then the
// user config file, then built-in defaults.
func LoadConfig(flags Flags) (Config, error) {
	userPath := config.UserConfigPath()
	user, err := config.LoadUser(userPath)
	if err != nil {
		return Config{}, err
	}
	return resolveConfig(flags, user, userPath, os.Getenv), nil
}

func resolveConfig(flags Flags, user config.User, userPath string, getenv func(string) string) Config {
	pick := func(vals ...string) string {
		for _, v := range vals {
			if strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	repoDir := pick(flags.Repo, getenv("KB_REPO"), user.Repo)
	if repoDir == "" {
		repoDir = "~/kb"
	}
	if abs, err := config.AbsPath(repoDir); err == nil {
		repoDir = abs
	}

	wtDir := pick(flags.WorktreesDir, getenv("KB_WORKTREES_DIR"), user.WorktreesDir)
	if wtDir == "" {
		wtDir = DefaultWorktreesDir(repoDir)
	}
	if abs, err := config.AbsPath(wtDir); err == nil {
		wtDir = abs
	}

	return Config{
		RepoDir:        repoDir,
		WorktreesDir:   wtDir,
		Remote:         pick(flags.Remote, getenv("KB_REMOTE"), user.Remote, DefaultRemote),
		Branch:         pick(flags.Branch, getenv("KB_BRANCH"), user.Branch, DefaultBranch),
		UserTrailers:   user.Trailers,
		UserConfigPath: filepath.ToSlash(userPath),
	}
}

// DefaultWorktreesDir returns the default worktree folder for a wiki checkout: a
// sibling folder named "<checkout>-worktrees" (for example ~/kb-worktrees for ~/kb).
func DefaultWorktreesDir(repoDir string) string {
	return filepath.Join(filepath.Dir(repoDir), filepath.Base(repoDir)+"-worktrees")
}

// WikiConfig loads the wiki rules from root/.kb.json. A .kb.json that Git ignores
// is an error: its rules would apply locally but never reach the committed wiki.
func (c Config) WikiConfig(root string) (config.Wiki, error) {
	if _, err := os.Lstat(filepath.Join(root, config.FileName)); err == nil {
		// check-ignore exits 0 only when the path is ignored (and not tracked).
		if _, _, err := runGit(root, "check-ignore", "-q", "--", config.FileName); err == nil {
			return config.Wiki{}, fmt.Errorf("%s in %s is ignored by Git; it must be committed for its rules to apply (remove it from .gitignore)", config.FileName, root)
		}
	}
	return config.LoadWiki(root)
}

func nonInteractiveGitEnv(extraEnv []string) []string {
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	// GIT_SSH_COMMAND overrides GIT_SSH, which Git for Windows sets when it is installed
	// to use PuTTY's plink.
	if os.Getenv("GIT_SSH_COMMAND") == "" && os.Getenv("GIT_SSH") == "" {
		env = append(env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes -o ConnectTimeout=10")
	}
	// Git Credential Manager, the default on Windows, otherwise opens a sign-in window.
	if os.Getenv("GCM_INTERACTIVE") == "" {
		env = append(env, "GCM_INTERACTIVE=never")
	}
	return append(env, extraEnv...)
}

func runGitContext(ctx context.Context, dir string, extraEnv []string, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = nonInteractiveGitEnv(extraEnv)
	cmd.WaitDelay = 2 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := proc.Run(cmd)
	return stdout.String(), stderr.String(), err
}

// runGit runs a Git command with the default timeout, keeping line endings exactly as
// committed. Git for Windows sets core.autocrlf=true by default, which would check out edit
// worktrees with CRLF (so every page fails the line ending check) and commit something
// other than the bytes that were checked. The fast-forward of the main checkout goes through
// runGitContext instead and follows the user's own setting, because Git would see files it
// checked out with CRLF as modified under a different one.
func runGit(dir string, args ...string) (string, string, error) {
	return runGitEnv(dir, nil, args...)
}

func runGitEnv(dir string, extraEnv []string, args ...string) (string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), DefaultGitTimeout)
	defer cancel()
	return runGitContext(ctx, dir, extraEnv, append([]string{"-c", "core.autocrlf=false", "-c", "core.eol=lf"}, args...)...)
}

func gitCommonDir(dir string) (string, error) {
	out, stderr, err := runGit(dir, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", fmt.Errorf("git rev-parse --git-common-dir: %w (%s)", err, strings.TrimSpace(stderr))
	}
	p := strings.TrimSpace(out)
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return filepath.Clean(p), nil
}

// sameDir reports whether two paths lead to the same existing folder. Comparing the paths
// themselves isn't enough: Git resolves symlinks, and on Windows also short names
// (RUNNER~1), junctions, mapped drives and letter case.
func sameDir(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}

func gitDirPath(dir string) (string, error) {
	out, stderr, err := runGit(dir, "rev-parse", "--git-dir")
	if err != nil {
		return "", fmt.Errorf("git rev-parse --git-dir: %w (%s)", err, strings.TrimSpace(stderr))
	}
	p := strings.TrimSpace(out)
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return filepath.Clean(p), nil
}

// VerifyRepoRoot confirms dir is a Git repository/worktree root (not a subdirectory).
func VerifyRepoRoot(dir string) (string, error) {
	absDir, err := config.AbsPath(dir)
	if err != nil {
		return "", err
	}
	topOut, stderr, err := runGit(absDir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("%s is not inside a git worktree: %w (%s)", absDir, err, strings.TrimSpace(stderr))
	}
	top := strings.TrimSpace(topOut)
	if !sameDir(absDir, top) {
		return "", fmt.Errorf("%s is a subdirectory, not the wiki root (run against %s instead)", absDir, top)
	}
	return top, nil
}

// SameRepo reports whether dirA and dirB share the same Git common directory.
func SameRepo(dirA, dirB string) bool {
	ca, err := gitCommonDir(dirA)
	if err != nil {
		return false
	}
	cb, err := gitCommonDir(dirB)
	if err != nil {
		return false
	}
	return sameDir(ca, cb)
}

func withSyncLockContext(ctx context.Context, repoDir string, fn func() error) error {
	commonDir, err := gitCommonDir(repoDir)
	if err != nil {
		return err
	}
	lockPath := filepath.Join(commonDir, "kb-sync.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return fmt.Errorf("open sync lock %s: %w", lockPath, err)
	}
	defer f.Close()

	// Poll for the lock so waiting respects context cancellation and deadlines.
	for {
		locked, err := tryLockFile(f)
		if err != nil {
			return fmt.Errorf("acquire sync lock: %w", err)
		}
		if locked {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("acquire sync lock: %w", ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
	defer unlockFile(f)

	return fn()
}

// fetchRemoteLocked serializes `git fetch <remote> <branch>` across concurrent worktrees
// sharing the same `.git/refs/remotes/<remote>/<branch>` lock.
func fetchRemoteLocked(ctx context.Context, cfg Config) error {
	return withSyncLockContext(ctx, cfg.RepoDir, func() error {
		if _, stderr, err := runGitContext(ctx, cfg.RepoDir, nil, "fetch", cfg.Remote, cfg.Branch); err != nil {
			return fmt.Errorf("git fetch %s %s: %w (%s)", cfg.Remote, cfg.Branch, err, strings.TrimSpace(stderr))
		}
		return nil
	})
}

// kbSession is persisted in worktree-specific Git metadata (`<git-dir>/kb-session.json`)
// so `finish` and `abort` only operate on worktrees created by `kb begin` for this repo.
type kbSession struct {
	Version       int    `json:"version"`
	BaseHead      string `json:"base_head"`
	StartedAt     string `json:"started_at"`
	PendingCommit bool   `json:"pending_commit"`
	Area          string `json:"area,omitempty"`
	Summary       string `json:"summary,omitempty"`
	Why           string `json:"why,omitempty"`
	Agent         string `json:"agent,omitempty"`
	// TrailerKeys are the configured trailers the commit was created with; the
	// outgoing commit must still carry them after rebasing.
	TrailerKeys []string `json:"trailer_keys,omitempty"`
	// FastForwardFrom and FastForwardTo record a fast-forward of an uncommitted
	// worktree that is in progress, so an interrupted one can be told apart from a
	// manual or pending commit on the next run (see reconcileFastForward).
	FastForwardFrom string `json:"fast_forward_from,omitempty"`
	FastForwardTo   string `json:"fast_forward_to,omitempty"`
}

func sessionPath(wtPath string) (string, error) {
	gd, err := gitDirPath(wtPath)
	if err != nil {
		return "", err
	}
	return filepath.Join(gd, sessionFileName), nil
}

func writeSession(wtPath string, s kbSession) error {
	p, err := sessionPath(wtPath)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	dir := filepath.Dir(p)
	tmp, err := os.CreateTemp(dir, sessionFileName+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := replaceFile(tmpPath, p); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func readSession(wtPath string) (kbSession, error) {
	var s kbSession
	p, err := sessionPath(wtPath)
	if err != nil {
		return s, err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return s, fmt.Errorf("%s was not created by `kb begin` (missing %s); refusing to touch unmanaged worktree", wtPath, sessionFileName)
		}
		return s, err
	}
	if err := json.Unmarshal(data, &s); err != nil || s.Version != 1 {
		return s, fmt.Errorf("invalid kb session metadata in %s", p)
	}
	return s, nil
}

// ensureOwnedWorktree verifies wtPath is a linked worktree belonging to cfg.RepoDir
// AND registered as a `kb begin` session.
func ensureOwnedWorktree(cfg Config, wtPath string) (kbSession, error) {
	var zero kbSession
	dotGit := filepath.Join(wtPath, ".git")
	info, err := os.Lstat(dotGit)
	if err != nil {
		return zero, fmt.Errorf("%s is not a git worktree: %w", wtPath, err)
	}
	if info.IsDir() {
		return zero, fmt.Errorf("%s is the main repository checkout, not a temporary worktree (use `kb begin <slug>` first)", wtPath)
	}

	repoCommon, err := gitCommonDir(cfg.RepoDir)
	if err != nil {
		return zero, fmt.Errorf("resolve configured repo %s: %w", cfg.RepoDir, err)
	}
	wtCommon, err := gitCommonDir(wtPath)
	if err != nil {
		return zero, fmt.Errorf("resolve worktree %s: %w", wtPath, err)
	}
	if !sameDir(repoCommon, wtCommon) {
		return zero, fmt.Errorf("%s belongs to a different git repository (%s != %s)", wtPath, wtCommon, repoCommon)
	}

	return readSession(wtPath)
}

// SyncResult describes the outcome of Sync.
type SyncResult struct {
	UpToDate bool
	Synced   bool
	Skipped  bool
	OldHash  string
	NewHash  string
	Reason   string
}

// Sync fast-forwards cfg.RepoDir to cfg.Remote/cfg.Branch using a default timeout.
func Sync(cfg Config) (SyncResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), DefaultSyncTimeout)
	defer cancel()
	return SyncContext(ctx, cfg)
}

// SyncContext fast-forwards cfg.RepoDir to cfg.Remote/cfg.Branch if strictly behind, serialized by the sync lock.
func SyncContext(ctx context.Context, cfg Config) (SyncResult, error) {
	var res SyncResult

	localHead, stderr, err := runGitContext(ctx, cfg.RepoDir, nil, "rev-parse", "HEAD")
	if err != nil {
		return res, fmt.Errorf("read local HEAD: %w (%s)", err, strings.TrimSpace(stderr))
	}
	localHead = strings.TrimSpace(localHead)

	// Cheap remote ref check before taking lock or fetching.
	remoteRef := "refs/heads/" + cfg.Branch
	lsOut, lsErr, err := runGitContext(ctx, cfg.RepoDir, nil, "ls-remote", cfg.Remote, remoteRef)
	if err != nil {
		return res, fmt.Errorf("ls-remote %s %s: %w (%s)", cfg.Remote, remoteRef, err, strings.TrimSpace(lsErr))
	}
	remoteHash := parseLsRemoteHash(lsOut)
	if remoteHash != "" && remoteHash == localHead {
		res.UpToDate = true
		res.OldHash = shortHash(localHead)
		res.NewHash = shortHash(localHead)
		return res, nil
	}

	err = withSyncLockContext(ctx, cfg.RepoDir, func() error {
		// Fetch FIRST so a human switching branches during a slow fetch cannot cause
		// `git merge --ff-only` to fast-forward the wrong branch.
		if _, stderr, err := runGitContext(ctx, cfg.RepoDir, nil, "fetch", cfg.Remote, cfg.Branch); err != nil {
			return fmt.Errorf("git fetch %s %s: %w (%s)", cfg.Remote, cfg.Branch, err, strings.TrimSpace(stderr))
		}

		// Verify checked-out branch and HEAD immediately before merging.
		branchOut, _, err := runGitContext(ctx, cfg.RepoDir, nil, "symbolic-ref", "--short", "HEAD")
		if err != nil {
			res.Skipped = true
			res.Reason = "main checkout is on a detached HEAD"
			return nil
		}
		curBranch := strings.TrimSpace(branchOut)
		if curBranch != cfg.Branch {
			res.Skipped = true
			res.Reason = fmt.Sprintf("main checkout is on branch %q instead of %q", curBranch, cfg.Branch)
			return nil
		}

		curHeadOut, _, err := runGitContext(ctx, cfg.RepoDir, nil, "rev-parse", "HEAD")
		if err != nil {
			return err
		}
		curHead := strings.TrimSpace(curHeadOut)

		targetRef := cfg.Remote + "/" + cfg.Branch
		targetOut, stderr, err := runGitContext(ctx, cfg.RepoDir, nil, "rev-parse", targetRef)
		if err != nil {
			return fmt.Errorf("rev-parse %s: %w (%s)", targetRef, err, strings.TrimSpace(stderr))
		}
		targetHash := strings.TrimSpace(targetOut)

		ahead, behind, err := aheadBehind(ctx, cfg.RepoDir, "HEAD", targetRef)
		if err != nil {
			return err
		}
		switch {
		case ahead == 0 && behind == 0:
			res.UpToDate = true
			res.OldHash = shortHash(curHead)
			res.NewHash = shortHash(curHead)
			return nil
		case ahead > 0 && behind == 0:
			res.Skipped = true
			res.OldHash = shortHash(curHead)
			res.NewHash = shortHash(curHead)
			res.Reason = fmt.Sprintf("local %s is %d commit(s) ahead of %s", cfg.Branch, ahead, targetRef)
			return nil
		case ahead > 0 && behind > 0:
			res.Skipped = true
			res.OldHash = shortHash(curHead)
			res.NewHash = shortHash(curHead)
			res.Reason = fmt.Sprintf("local %s has diverged from %s (%d ahead, %d behind)", cfg.Branch, targetRef, ahead, behind)
			return nil
		}

		if _, stderr, err := runGitContext(ctx, cfg.RepoDir, nil, "merge", "--ff-only", targetRef); err != nil {
			res.Skipped = true
			res.OldHash = shortHash(curHead)
			res.NewHash = shortHash(curHead)
			res.Reason = fmt.Sprintf("cannot fast-forward %s (%s)", cfg.RepoDir, firstLine(stderr))
			return nil
		}

		afterHeadOut, _, err := runGitContext(ctx, cfg.RepoDir, nil, "rev-parse", "HEAD")
		if err != nil {
			return err
		}
		afterHead := strings.TrimSpace(afterHeadOut)
		if afterHead == curHead {
			res.UpToDate = true
			res.OldHash = shortHash(curHead)
			res.NewHash = shortHash(afterHead)
			return nil
		}

		res.Synced = true
		res.OldHash = shortHash(curHead)
		res.NewHash = shortHash(targetHash)
		return nil
	})
	return res, err
}

func aheadBehind(ctx context.Context, dir, leftRef, rightRef string) (ahead, behind int, err error) {
	out, stderr, err := runGitContext(ctx, dir, nil, "rev-list", "--left-right", "--count", leftRef+"..."+rightRef)
	if err != nil {
		return 0, 0, fmt.Errorf("git rev-list --left-right --count: %w (%s)", err, strings.TrimSpace(stderr))
	}
	fields := strings.Fields(strings.TrimSpace(out))
	if len(fields) != 2 {
		return 0, 0, fmt.Errorf("unexpected rev-list count output: %q", out)
	}
	ahead, err1 := strconv.Atoi(fields[0])
	behind, err2 := strconv.Atoi(fields[1])
	if err1 != nil || err2 != nil {
		return 0, 0, fmt.Errorf("parse rev-list counts %q: %v %v", out, err1, err2)
	}
	return ahead, behind, nil
}

func parseLsRemoteHash(out string) string {
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 1 {
			return fields[0]
		}
	}
	return ""
}

func shortHash(h string) string {
	if len(h) > 7 {
		return h[:7]
	}
	return h
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return s
}

// Watch runs SyncContext periodically with bounded per-tick timeouts until ctx is cancelled.
func Watch(ctx context.Context, cfg Config, interval time.Duration, out io.Writer) error {
	tickTimeout := DefaultSyncTimeout
	if interval > 4*time.Second && interval-2*time.Second < tickTimeout {
		tickTimeout = interval - 2*time.Second
	}
	if tickTimeout < 5*time.Second {
		tickTimeout = 5 * time.Second
	}

	logOnce := func() {
		tickCtx, cancel := context.WithTimeout(ctx, tickTimeout)
		defer cancel()
		res, err := SyncContext(tickCtx, cfg)
		ts := time.Now().Format("2006-01-02 15:04:05")
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			fmt.Fprintf(out, "%s error: %v\n", ts, err)
			return
		}
		if res.Synced {
			fmt.Fprintf(out, "%s synced %s..%s\n", ts, res.OldHash, res.NewHash)
		} else if res.Skipped {
			fmt.Fprintf(out, "%s skipped: %s\n", ts, res.Reason)
		}
	}

	logOnce()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			logOnce()
		}
	}
}

var slugBadRE = regexp.MustCompile(`[^a-z0-9-]+`)

func sanitizeSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = slugBadRE.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 40 {
		s = strings.TrimRight(s[:40], "-")
	}
	if s == "" {
		return "edit"
	}
	return s
}

func randomHex(nBytes int) string {
	buf := make([]byte, nBytes)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

// Begin fetches remote/branch (serialized) and creates a registered detached worktree under cfg.WorktreesDir.
func Begin(cfg Config, slug string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), DefaultGitTimeout)
	defer cancel()
	if err := fetchRemoteLocked(ctx, cfg); err != nil {
		return "", err
	}
	if err := os.MkdirAll(cfg.WorktreesDir, 0755); err != nil {
		return "", fmt.Errorf("mkdir %s: %w", cfg.WorktreesDir, err)
	}

	name := fmt.Sprintf("edit-%s-%s", sanitizeSlug(slug), randomHex(3))
	wtPath := filepath.ToSlash(filepath.Join(cfg.WorktreesDir, name))
	ref := cfg.Remote + "/" + cfg.Branch

	if _, stderr, err := runGit(cfg.RepoDir, "worktree", "add", "--detach", wtPath, ref); err != nil {
		return "", fmt.Errorf("git worktree add: %w (%s)", err, strings.TrimSpace(stderr))
	}

	baseOut, _, _ := runGit(wtPath, "rev-parse", "HEAD")
	if err := writeSession(wtPath, kbSession{
		Version:   1,
		BaseHead:  strings.TrimSpace(baseOut),
		StartedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		_, _, _ = runGit(cfg.RepoDir, "worktree", "remove", "--force", wtPath)
		return "", fmt.Errorf("write session metadata: %w", err)
	}
	return wtPath, nil
}

// Abort removes a temporary `kb begin` worktree belonging to cfg.RepoDir without pushing.
func Abort(cfg Config, wtPath string) error {
	wtPath, err := config.AbsPath(wtPath)
	if err != nil {
		return err
	}
	if _, err := ensureOwnedWorktree(cfg, wtPath); err != nil {
		return err
	}
	if _, stderr, err := runGit(cfg.RepoDir, "worktree", "remove", "--force", wtPath); err != nil {
		return fmt.Errorf("git worktree remove: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return nil
}

// FinishOptions holds parameters for kb finish.
type FinishOptions struct {
	Worktree string
	Area     string
	Summary  string
	Why      string
	Agent    string
	Continue bool
}

// FinishResult reports the pushed commit (or upstream no-op) and local sync outcome.
type FinishResult struct {
	CommitHash     string
	Subject        string
	AlreadyApplied bool
	SyncResult     SyncResult
	SyncErr        error
}

// ValidationError bundles deterministic guardrail failures.
type ValidationError struct {
	Issues []check.Issue
	Hint   string
}

func (e *ValidationError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "validation failed (%d issue(s)):\n", len(e.Issues))
	for _, iss := range e.Issues {
		fmt.Fprintf(&b, "  - %s\n", iss.String())
	}
	if e.Hint != "" {
		fmt.Fprintf(&b, "%s\n", e.Hint)
	}
	return strings.TrimRight(b.String(), "\n")
}

// RebaseConflictError signals a real merge conflict during rebase.
type RebaseConflictError struct {
	Worktree string
	Files    []string
}

func (e *RebaseConflictError) Error() string {
	return fmt.Sprintf(
		"rebase conflict in %s (%s).\nResolve the conflict markers, stage the resolved files with `git -C %s add ...`, then run:\n  kb finish --continue %s",
		e.Worktree, strings.Join(e.Files, ", "), e.Worktree, e.Worktree,
	)
}

// Finish validates, commits, rebases/re-validates/pushes to remote/branch, cleans up the worktree, and syncs local RepoDir.
func Finish(cfg Config, opts FinishOptions) (FinishResult, error) {
	var res FinishResult

	wtPath, err := config.AbsPath(opts.Worktree)
	if err != nil {
		return res, err
	}
	session, err := ensureOwnedWorktree(cfg, wtPath)
	if err != nil {
		return res, err
	}
	if _, err := reconcileFastForward(wtPath, &session); err != nil {
		return res, err
	}

	if opts.Continue {
		return finishContinue(cfg, wtPath, session)
	}

	if isRebaseInProgress(wtPath) {
		return res, fmt.Errorf("a rebase is already in progress in %s; resolve conflicts and run `kb finish --continue %s`", wtPath, wtPath)
	}

	curHeadOut, _, err := runGit(wtPath, "rev-parse", "HEAD")
	if err != nil {
		return res, fmt.Errorf("read worktree HEAD: %w", err)
	}
	curHead := strings.TrimSpace(curHeadOut)

	// Reconcile pending session state:
	// - If PendingCommit is set AND HEAD already moved beyond BaseHead, the commit was created; require --continue.
	// - If PendingCommit is set BUT HEAD == BaseHead, a prior finish crashed before creating the commit; allow retrying finish.
	// - If PendingCommit is false AND HEAD moved ahead of BaseHead, refuse unmanaged manual commits.
	if session.PendingCommit {
		if session.BaseHead == "" || curHead != session.BaseHead {
			return res, fmt.Errorf("worktree %s already has a pending commit from an earlier `kb finish`; fix any reported issues and run `kb finish --continue %s` (or `kb abort %s` to discard)", wtPath, wtPath, wtPath)
		}
	} else if session.BaseHead != "" {
		ahead, _, err := aheadBehind(context.Background(), wtPath, "HEAD", session.BaseHead)
		if err == nil && ahead > 0 {
			return res, fmt.Errorf("worktree %s has %d manual commit(s) not created by `kb finish`; leave changes uncommitted and let `kb finish` create the commit", wtPath, ahead)
		}
	}

	// Bring the uncommitted edit up to the latest upstream first, so it is checked against
	// the wiki (and the .kb.json rules) it will actually land on, not the snapshot from
	// `kb begin`. If the fast-forward isn't possible (for example local edits overlap
	// upstream changes), validate as-is; the rebase after committing handles the rest.
	if !session.PendingCommit && (session.BaseHead == "" || curHead == session.BaseHead) {
		newHead, err := fastForwardUncommitted(cfg, wtPath, curHead, &session)
		if err != nil {
			return res, err
		}
		curHead = newHead
	}

	wcfg, err := cfg.WikiConfig(wtPath)
	if err != nil {
		return res, err
	}

	// Preflight file safety (symlinks, non-regular files, size limit, secrets) BEFORE `git add -A`
	// so rejected large files or credentials are never hashed into `.git/objects`.
	safetyIssues, err := check.CheckFileSafety(wtPath, wcfg)
	if err != nil {
		return res, err
	}
	retryHint := fmt.Sprintf("Nothing was committed; the worktree is still at %s. Fix the issues and run `kb finish %s --area ... --summary ... --why ... --agent ...` again.", wtPath, wtPath)
	if len(safetyIssues) > 0 {
		return res, &ValidationError{Issues: safetyIssues, Hint: retryHint}
	}

	// Stage all changes.
	if _, stderr, err := runGit(wtPath, "add", "-A"); err != nil {
		return res, fmt.Errorf("git add -A: %w (%s)", err, strings.TrimSpace(stderr))
	}

	staged, err := stagedFiles(wtPath)
	if err != nil {
		return res, err
	}

	// 1. Validate commit metadata, strict area scope, and required attribution trailers.
	commitIssues, err := check.ValidateCommit(wtPath, wcfg, opts.Area, opts.Summary, opts.Why, staged)
	if err != nil {
		return res, err
	}

	trailers, trailerIssues := collectTrailers(opts.Agent, cfg.UserTrailers, os.Getenv)
	commitIssues = append(commitIssues, trailerIssues...)

	// 2. Validate repo structure, links, Markdown hygiene, naming, file types, size, and secrets.
	repoIssues, err := check.CheckRepo(wtPath, wcfg)
	if err != nil {
		return res, err
	}

	allIssues := append(commitIssues, repoIssues...)
	if len(allIssues) > 0 {
		return res, &ValidationError{Issues: allIssues, Hint: retryHint}
	}

	// 3. Atomically persist pending session BEFORE committing so a crash between commit and push
	// always reconciles cleanly on retry.
	area := strings.TrimSpace(opts.Area)
	summary := strings.TrimSpace(opts.Summary)
	why := strings.TrimSpace(opts.Why)
	agent := resolveAgent(opts.Agent)
	subject := area + ": " + summary
	msg := formatCommitMessage(subject, why, trailers)

	session.PendingCommit = true
	session.Area = area
	session.Summary = summary
	session.Why = why
	session.Agent = agent
	session.TrailerKeys = nil
	for _, t := range trailers {
		if k, _, ok := parseTrailerLine(t); ok && !strings.EqualFold(k, "Agent") {
			session.TrailerKeys = append(session.TrailerKeys, k)
		}
	}
	if err := writeSession(wtPath, session); err != nil {
		return res, fmt.Errorf("record pending commit session: %w", err)
	}

	if _, stderr, err := runGit(wtPath, "commit", "-m", msg); err != nil {
		// Leave session.PendingCommit intact: git may have created the commit before
		// a post-commit hook or timeout errored. Reconciliation on retry inspects whether HEAD moved.
		afterHeadOut, _, headErr := runGit(wtPath, "rev-parse", "HEAD")
		if headErr == nil && strings.TrimSpace(afterHeadOut) != curHead {
			return res, fmt.Errorf("git commit returned an error after creating the commit: %w (%s) (retry with `kb finish --continue %s`)", err, strings.TrimSpace(stderr), wtPath)
		}
		return res, fmt.Errorf("git commit: %w (%s)", err, strings.TrimSpace(stderr))
	}

	return rebasePushCleanup(cfg, wtPath, session)
}

// fastForwardUncommitted fetches upstream and, when the worktree's HEAD is strictly behind
// it and no local edit touches a path upstream changed, fast-forwards HEAD while keeping
// the uncommitted edits. It returns the resulting HEAD. Overlapping edits are left alone
// on purpose: Git would silently undo a local deletion or rename of a file upstream
// modified, and an edit upstream already made would vanish before the "already applied"
// check could see it. Those cases go through commit and rebase instead.
func fastForwardUncommitted(cfg Config, wtPath, curHead string, session *kbSession) (string, error) {
	fetchCtx, cancel := context.WithTimeout(context.Background(), DefaultGitTimeout)
	err := fetchRemoteLocked(fetchCtx, cfg)
	cancel()
	if err != nil {
		return curHead, err
	}
	targetRef := cfg.Remote + "/" + cfg.Branch
	targetOut, stderr, err := runGit(wtPath, "rev-parse", "--verify", targetRef+"^{commit}")
	if err != nil {
		return curHead, fmt.Errorf("rev-parse %s: %w (%s)", targetRef, err, strings.TrimSpace(stderr))
	}
	target := strings.TrimSpace(targetOut)
	if target == curHead {
		return curHead, nil
	}
	if _, _, err := runGit(wtPath, "merge-base", "--is-ancestor", curHead, target); err != nil {
		return curHead, nil // not strictly behind
	}
	overlap, err := localEditsOverlap(wtPath, curHead, target)
	if err != nil || overlap {
		return curHead, err
	}

	session.FastForwardFrom = curHead
	session.FastForwardTo = target
	if err := writeSession(wtPath, *session); err != nil {
		return curHead, fmt.Errorf("record fast-forward: %w", err)
	}
	// The result is judged by where HEAD ends up, not by the exit code: a failing
	// post-merge hook or a timeout can report an error after HEAD has moved.
	_, _, _ = runGit(wtPath, "merge", "--ff-only", "--quiet", target)
	return reconcileFastForward(wtPath, session)
}

// localEditsOverlap reports whether any path with uncommitted changes in the worktree
// (staged, unstaged or untracked) is also changed between from and to.
func localEditsOverlap(wtPath, from, to string) (bool, error) {
	upOut, stderr, err := runGit(wtPath, "diff", "--name-only", "-z", "--no-renames", from, to)
	if err != nil {
		return false, fmt.Errorf("git diff %s %s: %w (%s)", from, to, err, strings.TrimSpace(stderr))
	}
	upstream := map[string]bool{}
	for _, p := range strings.Split(upOut, "\x00") {
		if p != "" {
			upstream[p] = true
		}
	}
	stOut, stderr, err := runGit(wtPath, "status", "--porcelain=v1", "-z", "-uall", "--no-renames")
	if err != nil {
		return false, fmt.Errorf("git status: %w (%s)", err, strings.TrimSpace(stderr))
	}
	for _, rec := range strings.Split(stOut, "\x00") {
		if len(rec) > 3 && upstream[rec[3:]] {
			return true, nil
		}
	}
	return false, nil
}

// reconcileFastForward finishes the bookkeeping for a fast-forward recorded in the
// session, whether it just ran or an earlier run was interrupted. It returns HEAD.
func reconcileFastForward(wtPath string, session *kbSession) (string, error) {
	headOut, stderr, err := runGit(wtPath, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("read worktree HEAD: %w (%s)", err, strings.TrimSpace(stderr))
	}
	head := strings.TrimSpace(headOut)
	if session.FastForwardTo == "" {
		return head, nil
	}
	switch head {
	case session.FastForwardTo:
		session.BaseHead = head
	case session.FastForwardFrom:
		// The fast-forward didn't happen; nothing moved.
	default:
		return head, fmt.Errorf("worktree %s is at %s, but an interrupted fast-forward from %s to %s was recorded; inspect it, or run `kb abort %s`", wtPath, shortHash(head), shortHash(session.FastForwardFrom), shortHash(session.FastForwardTo), wtPath)
	}
	session.FastForwardFrom, session.FastForwardTo = "", ""
	if err := writeSession(wtPath, *session); err != nil {
		return head, fmt.Errorf("record fast-forward result: %w", err)
	}
	return head, nil
}

func finishContinue(cfg Config, wtPath string, session kbSession) (FinishResult, error) {
	var res FinishResult

	if !session.PendingCommit {
		return res, fmt.Errorf("no pending `kb finish` commit in %s; run `kb finish %s --area ... --summary ... --why ... --agent ...` first", wtPath, wtPath)
	}

	if isRebaseInProgress(wtPath) {
		unmerged, err := unmergedFiles(wtPath)
		if err != nil {
			return res, err
		}
		if len(unmerged) > 0 {
			return res, fmt.Errorf("unresolved conflict files remain: %s (stage them with `git -C %s add` first)", strings.Join(unmerged, ", "), wtPath)
		}

		// Validate the resolved tree and staged scope BEFORE ending the rebase so bad edits stay inside the rebase.
		staged, err := stagedFiles(wtPath)
		if err != nil {
			return res, err
		}
		wcfg, err := cfg.WikiConfig(wtPath)
		if err != nil {
			return res, err
		}
		var allIssues []check.Issue
		if len(staged) > 0 {
			commitIssues, err := check.ValidateCommit(wtPath, wcfg, session.Area, session.Summary, session.Why, staged)
			if err != nil {
				return res, err
			}
			allIssues = append(allIssues, commitIssues...)
		}
		repoIssues, err := check.CheckRepo(wtPath, wcfg)
		if err != nil {
			return res, err
		}
		allIssues = append(allIssues, repoIssues...)
		if len(allIssues) > 0 {
			return res, &ValidationError{
				Issues: allIssues,
				Hint:   fmt.Sprintf("Fix the issues in %s, stage with `git -C %s add -A`, then re-run `kb finish --continue %s`.", wtPath, wtPath, wtPath),
			}
		}

		if _, stderr, err := runGitEnv(wtPath, []string{"GIT_EDITOR=:"}, "rebase", "--continue"); err != nil {
			if files, _ := unmergedFiles(wtPath); len(files) > 0 {
				return res, &RebaseConflictError{Worktree: wtPath, Files: files}
			}
			return res, fmt.Errorf("git rebase --continue: %w (%s)", err, strings.TrimSpace(stderr))
		}
	} else {
		// If a prior finish was interrupted after writing session metadata but before creating the commit,
		// direct the caller back to ordinary `kb finish`.
		curHeadOut, _, err := runGit(wtPath, "rev-parse", "HEAD")
		if err != nil {
			return res, err
		}
		if session.BaseHead != "" && strings.TrimSpace(curHeadOut) == session.BaseHead {
			return res, fmt.Errorf("interrupted before commit was created in %s; re-run `kb finish %s --area ... --summary ... --why ... --agent ...`", wtPath, wtPath)
		}

		// Check if the caller edited files to fix a post-rebase validation failure; if so, preflight and amend HEAD.
		dirty, err := hasWorkingTreeChanges(wtPath)
		if err != nil {
			return res, err
		}
		if dirty {
			wcfg, err := cfg.WikiConfig(wtPath)
			if err != nil {
				return res, err
			}
			safetyIssues, err := check.CheckFileSafety(wtPath, wcfg)
			if err != nil {
				return res, err
			}
			if len(safetyIssues) > 0 {
				return res, &ValidationError{
					Issues: safetyIssues,
					Hint:   fmt.Sprintf("Fix the issues in %s and re-run `kb finish --continue %s`.", wtPath, wtPath),
				}
			}
			if _, stderr, err := runGit(wtPath, "add", "-A"); err != nil {
				return res, fmt.Errorf("git add -A: %w (%s)", err, strings.TrimSpace(stderr))
			}
			combined, err := diffAgainstParent(wtPath, "HEAD~1")
			if err != nil {
				return res, err
			}
			commitIssues, err := check.ValidateCommit(wtPath, wcfg, session.Area, session.Summary, session.Why, combined)
			if err != nil {
				return res, err
			}
			repoIssues, err := check.CheckRepo(wtPath, wcfg)
			if err != nil {
				return res, err
			}
			allIssues := append(commitIssues, repoIssues...)
			if len(allIssues) > 0 {
				return res, &ValidationError{
					Issues: allIssues,
					Hint:   fmt.Sprintf("Fix the issues in %s and re-run `kb finish --continue %s`.", wtPath, wtPath),
				}
			}
			if _, stderr, err := runGit(wtPath, "commit", "--amend", "--no-edit"); err != nil {
				return res, fmt.Errorf("git commit --amend: %w (%s)", err, strings.TrimSpace(stderr))
			}
		}
	}

	return rebasePushCleanup(cfg, wtPath, session)
}

func rebasePushCleanup(cfg Config, wtPath string, session kbSession) (FinishResult, error) {
	var res FinishResult
	targetRef := cfg.Remote + "/" + cfg.Branch
	pushSpec := "HEAD:refs/heads/" + cfg.Branch

	var lastPushErr string
	pushed := false

	for attempt := 0; attempt < MaxPushRetries; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), DefaultGitTimeout)
		fetchErr := fetchRemoteLocked(ctx, cfg)
		cancel()
		if fetchErr != nil {
			return res, fmt.Errorf("%w (commit preserved in %s; retry with `kb finish --continue %s`)", fetchErr, wtPath, wtPath)
		}

		// Use --reapply-cherry-picks so a commit whose patch appeared earlier in upstream history
		// and was later reverted is still applied against the current tip rather than silently dropped.
		// Genuine no-ops against the current tip still become empty and are dropped cleanly.
		if _, stderr, err := runGit(wtPath, "rebase", "--reapply-cherry-picks", targetRef); err != nil {
			if files, _ := unmergedFiles(wtPath); len(files) > 0 {
				return res, &RebaseConflictError{Worktree: wtPath, Files: files}
			}
			return res, fmt.Errorf("git rebase %s: %w (%s) (commit preserved in %s; retry with `kb finish --continue %s`)", targetRef, err, strings.TrimSpace(stderr), wtPath, wtPath)
		}

		// Verify outgoing commit count after rebase.
		outgoingCount, err := revListCount(wtPath, targetRef+"..HEAD")
		if err != nil {
			return res, err
		}
		if outgoingCount == 0 {
			// Rebase dropped our commit because an identical change was already pushed upstream.
			if _, stderr, err := runGit(cfg.RepoDir, "worktree", "remove", wtPath); err != nil {
				return res, fmt.Errorf("change already applied upstream, but failed to remove worktree %s: %w (%s)", wtPath, err, strings.TrimSpace(stderr))
			}
			syncRes, syncErr := Sync(cfg)
			return FinishResult{
				AlreadyApplied: true,
				SyncResult:     syncRes,
				SyncErr:        syncErr,
			}, nil
		}
		if outgoingCount > 1 {
			return res, fmt.Errorf("refusing to push %d outgoing commits from %s (expected 1); inspect history or run `kb abort %s`", outgoingCount, wtPath, wtPath)
		}

		// Ensure working tree is clean and the exact post-rebase tree & commit pass every guardrail before pushing.
		dirty, err := hasWorkingTreeChanges(wtPath)
		if err != nil {
			return res, err
		}
		if dirty {
			return res, fmt.Errorf("worktree %s has uncommitted changes; run `kb finish --continue %s` to fold and validate them", wtPath, wtPath)
		}

		if err := validateOutgoingCommit(cfg, wtPath, session); err != nil {
			return res, err
		}

		_, pushErr, err := runGit(wtPath, "push", cfg.Remote, pushSpec)
		if err == nil {
			pushed = true
			break
		}
		if isNonFastForward(pushErr) {
			lastPushErr = strings.TrimSpace(pushErr)
			continue
		}
		return res, fmt.Errorf("git push %s %s: %w (%s) (commit preserved in %s; retry with `kb finish --continue %s`)", cfg.Remote, pushSpec, err, strings.TrimSpace(pushErr), wtPath, wtPath)
	}
	if !pushed {
		return res, fmt.Errorf("failed to push after %d concurrent-rebase retries (%s); commit preserved in %s, retry with `kb finish --continue %s`", MaxPushRetries, firstLine(lastPushErr), wtPath, wtPath)
	}

	headOut, _, _ := runGit(wtPath, "rev-parse", "--short", "HEAD")
	subjOut, _, _ := runGit(wtPath, "log", "-1", "--format=%s")
	res.CommitHash = strings.TrimSpace(headOut)
	res.Subject = strings.TrimSpace(subjOut)

	if _, stderr, err := runGit(cfg.RepoDir, "worktree", "remove", wtPath); err != nil {
		return res, fmt.Errorf("pushed %s, but failed to remove worktree %s: %w (%s)", res.CommitHash, wtPath, err, strings.TrimSpace(stderr))
	}

	syncRes, syncErr := Sync(cfg)
	res.SyncResult = syncRes
	res.SyncErr = syncErr
	return res, nil
}

// validateOutgoingCommit validates the exact commit at HEAD (message, area/scope of its actual diff,
// the trailers it was created with, and full repo CheckRepo on the post-rebase tree) right before `git push`.
// Trailers are checked against the session rather than the current environment, so a
// `kb finish --continue` from another shell is judged by the rules the commit was made under.
func validateOutgoingCommit(cfg Config, wtPath string, session kbSession) error {
	wcfg, err := committedWikiConfig(wtPath)
	if err != nil {
		return err
	}
	commitFiles, err := headCommitFiles(wtPath)
	if err != nil {
		return err
	}
	rawMsg, stderr, err := runGit(wtPath, "log", "-1", "--format=%B")
	if err != nil {
		return fmt.Errorf("read HEAD commit message: %w (%s)", err, strings.TrimSpace(stderr))
	}

	subj, body, trailers := parseFullCommitMessage(rawMsg)
	area, summary, ok := strings.Cut(subj, ": ")
	if !ok {
		return &ValidationError{
			Issues: []check.Issue{{Category: "commit", Message: fmt.Sprintf("outgoing subject %q is missing '<area>: <Summary>' prefix", subj)}},
			Hint:   fmt.Sprintf("Worktree preserved at %s.", wtPath),
		}
	}

	var allIssues []check.Issue
	commitIssues, err := check.ValidateCommit(wtPath, wcfg, area, summary, body, commitFiles)
	if err != nil {
		return err
	}
	allIssues = append(allIssues, commitIssues...)

	for _, k := range append([]string{"Agent"}, session.TrailerKeys...) {
		if trailerValue(trailers, k) == "" {
			allIssues = append(allIssues, check.Issue{Category: "commit", Message: fmt.Sprintf("outgoing commit is missing its %s trailer", k)})
		}
	}

	repoIssues, err := check.CheckRepo(wtPath, wcfg)
	if err != nil {
		return err
	}
	allIssues = append(allIssues, repoIssues...)

	if len(allIssues) > 0 {
		return &ValidationError{
			Issues: allIssues,
			Hint:   fmt.Sprintf("Fix the issues in %s and run `kb finish --continue %s`.", wtPath, wtPath),
		}
	}
	return nil
}

// committedWikiConfig loads the rules from .kb.json as committed at HEAD (defaults if it
// isn't there), so local index tricks such as skip-worktree can't make the outgoing
// commit pass under rules it doesn't contain.
func committedWikiConfig(wtPath string) (config.Wiki, error) {
	out, stderr, err := runGit(wtPath, "ls-tree", "HEAD", "--", config.FileName)
	if err != nil {
		return config.Wiki{}, fmt.Errorf("git ls-tree HEAD %s: %w (%s)", config.FileName, err, strings.TrimSpace(stderr))
	}
	// Output is "<mode> <type> <object>\t<path>", or empty if the file isn't committed.
	fields := strings.Fields(out)
	if len(fields) == 0 {
		return config.DefaultWiki(), nil
	}
	if len(fields) < 2 || fields[1] != "blob" || (fields[0] != "100644" && fields[0] != "100755") {
		return config.Wiki{}, fmt.Errorf("committed %s must be a regular file", config.FileName)
	}
	data, stderr, err := runGit(wtPath, "show", "HEAD:"+config.FileName)
	if err != nil {
		return config.Wiki{}, fmt.Errorf("git show HEAD:%s: %w (%s)", config.FileName, err, strings.TrimSpace(stderr))
	}
	return config.ParseWiki([]byte(data), "HEAD:"+config.FileName)
}

func parseFullCommitMessage(raw string) (subject, body string, trailers map[string]string) {
	raw = strings.ReplaceAll(strings.TrimSpace(raw), "\r\n", "\n")
	firstNL := strings.IndexByte(raw, '\n')
	if firstNL < 0 {
		return raw, "", map[string]string{}
	}
	subject = strings.TrimSpace(raw[:firstNL])
	rest := strings.TrimSpace(raw[firstNL+1:])
	body, trailers = splitBodyAndTrailerBlock(rest)
	return subject, body, trailers
}

// splitBodyAndTrailerBlock parses trailers ONLY from the final blank-line-separated paragraph
// when every line in that final paragraph is a recognized trailer, preserving preceding prose verbatim.
func splitBodyAndTrailerBlock(rest string) (body string, trailers map[string]string) {
	trailers = make(map[string]string)
	rest = strings.ReplaceAll(strings.TrimSpace(rest), "\r\n", "\n")
	if rest == "" {
		return "", trailers
	}

	// Split into paragraphs on one or more blank lines.
	var blocks []string
	var cur []string
	for _, line := range strings.Split(rest, "\n") {
		if strings.TrimSpace(line) == "" {
			if len(cur) > 0 {
				blocks = append(blocks, strings.Join(cur, "\n"))
				cur = nil
			}
			continue
		}
		cur = append(cur, line)
	}
	if len(cur) > 0 {
		blocks = append(blocks, strings.Join(cur, "\n"))
	}
	if len(blocks) == 0 {
		return "", trailers
	}

	lastLines := strings.Split(blocks[len(blocks)-1], "\n")
	parsed := make(map[string]string, len(lastLines))
	allTrailers := true
	for _, line := range lastLines {
		k, v, ok := parseTrailerLine(line)
		if !ok {
			allTrailers = false
			break
		}
		parsed[k] = v
	}
	if allTrailers && len(parsed) > 0 {
		trailers = parsed
		body = strings.TrimSpace(strings.Join(blocks[:len(blocks)-1], "\n\n"))
		return body, trailers
	}
	return rest, trailers
}

// trailerValue looks up a trailer by key, ignoring case as Git does.
func trailerValue(trailers map[string]string, key string) string {
	if v, ok := trailers[key]; ok {
		return v
	}
	for k, v := range trailers {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

var trailerLineRE = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9-]*):[ \t]*(\S.*)$`)

// parseTrailerLine parses a "Key: value" Git trailer line. Keys are returned in the
// spelling they have in the commit.
func parseTrailerLine(line string) (key, val string, ok bool) {
	m := trailerLineRE.FindStringSubmatch(line)
	if m == nil {
		return "", "", false
	}
	return m[1], strings.TrimSpace(m[2]), true
}

func isNonFastForward(stderr string) bool {
	s := strings.ToLower(stderr)
	return strings.Contains(s, "non-fast-forward") ||
		strings.Contains(s, "fetch first") ||
		strings.Contains(s, "cannot lock ref") ||
		strings.Contains(s, "[rejected]")
}

func revListCount(dir, revRange string) (int, error) {
	out, stderr, err := runGit(dir, "rev-list", "--count", revRange)
	if err != nil {
		return 0, fmt.Errorf("git rev-list --count %s: %w (%s)", revRange, err, strings.TrimSpace(stderr))
	}
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 0, fmt.Errorf("parse rev-list count %q: %w", out, err)
	}
	return n, nil
}

func hasWorkingTreeChanges(dir string) (bool, error) {
	out, stderr, err := runGit(dir, "status", "--porcelain=v1")
	if err != nil {
		return false, fmt.Errorf("git status: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return strings.TrimSpace(out) != "", nil
}

func isRebaseInProgress(wtPath string) bool {
	gd, err := gitDirPath(wtPath)
	if err != nil {
		return false
	}
	for _, marker := range []string{"rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(gd, marker)); err == nil {
			return true
		}
	}
	return false
}

func unmergedFiles(wtPath string) ([]string, error) {
	out, stderr, err := runGit(wtPath, "diff", "--name-only", "--diff-filter=U")
	if err != nil {
		return nil, fmt.Errorf("git diff unmerged: %w (%s)", err, strings.TrimSpace(stderr))
	}
	var files []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line != "" {
			files = append(files, line)
		}
	}
	return files, nil
}

func stagedFiles(wtPath string) ([]check.StagedFile, error) {
	out, stderr, err := runGit(wtPath, "diff", "--cached", "--name-status", "-M", "-z")
	if err != nil {
		return nil, fmt.Errorf("git diff --cached: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return parseNameStatusZ(out), nil
}

func diffAgainstParent(wtPath, parent string) ([]check.StagedFile, error) {
	out, stderr, err := runGit(wtPath, "diff", "--cached", "--name-status", "-M", "-z", parent)
	if err != nil {
		return nil, fmt.Errorf("git diff --cached %s: %w (%s)", parent, err, strings.TrimSpace(stderr))
	}
	return parseNameStatusZ(out), nil
}

func headCommitFiles(wtPath string) ([]check.StagedFile, error) {
	out, stderr, err := runGit(wtPath, "diff-tree", "--no-commit-id", "--name-status", "-M", "-r", "-z", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("git diff-tree HEAD: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return parseNameStatusZ(out), nil
}

func parseNameStatusZ(out string) []check.StagedFile {
	if out == "" {
		return nil
	}
	tokens := strings.Split(out, "\x00")
	var files []check.StagedFile
	for i := 0; i < len(tokens); {
		st := tokens[i]
		if st == "" {
			i++
			continue
		}
		code := string(st[0])
		if code == "R" || code == "C" {
			if i+2 >= len(tokens) {
				break
			}
			files = append(files, check.StagedFile{
				Status: code,
				Old:    filepath.ToSlash(tokens[i+1]),
				Path:   filepath.ToSlash(tokens[i+2]),
			})
			i += 3
		} else {
			if i+1 >= len(tokens) {
				break
			}
			files = append(files, check.StagedFile{
				Status: code,
				Path:   filepath.ToSlash(tokens[i+1]),
			})
			i += 2
		}
	}
	return files
}

func resolveAgent(agentFlag string) string {
	agent := strings.TrimSpace(agentFlag)
	if agent == "" {
		agent = strings.TrimSpace(os.Getenv("KB_AGENT"))
	}
	return agent
}

// collectTrailers builds the configured trailers plus the required Agent trailer.
func collectTrailers(agentFlag string, specs []config.Trailer, getenv func(string) string) ([]string, []check.Issue) {
	var trailers []string
	var issues []check.Issue

	for _, t := range specs {
		if !t.Applies(getenv) {
			continue
		}
		val, err := t.Resolve(getenv)
		if val != "" {
			trailers = append(trailers, t.Key+": "+val)
			continue
		}
		if !t.Required {
			continue
		}
		msg := fmt.Sprintf("required %s trailer has no value", t.Key)
		var sources []string
		if t.Env != "" {
			sources = append(sources, "$"+t.Env+" is empty")
		}
		if err != nil {
			sources = append(sources, err.Error())
		} else if len(t.Command) > 0 {
			sources = append(sources, "command printed nothing")
		}
		if len(sources) > 0 {
			msg += " (" + strings.Join(sources, "; ") + ")"
		}
		issues = append(issues, check.Issue{Category: "commit", Message: msg})
	}

	agent := resolveAgent(agentFlag)
	if agent == "" {
		issues = append(issues, check.Issue{
			Category: "commit",
			Message:  "--agent (or KB_AGENT) is required for work-log attribution (e.g. --agent 'Claude Code' or --agent 'human')",
		})
	} else if strings.ContainsAny(agent, "\r\n") {
		issues = append(issues, check.Issue{Category: "commit", Message: "--agent must be a single line"})
	} else {
		trailers = append(trailers, "Agent: "+agent)
	}

	return trailers, issues
}

func formatCommitMessage(subject, why string, trailers []string) string {
	var b strings.Builder
	b.WriteString(subject)
	b.WriteString("\n\n")
	b.WriteString(why)
	b.WriteString("\n")
	if len(trailers) > 0 {
		b.WriteString("\n")
		for _, t := range trailers {
			b.WriteString(t)
			b.WriteString("\n")
		}
	}
	return b.String()
}

// LogOptions filters work-log output.
type LogOptions struct {
	Since string
	Area  string
	// Trailers keeps only entries whose trailers match every key/value pair
	// (keys compare case-insensitively).
	Trailers map[string]string
	Limit    int
}

// LogEntry represents a parsed commit in the work log.
type LogEntry struct {
	Hash     string
	Date     string
	Subject  string
	Body     string
	Agent    string
	Trailers map[string]string
}

// Trailer returns a trailer value by key, compared case-insensitively.
func (e LogEntry) Trailer(key string) string { return trailerValue(e.Trailers, key) }

// Log reads commits from remote/branch (or HEAD) and filters by area/trailers/since.
func Log(cfg Config, opts LogOptions) ([]LogEntry, error) {
	ref := cfg.Remote + "/" + cfg.Branch
	if _, _, err := runGit(cfg.RepoDir, "rev-parse", "--verify", ref); err != nil {
		ref = "HEAD"
	}

	args := []string{
		"log", ref,
		"--format=%h%x1f%cs%x1f%s%x1f%b%x1e",
	}
	if opts.Since != "" {
		args = append(args, "--since="+opts.Since)
	}
	if opts.Limit > 0 && opts.Area == "" && len(opts.Trailers) == 0 {
		args = append(args, fmt.Sprintf("-n%d", opts.Limit))
	}

	out, stderr, err := runGit(cfg.RepoDir, args...)
	if err != nil {
		return nil, fmt.Errorf("git log: %w (%s)", err, strings.TrimSpace(stderr))
	}

	var entries []LogEntry
	for _, rec := range strings.Split(out, "\x1e") {
		rec = strings.TrimSpace(rec)
		if rec == "" {
			continue
		}
		fields := strings.Split(rec, "\x1f")
		if len(fields) < 4 {
			continue
		}
		entry := LogEntry{
			Hash:    strings.TrimSpace(fields[0]),
			Date:    strings.TrimSpace(fields[1]),
			Subject: strings.TrimSpace(fields[2]),
		}
		entry.Body, entry.Trailers = splitBodyAndTrailerBlock(fields[3])
		entry.Agent = entry.Trailer("Agent")
		if entry.Agent == "" {
			entry.Agent = entry.Trailer("Co-Authored-By")
		}

		if opts.Area != "" && !subjectMatchesArea(entry.Subject, opts.Area) {
			continue
		}
		if !trailersMatch(entry, opts.Trailers) {
			continue
		}
		entries = append(entries, entry)
		if opts.Limit > 0 && len(entries) >= opts.Limit {
			break
		}
	}
	return entries, nil
}

func trailersMatch(e LogEntry, want map[string]string) bool {
	for k, v := range want {
		if e.Trailer(k) != v {
			return false
		}
	}
	return true
}

func subjectMatchesArea(subject, area string) bool {
	idx := strings.Index(subject, ": ")
	if idx <= 0 {
		return false
	}
	prefix := subject[:idx]
	return prefix == area || strings.HasPrefix(prefix, area+"/")
}
