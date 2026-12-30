package repo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spachava753/kb-cli/internal/config"
)

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test User",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test User",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func writeTestFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func clearSessionEnv(t *testing.T) {
	t.Helper()
	t.Setenv("TEST_SESSION_ID", "")
	t.Setenv("TEST_PROJECT_ID", "")
	t.Setenv("TEST_SESSION_TITLE", "")
	t.Setenv("KB_AGENT", "")
}

// testWikiConfig gives the test wiki closed root scopes for tasks.md and root meta files,
// and lets tasks.md ride along with folder commits.
const testWikiConfig = `{
  "root_scopes": {
    "tasks": ["tasks.md"],
    "wiki": ["AGENTS.md", "README.md", ".gitignore", ".kb.json"]
  },
  "ride_along_files": ["README.md", "tasks.md"]
}
`

// testUserTrailers are session trailers taken from TEST_* environment variables, the way
// an agent host can tag commits with its session.
func testUserTrailers() []config.Trailer {
	return []config.Trailer{
		{Key: "Session", Env: "TEST_SESSION_ID", LogFormat: "session:{value}"},
		{Key: "Session-Project", Env: "TEST_PROJECT_ID", WhenEnv: "TEST_SESSION_ID", Required: true},
		{Key: "Session-Title", Env: "TEST_SESSION_TITLE", WhenEnv: "TEST_SESSION_ID", Required: true},
	}
}

func setupTestRepo(t *testing.T) (Config, string) {
	t.Helper()
	clearSessionEnv(t)
	base := t.TempDir()
	bareDir := filepath.Join(base, "bare.git")
	repoDir := filepath.Join(base, "kb")
	wtDir := filepath.Join(base, "worktrees")

	if err := os.MkdirAll(bareDir, 0755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, bareDir, "init", "--bare", "-b", "main")

	if err := os.MkdirAll(repoDir, 0755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, repoDir, "init", "-b", "main")
	mustGit(t, repoDir, "config", "user.name", "Test User")
	mustGit(t, repoDir, "config", "user.email", "test@example.com")
	// Tests compare file contents; don't depend on the Git for Windows default.
	mustGit(t, repoDir, "config", "core.autocrlf", "false")
	mustGit(t, repoDir, "remote", "add", "origin", bareDir)

	writeTestFile(t, repoDir, "README.md", "# Wiki\n\n- [Travel](travel/README.md)\n- [Finances](finances/README.md)\n- [Tasks](tasks.md)\n")
	writeTestFile(t, repoDir, "AGENTS.md", "# Agents\n")
	writeTestFile(t, repoDir, ".kb.json", testWikiConfig)
	writeTestFile(t, repoDir, "tasks.md", "# Tasks\n\n- [ ] Initial item\n")
	writeTestFile(t, repoDir, "travel/README.md", "# Travel\n")
	writeTestFile(t, repoDir, "finances/README.md", "# Finances\n\n- [Budget](budget.md)\n")
	writeTestFile(t, repoDir, "finances/budget.md", "# Budget\n\nInitial numbers.\n")

	mustGit(t, repoDir, "add", "-A")
	mustGit(t, repoDir, "commit", "-m", "wiki: Initial commit")
	mustGit(t, repoDir, "push", "-u", "origin", "main")

	return Config{
		RepoDir:      repoDir,
		WorktreesDir: wtDir,
		Remote:       "origin",
		Branch:       "main",
		UserTrailers: testUserTrailers(),
	}, bareDir
}

func TestBeginFinishSyncAndLog(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	t.Setenv("TEST_SESSION_ID", "sess_test123")
	t.Setenv("TEST_PROJECT_ID", "proj_wiki")
	t.Setenv("TEST_SESSION_TITLE", "Add flight notes")

	wt, err := Begin(cfg, "add-flight-note")
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	writeTestFile(t, wt, "travel/flights.md", "# Flights\n\nBook early.\n")
	writeTestFile(t, wt, "travel/README.md", "# Travel\n\n- [Flights](flights.md)\n")

	res, err := Finish(cfg, FinishOptions{
		Worktree: wt,
		Area:     "travel",
		Summary:  "Add flights note",
		Why:      "Captured airline booking notes for upcoming trip.",
		Agent:    "TestAgent",
	})
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if res.CommitHash == "" || res.AlreadyApplied {
		t.Fatalf("unexpected FinishResult: %+v", res)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatalf("expected worktree %s to be deleted", wt)
	}

	data, err := os.ReadFile(filepath.Join(cfg.RepoDir, "travel/flights.md"))
	if err != nil || !strings.Contains(string(data), "Book early.") {
		t.Fatalf("expected main checkout to be synced with flights.md, err=%v", err)
	}

	entries, err := Log(cfg, LogOptions{Area: "travel", Trailers: map[string]string{"session": "sess_test123"}, Limit: 10})
	if err != nil {
		t.Fatalf("Log: %v", err)
	}
	if len(entries) != 1 || entries[0].Subject != "travel: Add flights note" || entries[0].Agent != "TestAgent" ||
		entries[0].Trailer("Session-Title") != "Add flight notes" || entries[0].Trailer("Session-Project") != "proj_wiki" {
		t.Fatalf("unexpected log entries: %+v", entries)
	}
	if entries, err := Log(cfg, LogOptions{Trailers: map[string]string{"Session": "other"}}); err != nil || len(entries) != 0 {
		t.Fatalf("expected no entries for another session, got %+v (err=%v)", entries, err)
	}
}

func TestParallelFinishRebaseRetry(t *testing.T) {
	cfg, _ := setupTestRepo(t)

	wt1, err := Begin(cfg, "agent-travel")
	if err != nil {
		t.Fatalf("Begin 1: %v", err)
	}
	wt2, err := Begin(cfg, "agent-finances")
	if err != nil {
		t.Fatalf("Begin 2: %v", err)
	}

	writeTestFile(t, wt1, "travel/trip.md", "# Trip\n\nNotes.\n")
	writeTestFile(t, wt1, "travel/README.md", "# Travel\n\n- [Trip](trip.md)\n")

	writeTestFile(t, wt2, "finances/taxes.md", "# Taxes\n\nNumbers.\n")
	writeTestFile(t, wt2, "finances/README.md", "# Finances\n\n- [Budget](budget.md)\n- [Taxes](taxes.md)\n")

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, errs[0] = Finish(cfg, FinishOptions{
			Worktree: wt1,
			Area:     "travel",
			Summary:  "Add trip note",
			Why:      "Recorded travel plan in parallel with another agent.",
			Agent:    "Agent1",
		})
	}()
	go func() {
		defer wg.Done()
		_, errs[1] = Finish(cfg, FinishOptions{
			Worktree: wt2,
			Area:     "finances",
			Summary:  "Add taxes note",
			Why:      "Recorded tax numbers in parallel with another agent.",
			Agent:    "Agent2",
		})
	}()
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("parallel agent %d failed: %v", i+1, err)
		}
	}

	if _, err := Sync(cfg); err != nil {
		t.Fatalf("final Sync: %v", err)
	}
	for _, rel := range []string{"travel/trip.md", "finances/taxes.md"} {
		if _, err := os.Stat(filepath.Join(cfg.RepoDir, rel)); err != nil {
			t.Fatalf("expected %s to exist in main checkout after parallel finish: %v", rel, err)
		}
	}
}

// Regression for post-rebase semantic breakage: Agent B deletes finances/budget.md while
// Agent A adds a link to finances/budget.md. Both pass alone and rebase cleanly,
// but Agent A's push MUST fail post-rebase CheckRepo and allow fixing with --continue.
func TestPostRebaseCheckBlocksBrokenCrossAgentLink(t *testing.T) {
	cfg, _ := setupTestRepo(t)

	// A long shared tasks.md lets both agents edit it without a rebase conflict, which
	// keeps kb finish from fast-forwarding Agent A before committing (its local edit
	// overlaps an upstream change), so the check after the rebase is what catches the link.
	var lines []string
	for i := 1; i <= 15; i++ {
		lines = append(lines, fmt.Sprintf("- [ ] Item %d", i))
	}
	tasks := func(first, last string) string {
		l := append([]string{}, lines...)
		if first != "" {
			l[0] = first
		}
		if last != "" {
			l[len(l)-1] = last
		}
		return "# Tasks\n\n" + strings.Join(l, "\n") + "\n"
	}
	seed, err := Begin(cfg, "seed-tasks")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, seed, "tasks.md", tasks("", ""))
	if _, err := Finish(cfg, FinishOptions{Worktree: seed, Area: "tasks", Summary: "Seed task list", Why: "A longer list for the test.", Agent: "test"}); err != nil {
		t.Fatal(err)
	}

	wtA, err := Begin(cfg, "link-budget")
	if err != nil {
		t.Fatal(err)
	}
	wtB, err := Begin(cfg, "delete-budget")
	if err != nil {
		t.Fatal(err)
	}

	// Agent B deletes finances/budget.md and its link in finances/README.md, then pushes.
	if err := os.Remove(filepath.Join(wtB, "finances/budget.md")); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, wtB, "finances/README.md", "# Finances\n")
	writeTestFile(t, wtB, "tasks.md", tasks("- [x] Item 1", ""))
	if _, err := Finish(cfg, FinishOptions{
		Worktree: wtB,
		Area:     "finances",
		Summary:  "Remove obsolete budget page",
		Why:      "Removed obsolete budget draft and its index link.",
		Agent:    "AgentB",
	}); err != nil {
		t.Fatalf("Agent B finish failed: %v", err)
	}

	// Agent A adds a travel note linking to ../finances/budget.md (valid in A's base, broken after rebase).
	writeTestFile(t, wtA, "travel/trip.md", "# Trip\n\nSee [budget](../finances/budget.md).\n")
	writeTestFile(t, wtA, "travel/README.md", "# Travel\n\n- [Trip](trip.md)\n")
	writeTestFile(t, wtA, "tasks.md", tasks("", "- [x] Item 15"))

	_, err = Finish(cfg, FinishOptions{
		Worktree: wtA,
		Area:     "travel",
		Summary:  "Add trip note linking to budget",
		Why:      "Added travel note referencing the budget page.",
		Agent:    "AgentA",
	})
	var valErr *ValidationError
	if !errors.As(err, &valErr) {
		t.Fatalf("expected post-rebase ValidationError, got: %v", err)
	}
	if !strings.Contains(err.Error(), "broken relative link") {
		t.Fatalf("expected broken relative link error, got: %v", err)
	}
	// Worktree must still be preserved for fixing via --continue.
	if _, statErr := os.Stat(wtA); statErr != nil {
		t.Fatalf("expected wtA to remain after post-rebase check failure: %v", statErr)
	}

	// Fix the broken link and complete with --continue.
	writeTestFile(t, wtA, "travel/trip.md", "# Trip\n\nSee [finances](../finances/README.md).\n")
	res, err := Finish(cfg, FinishOptions{
		Worktree: wtA,
		Continue: true,
	})
	if err != nil {
		t.Fatalf("Finish --continue after fixing post-rebase error failed: %v", err)
	}
	if res.CommitHash == "" {
		t.Fatal("expected commit hash after fixing post-rebase error")
	}
	if data, err := os.ReadFile(filepath.Join(cfg.RepoDir, "tasks.md")); err != nil || !strings.Contains(string(data), "- [x] Item 1\n") || !strings.Contains(string(data), "- [x] Item 15\n") {
		t.Fatalf("expected both task edits upstream, got %q (err=%v)", data, err)
	}
}

// When the worktree can be fast-forwarded, the same broken link is caught before any
// commit is made, and fixing it only needs another plain kb finish.
func TestBrokenCrossAgentLinkCaughtBeforeCommit(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	wtA, err := Begin(cfg, "link-budget")
	if err != nil {
		t.Fatal(err)
	}
	wtB, err := Begin(cfg, "delete-budget")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(wtB, "finances/budget.md")); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, wtB, "finances/README.md", "# Finances\n")
	if _, err := Finish(cfg, FinishOptions{Worktree: wtB, Area: "finances", Summary: "Remove obsolete budget page", Why: "Removed obsolete budget draft and its index link.", Agent: "AgentB"}); err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, wtA, "travel/trip.md", "# Trip\n\nSee [budget](../finances/budget.md).\n")
	writeTestFile(t, wtA, "travel/README.md", "# Travel\n\n- [Trip](trip.md)\n")
	opts := FinishOptions{Worktree: wtA, Area: "travel", Summary: "Add trip note", Why: "Added a travel note for the next trip.", Agent: "AgentA"}
	if _, err := Finish(cfg, opts); err == nil || !strings.Contains(err.Error(), "broken relative link") {
		t.Fatalf("expected broken link before commit, got %v", err)
	}
	if n := mustGit(t, wtA, "rev-list", "--count", "HEAD", "^origin/main"); n != "0" {
		t.Fatalf("expected no commit in the worktree, found %s", n)
	}
	writeTestFile(t, wtA, "travel/trip.md", "# Trip\n\nSee [finances](../finances/README.md).\n")
	if _, err := Finish(cfg, opts); err != nil {
		t.Fatalf("finish after fixing the link: %v", err)
	}
}

func TestWorktreeOwnershipAndContinueGuards(t *testing.T) {
	cfg, _ := setupTestRepo(t)

	// 1. Unmanaged linked worktree of the SAME repo must be rejected by Abort and Finish.
	unmanagedWT := filepath.Join(t.TempDir(), "human-wt")
	mustGit(t, cfg.RepoDir, "worktree", "add", "-b", "human-branch", unmanagedWT, "main")
	writeTestFile(t, unmanagedWT, "tasks.md", "# Tasks\n\n- [ ] Human WIP\n")

	if err := Abort(cfg, unmanagedWT); err == nil || !strings.Contains(err.Error(), "kb begin") {
		t.Fatalf("expected Abort to reject unmanaged worktree, got: %v", err)
	}
	if _, err := Finish(cfg, FinishOptions{
		Worktree: unmanagedWT,
		Area:     "tasks",
		Summary:  "Try unmanaged",
		Why:      "Should be rejected because worktree is unmanaged.",
		Agent:    "TestAgent",
	}); err == nil || !strings.Contains(err.Error(), "kb begin") {
		t.Fatalf("expected Finish to reject unmanaged worktree, got: %v", err)
	}

	// 2. Linked worktree of a FOREIGN git repo must be rejected without mutating it.
	foreignRepo := filepath.Join(t.TempDir(), "foreign")
	if err := os.MkdirAll(foreignRepo, 0755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, foreignRepo, "init", "-b", "main")
	mustGit(t, foreignRepo, "config", "user.name", "Test User")
	mustGit(t, foreignRepo, "config", "user.email", "test@example.com")
	writeTestFile(t, foreignRepo, "a.txt", "hello\n")
	mustGit(t, foreignRepo, "add", "-A")
	mustGit(t, foreignRepo, "commit", "-m", "init")
	foreignWT := filepath.Join(t.TempDir(), "foreign-wt")
	mustGit(t, foreignRepo, "worktree", "add", "--detach", foreignWT, "HEAD")
	writeTestFile(t, foreignWT, "dirty.txt", "untouched\n")

	if _, err := Finish(cfg, FinishOptions{
		Worktree: foreignWT,
		Area:     "tasks",
		Summary:  "Try foreign",
		Why:      "Should fail before touching foreign repo.",
		Agent:    "TestAgent",
	}); err == nil || !strings.Contains(err.Error(), "different git repository") {
		t.Fatalf("expected Finish to reject foreign worktree, got: %v", err)
	}
	// Verify foreign worktree's untracked file was NOT staged.
	cached := mustGit(t, foreignWT, "diff", "--cached", "--name-only")
	if cached != "" {
		t.Fatalf("foreign worktree staging area was mutated: %q", cached)
	}

	// 3. --continue on a fresh `kb begin` worktree with manual commit must be rejected.
	wt, err := Begin(cfg, "manual-commit")
	if err != nil {
		t.Fatal(err)
	}
	defer Abort(cfg, wt)
	writeTestFile(t, wt, "tasks.md", "# Tasks\n\n- [ ] Sneaky manual commit\n")
	mustGit(t, wt, "add", "-A")
	mustGit(t, wt, "commit", "-m", "bad unformatted commit")

	if _, err := Finish(cfg, FinishOptions{Worktree: wt, Continue: true}); err == nil || !strings.Contains(err.Error(), "no pending") {
		t.Fatalf("expected --continue without pending session to fail, got: %v", err)
	}
}

func TestParallelNoOpReportsAlreadyApplied(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	wt1, err := Begin(cfg, "dup-1")
	if err != nil {
		t.Fatal(err)
	}
	wt2, err := Begin(cfg, "dup-2")
	if err != nil {
		t.Fatal(err)
	}

	content := "# Tasks\n\n- [ ] Initial item\n- [ ] Identical task\n"
	writeTestFile(t, wt1, "tasks.md", content)
	writeTestFile(t, wt2, "tasks.md", content)

	if _, err := Finish(cfg, FinishOptions{
		Worktree: wt1,
		Area:     "tasks",
		Summary:  "Add identical task",
		Why:      "Agent 1 adds the task first.",
		Agent:    "Agent1",
	}); err != nil {
		t.Fatalf("wt1 finish: %v", err)
	}

	res2, err := Finish(cfg, FinishOptions{
		Worktree: wt2,
		Area:     "tasks",
		Summary:  "Add identical task",
		Why:      "Agent 2 makes the exact same edit.",
		Agent:    "Agent2",
	})
	if err != nil {
		t.Fatalf("wt2 finish: %v", err)
	}
	if !res2.AlreadyApplied || res2.CommitHash != "" {
		t.Fatalf("expected AlreadyApplied=true and empty CommitHash, got: %+v", res2)
	}
}

func TestRequiredAttributionTrailers(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	wt, err := Begin(cfg, "missing-agent")
	if err != nil {
		t.Fatal(err)
	}
	defer Abort(cfg, wt)
	writeTestFile(t, wt, "tasks.md", "# Tasks\n\n- [ ] New task\n")

	// Missing --agent must fail.
	if _, err := Finish(cfg, FinishOptions{
		Worktree: wt,
		Area:     "tasks",
		Summary:  "Add new task",
		Why:      "Testing that missing Agent trailer is rejected.",
	}); err == nil || !strings.Contains(err.Error(), "--agent") {
		t.Fatalf("expected missing --agent validation failure, got: %v", err)
	}

	// When the session env var is set, the required session trailers must resolve.
	t.Setenv("TEST_SESSION_ID", "sess_abc")
	t.Setenv("TEST_PROJECT_ID", "proj_wiki")
	if _, err := Finish(cfg, FinishOptions{
		Worktree: wt,
		Area:     "tasks",
		Summary:  "Add new task",
		Why:      "Testing that a missing required trailer blocks commit.",
		Agent:    "TestAgent",
	}); err == nil || !strings.Contains(err.Error(), "required Session-Title trailer has no value ($TEST_SESSION_TITLE is empty)") {
		t.Fatalf("expected Session-Title error, got: %v", err)
	}

	// A user-config trailer whose command fails must also block the commit.
	cfg.UserTrailers[2].Command = []string{"/nonexistent/session-title"}
	if _, err := Finish(cfg, FinishOptions{
		Worktree: wt,
		Area:     "tasks",
		Summary:  "Add new task",
		Why:      "Testing that a failing trailer command blocks commit.",
		Agent:    "TestAgent",
	}); err == nil || !strings.Contains(err.Error(), "/nonexistent/session-title") {
		t.Fatalf("expected trailer command error, got: %v", err)
	}

	// A working command supplies the value.
	cfg.UserTrailers[2].Command = []string{"git", "-c", "alias.title=!echo; echo '  Title from command  '; echo second line", "title"}
	if _, err := Finish(cfg, FinishOptions{
		Worktree: wt,
		Area:     "tasks",
		Summary:  "Add new task",
		Why:      "Testing that a trailer command supplies the value.",
		Agent:    "TestAgent",
	}); err != nil {
		t.Fatalf("Finish with command trailer: %v", err)
	}
	entries, err := Log(cfg, LogOptions{Limit: 1})
	if err != nil || len(entries) != 1 {
		t.Fatalf("Log: %v %+v", err, entries)
	}
	if got := entries[0].Trailer("Session-Title"); got != "Title from command" {
		t.Fatalf("Session-Title = %q, want %q", got, "Title from command")
	}
	if got := entries[0].Trailer("Session"); got != "sess_abc" {
		t.Fatalf("Session = %q", got)
	}
}

func TestNoTrailersConfiguredOutsideSession(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	// Without TEST_SESSION_ID the conditional trailers don't apply and the commit
	// carries only the Agent trailer.
	wt, err := Begin(cfg, "plain")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, wt, "tasks.md", "# Tasks\n\n- [ ] Initial item\n- [ ] Plain task\n")
	if _, err := Finish(cfg, FinishOptions{Worktree: wt, Area: "tasks", Summary: "Add plain task", Why: "Testing commits made outside any agent session.", Agent: "human"}); err != nil {
		t.Fatal(err)
	}
	msg := mustGit(t, cfg.RepoDir, "log", "-1", "--format=%B")
	if strings.Contains(msg, "Session") || !strings.HasSuffix(msg, "Agent: human") {
		t.Fatalf("unexpected commit message:\n%s", msg)
	}
}

func TestSyncAheadReportsSkippedAndPreservesCommit(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	writeTestFile(t, cfg.RepoDir, "tasks.md", "# Tasks\n\n- [ ] Local human commit\n")
	mustGit(t, cfg.RepoDir, "add", "tasks.md")
	mustGit(t, cfg.RepoDir, "commit", "-m", "tasks: Local human commit")
	beforeHead := mustGit(t, cfg.RepoDir, "rev-parse", "HEAD")

	res, err := Sync(cfg)
	if err != nil {
		t.Fatalf("Sync error: %v", err)
	}
	if res.Synced || !res.Skipped || !strings.Contains(res.Reason, "ahead") {
		t.Fatalf("expected Skipped (ahead), got: %+v", res)
	}
	afterHead := mustGit(t, cfg.RepoDir, "rev-parse", "HEAD")
	if afterHead != beforeHead {
		t.Fatalf("expected local commit to be preserved (%s != %s)", afterHead, beforeHead)
	}
}

func TestWatchRespectsContextCancel(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	ctx, cancel := context.WithCancel(context.Background())
	var buf bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- Watch(ctx, cfg, 5*time.Second, &buf)
	}()
	time.Sleep(150 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Watch returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Watch did not stop promptly on context cancel")
	}
}

func TestRebaseConflictAndContinue(t *testing.T) {
	cfg, _ := setupTestRepo(t)

	wt1, err := Begin(cfg, "task-one")
	if err != nil {
		t.Fatal(err)
	}
	wt2, err := Begin(cfg, "task-two")
	if err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, wt1, "tasks.md", "# Tasks\n\n- [ ] Task from agent 1\n")
	if _, err := Finish(cfg, FinishOptions{
		Worktree: wt1,
		Area:     "tasks",
		Summary:  "Replace task from agent 1",
		Why:      "Updated the first task line from agent 1.",
		Agent:    "Agent1",
	}); err != nil {
		t.Fatalf("agent 1 finish: %v", err)
	}

	writeTestFile(t, wt2, "tasks.md", "# Tasks\n\n- [ ] Task from agent 2\n")
	_, err = Finish(cfg, FinishOptions{
		Worktree: wt2,
		Area:     "tasks",
		Summary:  "Replace task from agent 2",
		Why:      "Updated the exact same task line from agent 2.",
		Agent:    "Agent2",
	})
	var conflictErr *RebaseConflictError
	if !errors.As(err, &conflictErr) {
		t.Fatalf("expected RebaseConflictError, got %v", err)
	}

	// Staging an out-of-scope file during conflict resolution must fail BEFORE ending rebase.
	writeTestFile(t, wt2, "tasks.md", "# Tasks\n\n- [ ] Task from agent 1\n- [ ] Task from agent 2\n")
	writeTestFile(t, wt2, "travel/sneaky.md", "# Sneaky\n")
	mustGit(t, wt2, "add", "tasks.md", "travel/sneaky.md")

	if _, err := Finish(cfg, FinishOptions{Worktree: wt2, Continue: true}); err == nil || !strings.Contains(err.Error(), "may only change root-level files matching tasks.md") {
		t.Fatalf("expected out-of-scope validation failure during --continue, got: %v", err)
	}
	// Rebase must still be in progress after the failed validation.
	if !isRebaseInProgress(wt2) {
		t.Fatal("expected rebase to remain paused after validation failure during --continue")
	}

	// Remove out-of-scope file and finish cleanly.
	mustGit(t, wt2, "rm", "-f", "travel/sneaky.md")
	res, err := Finish(cfg, FinishOptions{
		Worktree: wt2,
		Continue: true,
	})
	if err != nil {
		t.Fatalf("Finish --continue failed: %v", err)
	}
	if res.CommitHash == "" {
		t.Fatal("expected commit hash after continue")
	}

	data, err := os.ReadFile(filepath.Join(cfg.RepoDir, "tasks.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "Task from agent 1") || !strings.Contains(string(data), "Task from agent 2") {
		t.Fatalf("expected both tasks after conflict resolution, got:\n%s", string(data))
	}
}

func TestIsNonFastForwardNarrow(t *testing.T) {
	if isNonFastForward("error: failed to push some refs to 'origin'\nremote: permission denied") {
		t.Fatal("generic 'failed to push some refs' must not be treated as retryable contention")
	}
	if !isNonFastForward("! [rejected] HEAD -> main (non-fast-forward)") {
		t.Fatal("expected non-fast-forward rejection to be retryable")
	}
}

// Regression: if upstream adds the same change AND later reverts it,
// Agent A's commit must NOT be silently dropped as "already applied".
func TestParallelRevertedUpstreamStillApplies(t *testing.T) {
	cfg, _ := setupTestRepo(t)

	// A longer task list lets Agent B's revert also touch another line, so tasks.md
	// differs between Agent A's base and upstream. That keeps kb finish from
	// fast-forwarding Agent A, and the rebase has to reapply A's patch across B's
	// identical add-and-revert.
	var items []string
	for i := 1; i <= 12; i++ {
		items = append(items, fmt.Sprintf("- [ ] Item %d", i))
	}
	orig := "# Tasks\n\n" + strings.Join(items, "\n") + "\n"
	added := orig + "- [ ] Re-added task\n"
	reverted := strings.Replace(orig, "- [ ] Item 1\n", "- [x] Item 1\n", 1)
	seed, err := Begin(cfg, "seed-tasks")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, seed, "tasks.md", orig)
	if _, err := Finish(cfg, FinishOptions{Worktree: seed, Area: "tasks", Summary: "Seed task list", Why: "A longer list for the test.", Agent: "test"}); err != nil {
		t.Fatal(err)
	}

	wtA, err := Begin(cfg, "add-task-a")
	if err != nil {
		t.Fatal(err)
	}

	// Agent B adds the same task, then reverts it in a second commit on origin/main.
	wtB1, err := Begin(cfg, "add-task-b")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, wtB1, "tasks.md", added)
	if _, err := Finish(cfg, FinishOptions{
		Worktree: wtB1,
		Area:     "tasks",
		Summary:  "Add task temporarily",
		Why:      "Added task before reverting it in the next commit.",
		Agent:    "AgentB",
	}); err != nil {
		t.Fatalf("wtB1 finish: %v", err)
	}

	wtB2, err := Begin(cfg, "revert-task-b")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, wtB2, "tasks.md", reverted)
	if _, err := Finish(cfg, FinishOptions{
		Worktree: wtB2,
		Area:     "tasks",
		Summary:  "Revert temporary task",
		Why:      "Reverted the temporary task addition on origin/main.",
		Agent:    "AgentB",
	}); err != nil {
		t.Fatalf("wtB2 finish: %v", err)
	}

	// Agent A now finishes its addition; it MUST be reapplied, not dropped.
	writeTestFile(t, wtA, "tasks.md", added)
	resA, err := Finish(cfg, FinishOptions{
		Worktree: wtA,
		Area:     "tasks",
		Summary:  "Add task from agent A",
		Why:      "Independently added the task that upstream had added and reverted.",
		Agent:    "AgentA",
	})
	if err != nil {
		t.Fatalf("wtA finish failed: %v", err)
	}
	if resA.AlreadyApplied || resA.CommitHash == "" {
		t.Fatalf("expected commit to apply (not AlreadyApplied), got: %+v", resA)
	}
	data, err := os.ReadFile(filepath.Join(cfg.RepoDir, "tasks.md"))
	if err != nil || !strings.Contains(string(data), "Re-added task") || !strings.Contains(string(data), "- [x] Item 1\n") {
		t.Fatalf("expected Re-added task to be present on main, got: %q (err=%v)", string(data), err)
	}
}

// Regression: interrupted Finish after writing PendingCommit but before git commit
// must reconcile cleanly on retry.
func TestInterruptedBeforeCommitReconciles(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	wt, err := Begin(cfg, "crash-before-commit")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, wt, "tasks.md", "# Tasks\n\n- [ ] Initial item\n- [ ] Recovered task\n")

	// Simulate crash right after persisting PendingCommit=true, before git commit ran.
	sess, err := readSession(wt)
	if err != nil {
		t.Fatal(err)
	}
	sess.PendingCommit = true
	sess.Area = "tasks"
	sess.Summary = "Recover after interruption"
	sess.Why = "Simulated crash between writing session metadata and git commit."
	sess.Agent = "TestAgent"
	if err := writeSession(wt, sess); err != nil {
		t.Fatal(err)
	}

	// --continue tells caller to re-run ordinary finish since no commit was created yet.
	if _, err := Finish(cfg, FinishOptions{Worktree: wt, Continue: true}); err == nil || !strings.Contains(err.Error(), "interrupted before commit") {
		t.Fatalf("expected interrupted-before-commit guidance from --continue, got: %v", err)
	}

	// Re-running ordinary Finish reconciles and succeeds cleanly.
	res, err := Finish(cfg, FinishOptions{
		Worktree: wt,
		Area:     "tasks",
		Summary:  "Recover after interruption",
		Why:      "Simulated crash between writing session metadata and git commit.",
		Agent:    "TestAgent",
	})
	if err != nil {
		t.Fatalf("retry Finish after pre-commit crash failed: %v", err)
	}
	if res.CommitHash == "" {
		t.Fatal("expected commit hash")
	}
}

// Regression: oversized (over the size limit) and secret files must be rejected BEFORE `git add -A` stages them.
func TestPreflightRejectsSecretAndLargeFileBeforeStaging(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	wt, err := Begin(cfg, "preflight-safety")
	if err != nil {
		t.Fatal(err)
	}
	defer Abort(cfg, wt)

	secret := "TOKEN=" + "ghp_" + "1234567890abcdefghij123456\n"
	writeTestFile(t, wt, "travel/.env", secret)

	_, err = Finish(cfg, FinishOptions{
		Worktree: wt,
		Area:     "travel",
		Summary:  "Accidental secret file",
		Why:      "Testing preflight rejects secret before staging.",
		Agent:    "TestAgent",
	})
	var valErr *ValidationError
	if !errors.As(err, &valErr) {
		t.Fatalf("expected ValidationError for secret, got: %v", err)
	}
	if cached := mustGit(t, wt, "diff", "--cached", "--name-only"); cached != "" {
		t.Fatalf("expected nothing staged when secret preflight fails, got: %q", cached)
	}

	// Now remove secret and drop an oversized (over the size limit) file; preflight must reject before staging.
	if err := os.Remove(filepath.Join(wt, "travel/.env")); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, wt, "travel/huge.bin", strings.Repeat("x", (1<<20)+10))
	_, err = Finish(cfg, FinishOptions{
		Worktree: wt,
		Area:     "travel",
		Summary:  "Accidental large attachment",
		Why:      "Testing preflight rejects >1 MiB file before staging.",
		Agent:    "TestAgent",
	})
	if !errors.As(err, &valErr) || !strings.Contains(err.Error(), "limit is 1048576 bytes") {
		t.Fatalf("expected size-limit ValidationError, got: %v", err)
	}
	if cached := mustGit(t, wt, "diff", "--cached", "--name-only"); cached != "" {
		t.Fatalf("expected nothing staged when size preflight fails, got: %q", cached)
	}
}

// A rejected first `kb finish` must keep the worktree and name it in the error,
// so the caller can fix the issue and retry without hunting for the path.
func TestFinishValidationFailureNamesWorktreeToRetry(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	wt, err := Begin(cfg, "long-subject")
	if err != nil {
		t.Fatal(err)
	}
	defer Abort(cfg, wt)
	writeTestFile(t, wt, "travel/README.md", "# Travel\n\nTram notes.\n")

	_, err = Finish(cfg, FinishOptions{
		Worktree: wt,
		Area:     "travel",
		Summary:  "Add tram routes, ticket prices, and the late-night bus schedule notes for the trip",
		Why:      "Testing that an over-long subject explains the summary budget.",
		Agent:    "TestAgent",
	})
	var valErr *ValidationError
	if !errors.As(err, &valErr) {
		t.Fatalf("expected ValidationError, got: %v", err)
	}
	msg := err.Error()
	for _, want := range []string{
		`with area "travel" the summary may have at most 64 chars`,
		"the worktree is still at " + wt,
		"`kb finish " + wt + " --area",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("expected error containing %q, got:\n%s", want, msg)
		}
	}
	if _, statErr := os.Stat(wt); statErr != nil {
		t.Fatalf("worktree should survive a validation failure: %v", statErr)
	}

	// Retrying the same worktree with a shorter summary succeeds.
	if _, err := Finish(cfg, FinishOptions{
		Worktree: wt,
		Area:     "travel",
		Summary:  "Add tram notes",
		Why:      "Testing that an over-long subject explains the summary budget.",
		Agent:    "TestAgent",
	}); err != nil {
		t.Fatalf("retry failed: %v", err)
	}
}

// Regression: a --why body line starting with `Agent:` must be preserved verbatim
// through both Finish outgoing validation and Log output.
func TestWhyStartingWithTrailerKeyPreserved(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	wt, err := Begin(cfg, "why-agent-prefix")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, wt, "tasks.md", "# Tasks\n\n- [ ] Initial item\n- [ ] Confirm receipt\n")

	why := "Agent: Confirmed the booking against the receipt."
	if _, err := Finish(cfg, FinishOptions{
		Worktree: wt,
		Area:     "tasks",
		Summary:  "Add booking confirmation task",
		Why:      why,
		Agent:    "RealAgent",
	}); err != nil {
		t.Fatalf("Finish failed when --why starts with 'Agent:': %v", err)
	}

	entries, err := Log(cfg, LogOptions{Area: "tasks", Limit: 5})
	if err != nil {
		t.Fatalf("Log: %v", err)
	}
	if len(entries) == 0 || entries[0].Body != why || entries[0].Agent != "RealAgent" {
		t.Fatalf("expected body=%q agent=RealAgent, got: %+v", why, entries)
	}
}

// Regression: context cancellation while another holder owns kb-sync.lock
// AND while a subprocess spawns a background helper keeping stdout open.
func TestLockAndSubprocessRespectContextCancel(t *testing.T) {
	cfg, _ := setupTestRepo(t)

	// 1. Hold kb-sync.lock from an open file descriptor and confirm withSyncLockContext times out cleanly.
	commonDir, err := gitCommonDir(cfg.RepoDir)
	if err != nil {
		t.Fatal(err)
	}
	lockFile, err := os.OpenFile(filepath.Join(commonDir, "kb-sync.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lockFile.Close()
	if locked, err := tryLockFile(lockFile); err != nil || !locked {
		t.Fatalf("lock: %v %v", locked, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = withSyncLockContext(ctx, cfg.RepoDir, func() error { return nil })
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded waiting on lock, got: %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("lock cancellation took too long: %v", time.Since(start))
	}

	if err := unlockFile(lockFile); err != nil {
		t.Fatal(err)
	}
	if err := withSyncLockContext(context.Background(), cfg.RepoDir, func() error { return nil }); err != nil {
		t.Fatalf("lock should be free again: %v", err)
	}

	// 2. Spawn a git alias that forks a background sleep retaining stdout and confirm runGitContext terminates promptly.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel2()
	start2 := time.Now()
	_, _, err = runGitContext(ctx2, cfg.RepoDir, nil, "-c", "alias.hang=!sh -c 'sleep 30 & wait'", "hang")
	if err == nil {
		t.Fatal("expected canceled git subprocess to return error")
	}
	if time.Since(start2) > 4*time.Second {
		t.Fatalf("subprocess with lingering child pipe hung past WaitDelay: %v", time.Since(start2))
	}
}

// installKillingHook installs a hook during which the Git command that runs it dies, as
// from a crash or timeout.
func installKillingHook(t *testing.T, repoDir, name string) {
	t.Helper()
	hooks := t.TempDir()
	script := "kill -TERM $PPID\n"
	if runtime.GOOS == "windows" {
		// Git isn't an MSYS process there, so the hook's shell can't signal it. Hang once
		// and let kb's own timeout kill it.
		script = "[ -e \"$0.ran\" ] && exit 0\n: > \"$0.ran\"\nsleep 60\n"
		old := DefaultGitTimeout
		DefaultGitTimeout = 10 * time.Second
		t.Cleanup(func() { DefaultGitTimeout = old })
	}
	if err := os.WriteFile(filepath.Join(hooks, name), []byte("#!/bin/sh\n"+script), 0755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, repoDir, "config", "core.hooksPath", filepath.ToSlash(hooks))
}

// Regression (post-commit hook failure): if `git commit` creates the commit and then
// exits non-zero (e.g. failing post-commit hook or timeout), session.PendingCommit stays true
// so `kb finish --continue` reconciles and pushes cleanly.
func TestPostCommitHookErrorRecoversViaContinue(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	wt, err := Begin(cfg, "post-commit-hook-fail")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, wt, "tasks.md", "# Tasks\n\n- [ ] Initial item\n- [ ] Hook test item\n")

	// Stop `git commit` in its post-commit hook, AFTER Git has already written the commit.
	installKillingHook(t, cfg.RepoDir, "post-commit")

	_, err = Finish(cfg, FinishOptions{
		Worktree: wt,
		Area:     "tasks",
		Summary:  "Add hook test item",
		Why:      "Testing recovery when post-commit hook fails after commit creation.",
		Agent:    "TestAgent",
	})
	if err == nil || !strings.Contains(err.Error(), "kb finish --continue") {
		t.Fatalf("expected error directing to --continue after post-commit failure, got: %v", err)
	}

	// Remove the failing hook and confirm --continue reconciles and pushes cleanly.
	mustGit(t, cfg.RepoDir, "config", "--unset", "core.hooksPath")
	res, err := Finish(cfg, FinishOptions{Worktree: wt, Continue: true})
	if err != nil {
		t.Fatalf("Finish --continue after post-commit hook error failed: %v", err)
	}
	if res.CommitHash == "" {
		t.Fatal("expected commit hash after --continue")
	}
}

// Regression: if a human switches away from `main` to a feature branch during `git fetch`,
// Sync must detect the branch change after fetch, skip the merge, and leave the feature branch untouched.
func TestSyncSkipsIfBranchSwitchesDuringFetch(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	baseHead := mustGit(t, cfg.RepoDir, "rev-parse", "HEAD")

	// Push a new commit upstream via a worktree so local main is behind.
	wt, err := Begin(cfg, "upstream-advance")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, wt, "tasks.md", "# Tasks\n\n- [ ] Initial item\n- [ ] Upstream task\n")
	// Commit & push manually to bare remote without syncing cfg.RepoDir yet.
	mustGit(t, wt, "add", "-A")
	mustGit(t, wt, "commit", "-m", "tasks: Advance upstream")
	mustGit(t, wt, "push", "origin", "HEAD:refs/heads/main")
	if err := Abort(cfg, wt); err != nil {
		t.Fatal(err)
	}

	// Configure a custom upload-pack wrapper that counts invocations:
	// - Invocation #1 is `git ls-remote` (do NOT switch yet).
	// - Invocation #2 is `git fetch` (switch cfg.RepoDir to `feature` during fetch).
	// Git runs it through a shell, where a backslash would be an escape character.
	wrapperDir := filepath.ToSlash(t.TempDir())
	countFile := wrapperDir + "/count"
	switchedFile := wrapperDir + "/switched"
	wrapper := wrapperDir + "/upload-pack-switch.sh"
	script := "#!/bin/sh\n" +
		"n=0\n" +
		"if [ -f " + countFile + " ]; then n=$(cat " + countFile + "); fi\n" +
		"n=$((n + 1))\n" +
		"echo \"$n\" > " + countFile + "\n" +
		"if [ \"$n\" -eq 2 ]; then\n" +
		"  git -C " + filepath.ToSlash(cfg.RepoDir) + " checkout -q -b feature\n" +
		"  echo yes > " + switchedFile + "\n" +
		"fi\n" +
		"exec git-upload-pack \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, cfg.RepoDir, "config", "remote.origin.uploadpack", wrapper)

	res, err := Sync(cfg)
	if err != nil {
		t.Fatalf("Sync error: %v", err)
	}
	if _, err := os.Stat(switchedFile); err != nil {
		t.Fatalf("expected branch switch to happen during the 2nd (fetch) invocation, but marker missing: %v", err)
	}
	if res.Synced || !res.Skipped || !strings.Contains(res.Reason, "feature") {
		t.Fatalf("expected Sync to skip after branch switch during fetch, got: %+v", res)
	}
	// Verify `feature` branch was NOT fast-forwarded.
	if gotHead := mustGit(t, cfg.RepoDir, "rev-parse", "HEAD"); gotHead != baseHead {
		t.Fatalf("feature branch was erroneously advanced from %s to %s", baseHead, gotHead)
	}
}

// The outgoing check compares the rebased commit with the trailers it was created with,
// not with the environment of whoever runs --continue.
func TestContinueFromAnotherEnvironmentKeepsTrailerRules(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	wt1, err := Begin(cfg, "env-one")
	if err != nil {
		t.Fatal(err)
	}
	wt2, err := Begin(cfg, "env-two")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, wt1, "tasks.md", "# Tasks\n\n- [ ] From one\n")
	if _, err := Finish(cfg, FinishOptions{Worktree: wt1, Area: "tasks", Summary: "Add task one", Why: "First agent adds its task.", Agent: "one"}); err != nil {
		t.Fatal(err)
	}

	// The second commit is made inside a session and conflicts on rebase.
	t.Setenv("TEST_SESSION_ID", "sess_two")
	t.Setenv("TEST_PROJECT_ID", "proj_wiki")
	t.Setenv("TEST_SESSION_TITLE", "Second task")
	writeTestFile(t, wt2, "tasks.md", "# Tasks\n\n- [ ] From two\n")
	var conflict *RebaseConflictError
	if _, err := Finish(cfg, FinishOptions{Worktree: wt2, Area: "tasks", Summary: "Add task two", Why: "Second agent adds its task.", Agent: "two"}); !errors.As(err, &conflict) {
		t.Fatalf("expected rebase conflict, got %v", err)
	}

	// Someone resolves it from a shell outside the session.
	clearSessionEnv(t)
	writeTestFile(t, wt2, "tasks.md", "# Tasks\n\n- [ ] From one\n- [ ] From two\n")
	mustGit(t, wt2, "add", "tasks.md")
	if _, err := Finish(cfg, FinishOptions{Worktree: wt2, Continue: true}); err != nil {
		t.Fatalf("continue outside the session: %v", err)
	}
	entries, err := Log(cfg, LogOptions{Limit: 1})
	if err != nil || len(entries) != 1 || entries[0].Trailer("session") != "sess_two" || entries[0].Trailer("SESSION-TITLE") != "Second task" {
		t.Fatalf("unexpected entry: %+v (err=%v)", entries, err)
	}
}

func TestFinishRejectsIgnoredWikiConfig(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	wt, err := Begin(cfg, "ignored-config")
	if err != nil {
		t.Fatal(err)
	}
	defer Abort(cfg, wt)
	// Untrack .kb.json and ignore it, then loosen the rules locally.
	mustGit(t, wt, "rm", "-q", "--cached", ".kb.json")
	writeTestFile(t, wt, ".gitignore", ".kb.json\n")
	writeTestFile(t, wt, ".kb.json", `{"naming": {"enabled": false}}`+"\n")
	writeTestFile(t, wt, "Bad Name.md", "# Bad\n")
	writeTestFile(t, wt, "README.md", "# Wiki\n\n- [Travel](travel/README.md)\n- [Finances](finances/README.md)\n- [Tasks](tasks.md)\n- [Bad](Bad%20Name.md)\n")
	_, err = Finish(cfg, FinishOptions{Worktree: wt, Area: "wiki", Summary: "Loosen naming", Why: "Trying to sneak in rules that are never committed.", Agent: "test"})
	if err == nil || !strings.Contains(err.Error(), "is ignored by Git") {
		t.Fatalf("expected ignored-config error, got %v", err)
	}
}

// The outgoing check uses the rules committed at HEAD, not a locally hidden .kb.json.
func TestOutgoingCheckUsesCommittedWikiConfig(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	wt, err := Begin(cfg, "skip-worktree")
	if err != nil {
		t.Fatal(err)
	}
	defer Abort(cfg, wt)
	mustGit(t, wt, "update-index", "--skip-worktree", ".kb.json")
	writeTestFile(t, wt, ".kb.json", `{"root_scopes": {"wiki": ["*"]}, "naming": {"enabled": false}}`+"\n")
	writeTestFile(t, wt, "Bad Name.md", "# Bad\n")
	writeTestFile(t, wt, "README.md", "# Wiki\n\n- [Travel](travel/README.md)\n- [Finances](finances/README.md)\n- [Tasks](tasks.md)\n- [Bad](Bad%20Name.md)\n")
	_, err = Finish(cfg, FinishOptions{Worktree: wt, Area: "wiki", Summary: "Add badly named note", Why: "Trying to pass under rules that are never committed.", Agent: "test"})
	if err == nil || !strings.Contains(err.Error(), "[naming] Bad Name.md") {
		t.Fatalf("expected naming failure from committed rules, got %v", err)
	}
	if out := mustGit(t, filepath.Dir(cfg.WorktreesDir), "--git-dir", filepath.Join(filepath.Dir(cfg.WorktreesDir), "bare.git"), "log", "-1", "--format=%s"); out != "wiki: Initial commit" {
		t.Fatalf("nothing should have been pushed, upstream head is %q", out)
	}
}

// A worktree begun before an upstream rule change is checked against the new rules:
// kb finish fast-forwards the uncommitted edit before validating it.
func TestFinishValidatesAgainstLatestUpstreamRules(t *testing.T) {
	cfg, bare := setupTestRepo(t)
	wt, err := Begin(cfg, "before-rule-change")
	if err != nil {
		t.Fatal(err)
	}

	// Upstream turns off the naming check.
	rules, err := Begin(cfg, "rule-change")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, rules, ".kb.json", strings.Replace(testWikiConfig, `"ride_along_files"`, `"naming": {"enabled": false},
  "ride_along_files"`, 1))
	if _, err := Finish(cfg, FinishOptions{Worktree: rules, Area: "wiki", Summary: "Turn off naming check", Why: "Names in this wiki no longer need to be lowercase.", Agent: "test"}); err != nil {
		t.Fatalf("rule change: %v", err)
	}

	// The older worktree adds a file only the new rules allow.
	writeTestFile(t, wt, "travel/Trip Plan.md", "# Trip plan\n")
	writeTestFile(t, wt, "travel/README.md", "# Travel\n\n- [Trip plan](Trip%20Plan.md)\n")
	if _, err := Finish(cfg, FinishOptions{Worktree: wt, Area: "travel", Summary: "Add trip plan", Why: "Started planning under the relaxed naming rules.", Agent: "test"}); err != nil {
		t.Fatalf("finish after rule change: %v", err)
	}
	if got := mustGit(t, bare, "log", "-1", "--format=%s"); got != "travel: Add trip plan" {
		t.Fatalf("upstream head is %q", got)
	}
	if n := mustGit(t, bare, "rev-list", "--count", "main"); n != "3" {
		t.Fatalf("expected 3 commits upstream, got %s", n)
	}
}

// A local deletion of a file upstream modified must not be undone by the fast-forward;
// it has to surface as a conflict.
func TestFastForwardSkipsLocalDeletionOfUpstreamChange(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	wtA, err := Begin(cfg, "delete-budget")
	if err != nil {
		t.Fatal(err)
	}
	wtB, err := Begin(cfg, "edit-budget")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, wtB, "finances/budget.md", "# Budget\n\nUpdated numbers.\n")
	if _, err := Finish(cfg, FinishOptions{Worktree: wtB, Area: "finances", Summary: "Update budget", Why: "New numbers for this month.", Agent: "AgentB"}); err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(filepath.Join(wtA, "finances/budget.md")); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, wtA, "finances/README.md", "# Finances\n")
	var conflict *RebaseConflictError
	_, err = Finish(cfg, FinishOptions{Worktree: wtA, Area: "finances", Summary: "Remove budget page", Why: "The budget moved to a spreadsheet.", Agent: "AgentA"})
	if !errors.As(err, &conflict) {
		t.Fatalf("expected a rebase conflict for delete vs modify, got %v", err)
	}
	if err := Abort(cfg, wtA); err != nil {
		t.Fatal(err)
	}
}

// When upstream already made the same deletion, kb finish reports it as already applied
// instead of failing with "no changes to commit".
func TestIdenticalDeletionReportsAlreadyApplied(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	var wts []string
	for _, slug := range []string{"delete-a", "delete-b"} {
		wt, err := Begin(cfg, slug)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(wt, "finances/budget.md")); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, wt, "finances/README.md", "# Finances\n")
		wts = append(wts, wt)
	}
	opts := FinishOptions{Area: "finances", Summary: "Remove budget page", Why: "The budget moved to a spreadsheet.", Agent: "test"}
	opts.Worktree = wts[0]
	if _, err := Finish(cfg, opts); err != nil {
		t.Fatal(err)
	}
	opts.Worktree = wts[1]
	res, err := Finish(cfg, opts)
	if err != nil || !res.AlreadyApplied {
		t.Fatalf("expected AlreadyApplied, got %+v (err=%v)", res, err)
	}
}

// A fast-forward interrupted after Git moved HEAD (crash, timeout, or a failing
// post-merge hook) must not look like a manual commit on the next run.
func TestInterruptedFastForwardReconciles(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	wt, err := Begin(cfg, "interrupted-ff")
	if err != nil {
		t.Fatal(err)
	}
	up, err := Begin(cfg, "upstream")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, up, "travel/README.md", "# Travel\n\nUpdated.\n")
	if _, err := Finish(cfg, FinishOptions{Worktree: up, Area: "travel", Summary: "Update travel index", Why: "Adds a line to the travel index.", Agent: "test"}); err != nil {
		t.Fatal(err)
	}

	// A post-merge hook that stops the merge makes it exit non-zero after HEAD has
	// already moved.
	installKillingHook(t, cfg.RepoDir, "post-merge")
	writeTestFile(t, wt, "tasks.md", "# Tasks\n\n- [ ] Initial item\n- [ ] After hook\n")
	opts := FinishOptions{Worktree: wt, Area: "tasks", Summary: "Add task", Why: "Checks recovery from a failing post-merge hook."}
	// The first attempt fast-forwards and then fails validation (no --agent); the
	// retry must not mistake the fast-forwarded HEAD for a manual commit.
	if _, err := Finish(cfg, opts); err == nil || !strings.Contains(err.Error(), "--agent") {
		t.Fatalf("expected missing --agent failure, got %v", err)
	}
	opts.Agent = "test"
	if _, err := Finish(cfg, opts); err != nil {
		t.Fatalf("finish with failing post-merge hook: %v", err)
	}
	mustGit(t, cfg.RepoDir, "config", "--unset", "core.hooksPath")

	// Simulate a crash after the merge but before the session was updated.
	wt2, err := Begin(cfg, "crash-ff")
	if err != nil {
		t.Fatal(err)
	}
	up2, err := Begin(cfg, "upstream-2")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, up2, "travel/README.md", "# Travel\n\nUpdated again.\n")
	if _, err := Finish(cfg, FinishOptions{Worktree: up2, Area: "travel", Summary: "Update travel index again", Why: "Another line for the travel index.", Agent: "test"}); err != nil {
		t.Fatal(err)
	}
	from := mustGit(t, wt2, "rev-parse", "HEAD")
	to := mustGit(t, wt2, "rev-parse", "origin/main")
	sess, err := readSession(wt2)
	if err != nil {
		t.Fatal(err)
	}
	sess.FastForwardFrom, sess.FastForwardTo = from, to
	if err := writeSession(wt2, sess); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, wt2, "tasks.md", "# Tasks\n\n- [ ] Initial item\n- [ ] After hook\n- [ ] After crash\n")
	mustGit(t, wt2, "merge", "--ff-only", "--quiet", to)
	opts.Worktree, opts.Summary = wt2, "Add another task"
	if _, err := Finish(cfg, opts); err != nil {
		t.Fatalf("finish after interrupted fast-forward: %v", err)
	}
}

// An edit staged by an earlier failed kb finish, which upstream then makes too, is
// reported as already applied rather than silently absorbed by the fast-forward.
func TestStagedIdenticalEditReportsAlreadyApplied(t *testing.T) {
	cfg, _ := setupTestRepo(t)
	content := "# Tasks\n\n- [ ] Initial item\n- [ ] Same task\n"
	wtA, err := Begin(cfg, "same-a")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, wtA, "tasks.md", content)
	opts := FinishOptions{Worktree: wtA, Area: "tasks", Summary: "Add same task", Why: "Both agents add the same task."}
	if _, err := Finish(cfg, opts); err == nil || !strings.Contains(err.Error(), "--agent") {
		t.Fatalf("expected missing --agent failure, got %v", err)
	}

	wtB, err := Begin(cfg, "same-b")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, wtB, "tasks.md", content)
	if _, err := Finish(cfg, FinishOptions{Worktree: wtB, Area: "tasks", Summary: "Add same task", Why: "Both agents add the same task.", Agent: "B"}); err != nil {
		t.Fatal(err)
	}

	opts.Agent = "A"
	res, err := Finish(cfg, opts)
	if err != nil || !res.AlreadyApplied {
		t.Fatalf("expected AlreadyApplied, got %+v (err=%v)", res, err)
	}
}

// Git for Windows defaults to core.autocrlf=true. Edit worktrees must still be checked out
// with the committed LF endings, or every page would fail the line ending check, and the
// main checkout must keep following the user's setting so that it can still be synced.
func TestAutoCRLFCheckout(t *testing.T) {
	cfg, bare := setupTestRepo(t)
	main := filepath.Join(t.TempDir(), "crlf-main")
	mustGit(t, bare, "clone", "-q", "-c", "core.autocrlf=true", "-c", "user.name=Test User", "-c", "user.email=test@example.com", bare, main)
	cfg.RepoDir = main
	read := func(dir, rel string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if got := read(main, "tasks.md"); !strings.Contains(got, "\r\n") {
		t.Fatalf("expected the test's main checkout to use CRLF, got %q", got)
	}

	wt, err := Begin(cfg, "crlf")
	if err != nil {
		t.Fatal(err)
	}
	if got := read(wt, "tasks.md"); strings.Contains(got, "\r") {
		t.Fatalf("worktree was checked out with CRLF: %q", got)
	}
	const content = "# Tasks\n\n- [ ] Initial item\n- [ ] New item\n"
	opts := FinishOptions{Worktree: wt, Area: "tasks", Summary: "Add new item", Why: "Checks line endings with autocrlf on.", Agent: "test"}
	writeTestFile(t, wt, "tasks.md", strings.ReplaceAll(content, "\n", "\r\n"))
	if _, err := Finish(cfg, opts); err == nil || !strings.Contains(err.Error(), "tasks.md: contains CRLF") {
		t.Fatalf("expected a CRLF issue for the edited page only, got %v", err)
	} else if strings.Contains(err.Error(), "README.md") {
		t.Fatalf("untouched pages should pass, got %v", err)
	}
	writeTestFile(t, wt, "tasks.md", content)
	res, err := Finish(cfg, opts)
	if err != nil || res.SyncErr != nil || !res.SyncResult.Synced {
		t.Fatalf("finish: %+v err=%v", res, err)
	}
	if got := mustGit(t, bare, "show", "main:tasks.md"); got != strings.TrimSpace(content) {
		t.Fatalf("committed content is %q", got)
	}
	if got := read(main, "tasks.md"); got != strings.ReplaceAll(content, "\n", "\r\n") {
		t.Fatalf("main checkout has %q", got)
	}
	if st := mustGit(t, main, "status", "--porcelain"); st != "" {
		t.Fatalf("main checkout is dirty:\n%s", st)
	}
}

func TestReplaceFileOverwrites(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, dir, "old", "old")
	writeTestFile(t, dir, "new", "new")
	if err := replaceFile(filepath.Join(dir, "new"), filepath.Join(dir, "old")); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "old")); err != nil || string(data) != "new" {
		t.Fatalf("got %q, %v", data, err)
	}
}
