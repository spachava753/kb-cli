package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestMain keeps tests away from the real user config and wiki on this machine.
func TestMain(m *testing.M) {
	tmp, err := os.MkdirTemp("", "kb-cli-test-")
	if err != nil {
		panic(err)
	}
	os.Setenv("KB_CONFIG", filepath.Join(tmp, "no-such-config.json"))
	os.Setenv("KB_REPO", filepath.Join(tmp, "no-such-wiki"))
	for _, k := range []string{"KB_WORKTREES_DIR", "KB_REMOTE", "KB_BRANCH", "KB_AGENT"} {
		os.Unsetenv(k)
	}
	code := m.Run()
	os.RemoveAll(tmp)
	os.Exit(code)
}

func runCLI(args ...string) (code int, stdout, stderr string) {
	var outBuf, errBuf bytes.Buffer
	code = run(args, strings.NewReader(""), &outBuf, &errBuf)
	return code, outBuf.String(), errBuf.String()
}

func TestHelpAndGuideExitZeroOnStdout(t *testing.T) {
	cases := [][]string{
		{"--help"},
		{"help"},
		{"guide"},
		{"help", "finish"},
		{"finish", "--help"},
		{"begin", "--help"},
		{"abort", "--help"},
		{"check", "--help"},
		{"backlinks", "--help"},
		{"sync", "--help"},
		{"watch", "--help"},
		{"log", "--help"},
		{"areas", "--help"},
		{"init", "--help"},
		{"config", "--help"},
	}
	for _, args := range cases {
		code, stdout, stderr := runCLI(args...)
		if code != 0 {
			t.Errorf("kb %v: expected exit 0, got %d (stderr=%q)", args, code, stderr)
		}
		if strings.TrimSpace(stdout) == "" {
			t.Errorf("kb %v: expected help output on stdout, got empty (stderr=%q)", args, stderr)
		}
		if stderr != "" {
			t.Errorf("kb %v: expected empty stderr, got %q", args, stderr)
		}
	}
}

func TestRejectUnexpectedPositionalArgsAndConflictingFlags(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"log with stray positional arg", []string{"log", "travel", "-n", "2"}},
		{"areas with too many args", []string{"areas", "foo", "bar"}},
		{"sync with stray arg", []string{"sync", "extra"}},
		{"watch with stray arg", []string{"watch", "extra"}},
		{"guide with stray arg", []string{"guide", "extra"}},
		{"finish with both --why and --why-file", []string{"finish", "/tmp/wt", "--area", "tasks", "--summary", "Test", "--why", "body", "--why-file", "-"}},
		{"finish stops reordering after --", []string{"finish", "--", "--area", "tasks"}},
		{"log with malformed --trailer", []string{"log", "--trailer", "novalue"}},
		{"log with negative -n", []string{"log", "-n", "-1"}},
		{"init with too many args", []string{"init", "a", "b"}},
		{"unknown command", []string{"frobnicate"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, _, _ := runCLI(tc.args...)
			if code != 2 {
				t.Fatalf("kb %v: expected exit 2, got %d", tc.args, code)
			}
		})
	}
}

func TestCheckAndAreasRejectSubdirectory(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command("git", "-C", dir, "init", "-b", "main")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}

	code, _, stderr := runCLI("check", sub)
	if code != 2 || !strings.Contains(stderr, "subdirectory") {
		t.Fatalf("kb check <subdir>: expected exit 2 with subdirectory message, got code=%d stderr=%q", code, stderr)
	}

	code, _, stderr = runCLI("areas", sub)
	if code != 2 || !strings.Contains(stderr, "subdirectory") {
		t.Fatalf("kb areas <subdir>: expected exit 2 with subdirectory message, got code=%d stderr=%q", code, stderr)
	}

	code, _, stderr = runCLI("--repo", dir, "backlinks", "does_not_exist.md")
	if code != 2 || !strings.Contains(stderr, "does not exist") {
		t.Fatalf("kb backlinks missing: expected exit 2, got code=%d stderr=%q", code, stderr)
	}

	// Regression: absolute path inside a DIFFERENT Git repo must be rejected as outside wiki root.
	foreign := t.TempDir()
	cmd2 := exec.Command("git", "-C", foreign, "init", "-b", "main")
	if out, err := cmd2.CombinedOutput(); err != nil {
		t.Fatalf("git init foreign: %v %s", err, out)
	}
	foreignFile := filepath.Join(foreign, "note.md")
	if err := os.WriteFile(foreignFile, []byte("# Foreign\n"), 0644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runCLI("--repo", dir, "backlinks", foreignFile)
	if code != 2 || !strings.Contains(stderr, "outside wiki root") {
		t.Fatalf("kb backlinks foreign repo: expected exit 2 with 'outside wiki root', got code=%d stderr=%q", code, stderr)
	}
}

func gitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test User", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test User", "GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestInitConfigGuideAndEndToEnd(t *testing.T) {
	t.Setenv("GIT_AUTHOR_NAME", "Test User")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Test User")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")
	base := t.TempDir()
	wiki := filepath.ToSlash(filepath.Join(base, "notes")) // kb prints forward slashes on Windows too
	bare := filepath.Join(base, "notes.git")

	code, stdout, stderr := runCLI("--repo", wiki, "init")
	if code != 0 || !strings.Contains(stdout, "created wiki at "+wiki) {
		t.Fatalf("init: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	// A second init into the non-empty folder must refuse.
	if code, _, stderr := runCLI("init", wiki); code != 1 || !strings.Contains(stderr, "not empty") {
		t.Fatalf("second init: code=%d stderr=%q", code, stderr)
	}
	// The starter wiki passes its own checks.
	if code, stdout, stderr := runCLI("check", wiki); code != 0 {
		t.Fatalf("check after init: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	gitCmd(t, base, "init", "--bare", "-b", "main", bare)
	gitCmd(t, wiki, "remote", "add", "origin", bare)
	gitCmd(t, wiki, "push", "-u", "origin", "main")

	code, stdout, _ = runCLI("--repo", wiki, "config")
	if code != 0 || !strings.Contains(stdout, "worktrees_dir: "+wiki+"-worktrees") || !strings.Contains(stdout, `"root_scopes"`) {
		t.Fatalf("config: code=%d stdout=%q", code, stdout)
	}
	code, stdout, _ = runCLI("--repo", wiki, "guide")
	if code != 0 || !strings.Contains(stdout, "Upstream:      origin/main") || !strings.Contains(stdout, "  - wiki: *") || strings.Contains(stdout, "Warning") {
		t.Fatalf("guide: code=%d stdout=%q", code, stdout)
	}

	// Git for Windows defaults to autocrlf=true; the starter .gitattributes keeps a clone usable.
	clone := filepath.Join(base, "clone")
	gitCmd(t, base, "-c", "core.autocrlf=true", "clone", "-q", bare, clone)
	if code, stdout, stderr := runCLI("check", clone); code != 0 {
		t.Fatalf("check of an autocrlf clone: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	code, stdout, stderr = runCLI("--repo", wiki, "begin", "first note")
	if code != 0 {
		t.Fatalf("begin: code=%d stderr=%q", code, stderr)
	}
	wt := strings.TrimSpace(stdout)
	if !strings.HasPrefix(wt, wiki+"-worktrees/edit-first-note-") {
		t.Fatalf("unexpected worktree path %q", wt)
	}
	mustWrite := func(rel, content string) {
		t.Helper()
		p := filepath.Join(wt, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("recipes/README.md", "# Recipes\n\n- [Bread](bread.md)\n")
	mustWrite("recipes/bread.md", "# Bread\n\nFlour, water, salt, time.\n")

	// The root README must link the new folder, so finish fails first.
	code, _, stderr = runCLI("--repo", wiki, "finish", wt, "--area", "recipes", "--summary", "Add bread recipe", "--why", "Started a recipes section with a basic loaf.", "--agent", "test")
	if code != 1 || !strings.Contains(stderr, "root README.md does not link to recipes/README.md") {
		t.Fatalf("finish without index link: code=%d stderr=%q", code, stderr)
	}
	mustWrite("README.md", "# Wiki\n\n- [Recipes](recipes/README.md)\n")
	whyFile := filepath.Join(base, "why.txt")
	if err := os.WriteFile(whyFile, []byte("\ufeffStarted a recipes section with a basic loaf.\r\nSecond line.\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runCLI("--repo", wiki, "finish", wt, "--area", "recipes", "--summary", "Add bread recipe", "--why-file", whyFile, "--agent", "test")
	if code != 0 || !strings.Contains(stdout, "recipes: Add bread recipe") {
		t.Fatalf("finish: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(wiki, "recipes", "bread.md")); err != nil {
		t.Fatalf("main checkout not synced: %v", err)
	}

	code, stdout, _ = runCLI("--repo", wiki, "log", "--trailer", "Agent=test")
	if code != 0 || !strings.Contains(stdout, "- recipes: Add bread recipe (") || !strings.Contains(stdout, "[test]") || !strings.Contains(stdout, "  Started a recipes section") || strings.Contains(stdout, "\ufeff") || strings.Contains(stdout, "\r") {
		t.Fatalf("log: code=%d stdout=%q", code, stdout)
	}
	if code, stdout, _ := runCLI("--repo", wiki, "backlinks", "recipes/bread.md"); code != 0 || strings.TrimSpace(stdout) != "recipes/README.md" {
		t.Fatalf("backlinks: code=%d stdout=%q", code, stdout)
	}
}

func TestInvalidWikiConfigIsReported(t *testing.T) {
	dir := t.TempDir()
	gitCmd(t, dir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, ".kb.json"), []byte(`{"root_scope": {}}`), 0644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runCLI("check", dir)
	if code != 1 || !strings.Contains(stderr, `unknown field "root_scope"`) {
		t.Fatalf("expected unknown field error, got code=%d stderr=%q", code, stderr)
	}
	if err := os.WriteFile(filepath.Join(dir, ".kb.json"), []byte(`{"trailers": [{"key": "X", "env": "GITHUB_TOKEN"}]}`), 0644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runCLI("check", dir)
	if code != 1 || !strings.Contains(stderr, "trailers can only be set in the user config") {
		t.Fatalf("expected trailers rejection, got code=%d stderr=%q", code, stderr)
	}

	// An ignored .kb.json would apply locally but never be committed.
	if err := os.WriteFile(filepath.Join(dir, ".kb.json"), []byte(`{"naming": {"enabled": false}}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("*.json\n"), 0644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runCLI("check", dir)
	if code != 1 || !strings.Contains(stderr, "is ignored by Git") {
		t.Fatalf("expected ignored-config error, got code=%d stderr=%q", code, stderr)
	}
}
