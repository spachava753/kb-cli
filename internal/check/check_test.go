package check

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spachava753/kb-cli/internal/config"
)

// testConfig is a wiki with closed root scopes for a task list and a reading list,
// tasks.md and reading_list.md riding along with folder commits, and tooling folders
// exempt from the index (and tools/ from naming) checks.
var testConfig = func() config.Wiki {
	w := config.DefaultWiki()
	w.RootScopes = map[string][]string{
		"tasks":        {"tasks.md"},
		"reading_list": {"reading_list.md"},
		"wiki":         {"AGENTS.md", "CLAUDE.md", "README.md", ".gitignore", config.FileName},
	}
	w.RideAlongFiles = []string{"README.md", "tasks.md", "reading_list.md"}
	w.IndexExemptDirs = []string{"skills", "tools"}
	w.Naming.ExemptDirs = []string{"tools"}
	return w
}()

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func makeMiniWiki(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeFile(t, root, ".gitignore", "*.tmp\n")
	writeFile(t, root, "README.md", "# Wiki\n\n- [Travel](travel/README.md)\n- [Computers](computers/README.md)\n- [Tasks](tasks.md)\n- [Reading list](reading_list.md)\n")
	writeFile(t, root, "AGENTS.md", "# Agents\n")
	writeFile(t, root, "tasks.md", "# Tasks\n\n- [ ] Something\n")
	writeFile(t, root, "reading_list.md", "# Reading list\n")
	writeFile(t, root, "travel/README.md", "# Travel\n\n- [Lisbon](lisbon/README.md)\n")
	writeFile(t, root, "travel/lisbon/README.md", "# Lisbon\n\nSee [Picking dates](#picking-dates).\n\n## Picking dates\n\nSometime in spring.\n")
	writeFile(t, root, "computers/README.md", "# Computers\n\n- [laptop](laptop/notes.md)\n")
	writeFile(t, root, "computers/laptop/notes.md", "# Laptop\n\nDetails here.\n")
	writeFile(t, root, "skills/kb/SKILL.md", "---\nname: kb\ndescription: Wiki skill\n---\n\n# KB\n")
	writeFile(t, root, "tools/kb/main.go", "package main\n")
	return root
}

func joinIssues(issues []Issue) string {
	msgs := make([]string, len(issues))
	for i, iss := range issues {
		msgs[i] = iss.String()
	}
	return strings.Join(msgs, "\n")
}

func TestCheckRepoClean(t *testing.T) {
	root := makeMiniWiki(t)
	issues, err := CheckRepo(root, testConfig)
	if err != nil {
		t.Fatalf("CheckRepo error: %v", err)
	}
	if len(issues) != 0 {
		t.Fatalf("expected 0 issues, got: %v", issues)
	}
}

func TestCheckRepoDetectsBrokenLinksAnchorsOrphansAndSelfLink(t *testing.T) {
	root := makeMiniWiki(t)
	writeFile(t, root, "travel/lisbon/README.md", "# Lisbon\n\n[Missing](nope.md) and [Bad anchor](#does-not-exist) and [Empty]().\n")
	writeFile(t, root, "travel/orphan.md", "# Orphan\n\n[Self](orphan.md)\n")
	writeFile(t, root, "tools/kb/README.md", "# Tool\n\n[Broken](missing_doc.md)\n")

	issues, err := CheckRepo(root, testConfig)
	if err != nil {
		t.Fatalf("CheckRepo error: %v", err)
	}
	joined := joinIssues(issues)
	for _, want := range []string{
		"broken relative link -> nope.md",
		"broken heading anchor #does-not-exist",
		"empty link destination",
		"travel/orphan.md: not linked from any page",
		"tools/kb/README.md:3: broken relative link -> missing_doc.md",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected issue containing %q, got:\n%s", want, joined)
		}
	}
}

func TestCheckMarkdownHygieneValidRegressions(t *testing.T) {
	root := makeMiniWiki(t)
	// Valid Setext H1 underline (=======), duplicate heading slug reservation (A, A-1, A -> #a-2),
	// and list-indented fenced code block with '#' comment.
	validMD := strings.Join([]string{
		"Title",
		"=======",
		"",
		"Links: [first](#a), [second](#a-1), [third](#a-2), [home](../../).",
		"",
		"## A",
		"",
		"## A-1",
		"",
		"## A",
		"",
		"Indented literal triple-backticks (valid indented code block, not an open fence):",
		"",
		"    ```",
		"",
		"Top-level fenced block containing a quoted triple-backtick line (must not falsely close):",
		"",
		"```md",
		"> ```",
		"```",
		"",
		"10. Step with code:",
		"    ```sh",
		"    #NotAHeading",
		"    [not a] (link)",
		"    ```",
		"",
	}, "\n")
	writeFile(t, root, "computers/laptop/notes.md", validMD)

	issues, err := CheckRepo(root, testConfig)
	if err != nil {
		t.Fatalf("CheckRepo error: %v", err)
	}
	if len(issues) != 0 {
		t.Fatalf("expected 0 issues for valid Markdown regressions, got:\n%s", joinIssues(issues))
	}
}

// A page saved with CRLF gets the line ending issue plus the same issues as its LF
// version, and its headings, links, tables and fences are still understood.
func TestCRLFReportsSameIssuesAsLF(t *testing.T) {
	const links = "[anchor](#picking-dates) [other](../README.md#travel)\n\n## Picking dates\n\n"
	for name, md := range map[string]string{
		"valid": "# Lisbon\n\n" + links + "| A | B |\n| - | - |\n| 1 | 2 |\n\n```sh\n# code\n```\n",
		"bad":   "# Lisbon\n\n" + links + "[gone](nope.md)\n\n#\n\n| A | B |\n| - | - |\n| 1 | 2 | 3 |\n\n<<<<<<< HEAD\nfoo\n=======\nbar\n>>>>>>> other\n\n```go\nunclosed\n",
	} {
		t.Run(name, func(t *testing.T) {
			issuesFor := func(content string) string {
				root := makeMiniWiki(t)
				writeFile(t, root, "travel/lisbon/README.md", content)
				issues, err := CheckRepo(root, testConfig)
				if err != nil {
					t.Fatal(err)
				}
				return joinIssues(issues)
			}
			lf := issuesFor(md)
			if (lf == "") != (name == "valid") {
				t.Fatalf("unexpected issues with LF:\n%s", lf)
			}
			crlf := issuesFor(strings.ReplaceAll(md, "\n", "\r\n"))
			const crlfIssue = "[markdown] travel/lisbon/README.md: contains CRLF (Windows) line endings; use LF"
			if !strings.Contains(crlf, crlfIssue) {
				t.Fatalf("expected CRLF issue, got:\n%s", crlf)
			}
			rest := strings.Trim(strings.Replace(crlf, crlfIssue, "", 1), "\n")
			if rest = strings.ReplaceAll(rest, "\n\n", "\n"); rest != lf {
				t.Errorf("issues differ.\nLF:\n%s\n\nCRLF:\n%s", lf, rest)
			}
		})
	}
}

func TestWindowsAbsoluteLinksRejected(t *testing.T) {
	root := makeMiniWiki(t)
	writeFile(t, root, "computers/laptop/notes.md", "# Laptop\n\n"+
		"[a](C:/Users/me/kb/x.md) "+
		"[b](d:%5Cnotes%5Cx.md) "+
		"[c](C:\\_notes\\x.md) "+
		"[d](C:notes.md) "+
		"[e](\\\\\\\\server\\\\share\\\\x.md) "+
		"[f](%5C%5Cserver%5Cshare%5Cx.md) "+
		"[g](//server/share/x.md) "+
		"[h](\\notes.md) "+
		"[mail](mailto:me@example.com)\n")
	issues, err := CheckRepo(root, testConfig)
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 8 {
		t.Fatalf("expected 8 absolute link issues, got %d:\n%s", len(issues), joinIssues(issues))
	}
	for _, iss := range issues {
		if !strings.Contains(iss.Message, "absolute link") {
			t.Errorf("expected absolute link issue, got: %s", iss)
		}
	}
}

func TestCheckMarkdownHygieneShortTableDelimiterAndConflicts(t *testing.T) {
	root := makeMiniWiki(t)
	badMD := "#NoSpace\n\n[broken] (https://example.com)\n\n| A | B |\n| - | - |\n| 1 | 2 | 3 |\n\n<<<<<<< HEAD\nfoo\n=======\nbar\n>>>>>>> other\n\n```go\nunclosed\n"
	writeFile(t, root, "computers/laptop/notes.md", badMD)

	issues, err := CheckRepo(root, testConfig)
	if err != nil {
		t.Fatalf("CheckRepo error: %v", err)
	}
	joined := joinIssues(issues)
	for _, want := range []string{
		"heading must have a space",
		"space between ']' and '('",
		"table row has 3 columns, expected 2",
		"unresolved Git conflict marker",
		"unclosed fenced code block",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected issue %q in:\n%s", want, joined)
		}
	}
}

// symlink creates a symlink, or skips the test on a Windows account that may not
// (it needs administrator rights or developer mode).
func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("cannot create symlinks: %v", err)
		}
		t.Fatal(err)
	}
}

// A symlink must be rejected without following it.
func TestSymlinkRejected(t *testing.T) {
	root := makeMiniWiki(t)
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("# Secret\n"), 0644); err != nil {
		t.Fatal(err)
	}
	symlink(t, outside, filepath.Join(root, "computers/laptop/link.md"))
	writeFile(t, root, "computers/README.md", "# Computers\n\n- [laptop](laptop/notes.md)\n- [link](laptop/link.md)\n")
	issues, err := CheckRepo(root, testConfig)
	if err != nil {
		t.Fatal(err)
	}
	if joined := joinIssues(issues); !strings.Contains(joined, "[file] computers/laptop/link.md: symlinks are not allowed") {
		t.Fatalf("expected symlink issue, got:\n%s", joined)
	}
}

func TestCheckDotfilesSecretsNamingAndSize(t *testing.T) {
	root := makeMiniWiki(t)

	// Dotfile secret inside tools/kb/.env must be caught.
	secretVal := "TOKEN=" + "ghp_" + "1234567890abcdefghij123456\n"
	writeFile(t, root, "tools/kb/.env", secretVal)

	writeFile(t, root, "computers/laptop/Bad Name.md", "# Bad\n")
	writeFile(t, root, "computers/README.md", "# Computers\n\n- [laptop](laptop/notes.md)\n- [bad](laptop/Bad%20Name.md)\n")

	// Oversized file > 1 MiB.
	big := strings.Repeat("a", int(config.DefaultMaxFileBytes)+10) + "\n"
	writeFile(t, root, "computers/laptop/notes.md", big)

	issues, err := CheckRepo(root, testConfig)
	if err != nil {
		t.Fatal(err)
	}
	joined := joinIssues(issues)
	for _, want := range []string{
		"[secret] tools/kb/.env:1:",
		"[naming] computers/laptop/Bad Name.md:",
		"[size] computers/laptop/notes.md:",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected issue containing %q, got:\n%s", want, joined)
		}
	}
}

func TestValidateCommitStrictAreasAndRenames(t *testing.T) {
	root := makeMiniWiki(t)

	cases := []struct {
		name    string
		area    string
		summary string
		why     string
		staged  []StagedFile
		wantErr string
	}{
		{
			name:    "valid subarea with parent and root README ride-along",
			area:    "travel/lisbon",
			summary: "Add tram notes",
			why:     "Recorded tram routes and ticket rules for the trip.",
			staged: []StagedFile{
				{Status: "M", Path: "travel/lisbon/README.md"},
				{Status: "M", Path: "travel/README.md"},
				{Status: "M", Path: "README.md"},
			},
		},
		{
			name:    "valid skills folder area",
			area:    "skills/kb",
			summary: "Update workflow instructions",
			why:     "Simplified reading guidance now that kb watch runs in the background.",
			staged:  []StagedFile{{Status: "M", Path: "skills/kb/SKILL.md"}},
		},
		{
			name:    "valid tools folder area",
			area:    "tools/kb",
			summary: "Fix heading anchor slugger",
			why:     "Aligned slug generation with GitHub rules for punctuation.",
			staged:  []StagedFile{{Status: "M", Path: "tools/kb/main.go"}},
		},
		{
			name:    "valid wiki root meta",
			area:    "wiki",
			summary: "Update root AGENTS instructions",
			why:     "Pointed agents to the kb skill and Go CLI for all wiki edits.",
			staged:  []StagedFile{{Status: "M", Path: "AGENTS.md"}, {Status: "M", Path: "README.md"}},
		},
		{
			name:    "reject wiki for content files",
			area:    "wiki",
			summary: "Cross-cutting update",
			why:     "Tried to mix root and travel files in one commit.",
			staged:  []StagedFile{{Status: "M", Path: "AGENTS.md"}, {Status: "M", Path: "travel/README.md"}},
			wantErr: "root scope \"wiki\" may only change",
		},
		{
			name:    "reject cross-cutting content folders",
			area:    "travel",
			summary: "Update travel and computers",
			why:     "Mixed two unrelated folders in one commit.",
			staged:  []StagedFile{{Status: "M", Path: "travel/README.md"}, {Status: "M", Path: "computers/laptop/notes.md"}},
			wantErr: "outside area",
		},
		{
			name:    "reject cross-area rename under destination area",
			area:    "travel",
			summary: "Move note from computers to travel",
			why:     "Attempted to move a file across top-level areas in one commit.",
			staged:  []StagedFile{{Status: "R", Old: "computers/laptop/notes.md", Path: "travel/notes.md"}},
			wantErr: "computers/laptop/notes.md: file is outside area",
		},
		{
			name:    "reject cross-subarea rename under destination subarea",
			area:    "travel/lisbon",
			summary: "Move note between travel subareas",
			why:     "Attempted to move a note from porto into lisbon under one subarea.",
			staged:  []StagedFile{{Status: "R", Old: "travel/porto/a.md", Path: "travel/lisbon/a.md"}},
			wantErr: "travel/porto/a.md: file is outside sub-area",
		},
		{
			name:    "reject tasks with extra file",
			area:    "tasks",
			summary: "Check off an item",
			why:     "Marked the item done and tweaked README.",
			staged:  []StagedFile{{Status: "M", Path: "tasks.md"}, {Status: "M", Path: "README.md"}},
			wantErr: "matching tasks.md",
		},
		{
			name:    "reject trailing period and lowercase summary",
			area:    "tasks",
			summary: "add new task.",
			why:     "Need to track a new follow-up item.",
			staged:  []StagedFile{{Status: "M", Path: "tasks.md"}},
			wantErr: "uppercase",
		},
		{
			name:    "lowercase summary gets a capitalized suggestion",
			area:    "tasks",
			summary: "add new task",
			why:     "Need to track a new follow-up item.",
			staged:  []StagedFile{{Status: "M", Path: "tasks.md"}},
			wantErr: `must start with an uppercase letter or digit (for example "Add new task")`,
		},
		{
			name:    "overlong subject reports the summary budget for the area",
			area:    "travel/lisbon",
			summary: "Add tram routes, ticket prices, and the late-night bus schedule notes",
			why:     "Recorded transit details for the trip.",
			staged:  []StagedFile{{Status: "M", Path: "travel/lisbon/README.md"}},
			wantErr: `is 84 chars (max 72); with area "travel/lisbon" the summary may have at most 57 chars, and it has 69`,
		},
		{
			name:    "overlong summary without an area reports the general budget",
			area:    "",
			summary: "Add tram routes, ticket prices, and the late-night bus schedule notes too",
			why:     "Recorded transit details for the trip.",
			staged:  []StagedFile{{Status: "M", Path: "tasks.md"}},
			wantErr: `the summary has 73 chars and may have at most 70 minus the area's length`,
		},
		{
			name:    "area too long for any summary",
			area:    strings.Repeat("a", 71),
			summary: "Add notes",
			why:     "Recorded transit details for the trip.",
			staged:  []StagedFile{{Status: "M", Path: "tasks.md"}},
			wantErr: "leaves no room for a summary",
		},
		{
			name:    "reject missing why",
			area:    "tasks",
			summary: "Add new task",
			why:     "",
			staged:  []StagedFile{{Status: "M", Path: "tasks.md"}},
			wantErr: "--why body is required",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issues, err := ValidateCommit(root, testConfig, tc.area, tc.summary, tc.why, tc.staged)
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if tc.wantErr == "" {
				if len(issues) != 0 {
					t.Fatalf("expected 0 issues, got: %v", issues)
				}
				return
			}
			joined := joinIssues(issues)
			if !strings.Contains(joined, tc.wantErr) {
				t.Fatalf("expected error containing %q, got:\n%s", tc.wantErr, joined)
			}
		})
	}
}

func TestValidateCommitNoSuggestionForUncasedFirstRune(t *testing.T) {
	root := makeMiniWiki(t)
	issues, err := ValidateCommit(root, testConfig, "tasks", "- add new task", "Need to track a new follow-up item.", []StagedFile{{Status: "M", Path: "tasks.md"}})
	if err != nil {
		t.Fatal(err)
	}
	joined := joinIssues(issues)
	if !strings.Contains(joined, "must start with an uppercase letter or digit") || strings.Contains(joined, "for example") {
		t.Fatalf("expected the capital-letter issue without a suggestion, got:\n%s", joined)
	}
}

func TestBacklinksFileDirectoryAndMissing(t *testing.T) {
	root := makeMiniWiki(t)

	links, err := Backlinks(root, "travel/lisbon/README.md", testConfig)
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || links[0] != "travel/README.md" {
		t.Fatalf("expected [travel/README.md], got %v", links)
	}

	dirLinks, err := Backlinks(root, "travel/lisbon", testConfig)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirLinks) != 1 || dirLinks[0] != "travel/README.md" {
		t.Fatalf("expected directory backlinks [travel/README.md], got %v", dirLinks)
	}

	if _, err := Backlinks(root, "does_not_exist.md", testConfig); err == nil {
		t.Fatal("expected error for nonexistent Backlinks target")
	}
}

// Regression: a tracked directory replaced in the working tree by a symlink to an external directory
// must be rejected by both CheckRepo and Backlinks without reading outside the wiki.
func TestGitIndexSymlinkedAncestorRejected(t *testing.T) {
	root := makeMiniWiki(t)
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=t@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-b", "main")
	run("add", "-A")
	run("commit", "-m", "init")

	outsideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(outsideDir, "notes.md"), []byte("# Outside secret\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(root, "computers/laptop")); err != nil {
		t.Fatal(err)
	}
	symlink(t, outsideDir, filepath.Join(root, "computers/laptop"))

	issues, err := CheckRepo(root, testConfig)
	if err != nil {
		t.Fatalf("CheckRepo error: %v", err)
	}
	joined := joinIssues(issues)
	if !strings.Contains(joined, "traverses symlink") {
		t.Fatalf("expected symlinked ancestor issue, got:\n%s", joined)
	}

	if _, err := Backlinks(root, "computers/laptop/notes.md", testConfig); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected Backlinks to reject symlinked ancestor, got: %v", err)
	}
}

// Regression: replacing a tracked file with a directory (and vice versa) in a real Git checkout
// must not fail CheckFileSafety or CheckRepo with non-regular file / ENOTDIR errors.
func TestGitFileDirectoryReplacementDirections(t *testing.T) {
	root := makeMiniWiki(t)
	writeFile(t, root, "tools/kb/helper", "v1\n")

	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=t@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-b", "main")
	run("add", "-A")
	run("commit", "-m", "init")

	// Direction 1: tracked file `tools/kb/helper` replaced on disk by directory `tools/kb/helper/main.go`.
	if err := os.Remove(filepath.Join(root, "tools/kb/helper")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "tools/kb/helper/main.go", "package helper\n")

	if issues, err := CheckFileSafety(root, testConfig); err != nil || len(issues) != 0 {
		t.Fatalf("file->dir CheckFileSafety failed: err=%v issues=%v", err, issues)
	}
	if issues, err := CheckRepo(root, testConfig); err != nil || len(issues) != 0 {
		t.Fatalf("file->dir CheckRepo failed: err=%v issues=%v", err, issues)
	}

	run("add", "-A")
	run("commit", "-m", "file to dir")

	// Direction 2: tracked directory `tools/kb/helper/main.go` replaced on disk by regular file `tools/kb/helper`.
	if err := os.RemoveAll(filepath.Join(root, "tools/kb/helper")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "tools/kb/helper", "v2\n")

	if issues, err := CheckFileSafety(root, testConfig); err != nil || len(issues) != 0 {
		t.Fatalf("dir->file CheckFileSafety failed: err=%v issues=%v", err, issues)
	}
	if issues, err := CheckRepo(root, testConfig); err != nil || len(issues) != 0 {
		t.Fatalf("dir->file CheckRepo failed: err=%v issues=%v", err, issues)
	}
}

// Regression: both an untracked embedded Git repository AND a staged 160000 gitlink
// must be explicitly rejected by CheckFileSafety and CheckRepo.
func TestEmbeddedGitRepoAndGitlinkRejected(t *testing.T) {
	root := makeMiniWiki(t)
	runIn := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=t@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
		}
	}
	runIn(root, "init", "-b", "main")
	runIn(root, "add", "-A")
	runIn(root, "commit", "-m", "init")

	// 1. Untracked embedded Git repo under tools/kb/subrepo.
	sub := filepath.Join(root, "tools/kb/subrepo")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}
	runIn(sub, "init", "-b", "main")
	writeFile(t, sub, "a.go", "package sub\n")
	runIn(sub, "add", "-A")
	runIn(sub, "commit", "-m", "sub init")

	issues, err := CheckFileSafety(root, testConfig)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(joinIssues(issues), "embedded git repository") {
		t.Fatalf("expected untracked embedded repo to be rejected by CheckFileSafety, got: %v", issues)
	}
	repoIssues, err := CheckRepo(root, testConfig)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(joinIssues(repoIssues), "embedded git repository") {
		t.Fatalf("expected untracked embedded repo to be rejected by CheckRepo, got: %v", repoIssues)
	}

	// 2. Staged 160000 gitlink (even if its working-tree directory is empty with no .git inside).
	runIn(root, "add", "tools/kb/subrepo")
	if err := os.RemoveAll(filepath.Join(sub, ".git")); err != nil {
		t.Fatal(err)
	}
	issues, err = CheckFileSafety(root, testConfig)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(joinIssues(issues), "embedded git repository") {
		t.Fatalf("expected staged 160000 gitlink to be rejected by CheckFileSafety, got: %v", issues)
	}

	// 3. Regression: deleting the staged 160000 directory on disk (`rm -rf`) must
	// recover cleanly in CheckFileSafety and CheckRepo (no raw ENOENT before `git add -A`).
	if err := os.RemoveAll(sub); err != nil {
		t.Fatal(err)
	}
	if issues, err := CheckFileSafety(root, testConfig); err != nil || len(issues) != 0 {
		t.Fatalf("expected deleted staged 160000 gitlink to recover cleanly, got err=%v issues=%v", err, issues)
	}
	if issues, err := CheckRepo(root, testConfig); err != nil || len(issues) != 0 {
		t.Fatalf("expected CheckRepo to recover after deleting staged 160000 gitlink, got err=%v issues=%v", err, issues)
	}
}

// Regression: unreadable Git index must fail CheckRepo rather than falling back to a false pass.
func TestUnreadableGitIndexFailsCheckRepo(t *testing.T) {
	root := makeMiniWiki(t)
	cmd := exec.Command("git", "-C", root, "init", "-b", "main")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	badIndex := filepath.Join(t.TempDir(), "index")
	if err := os.WriteFile(badIndex, []byte("not a Git index\n"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_INDEX_FILE", badIndex)
	if _, err := CheckRepo(root, testConfig); err == nil {
		t.Fatal("expected CheckRepo to fail when GIT_INDEX_FILE is unreadable, got nil")
	}
}

// Regression: unescaped pipe inside inline code in a GFM table splits cells in Goldmark,
// while escaped `\|` stays within the cell.
func TestGFMTablePipeEscapingInInlineCode(t *testing.T) {
	root := makeMiniWiki(t)

	// Unescaped `|` inside backticks must fail (Goldmark splits it into 3 cells vs 2).
	writeFile(t, root, "computers/laptop/notes.md", "# Laptop\n\n| Name | Expr |\n| --- | --- |\n| foo | `a|b` |\n")
	issues, err := CheckRepo(root, testConfig)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(joinIssues(issues), "table row has 3 columns, expected 2") {
		t.Fatalf("expected 3-column table error for unescaped pipe in inline code, got: %v", issues)
	}

	// Escaped `\|` inside backticks must pass as 2 cells.
	writeFile(t, root, "computers/laptop/notes.md", "# Laptop\n\n| Name | Expr |\n| --- | --- |\n| foo | `a\\|b` |\n")
	issues, err = CheckRepo(root, testConfig)
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 0 {
		t.Fatalf("expected 0 issues for escaped pipe in inline code, got: %v", issues)
	}

	// Regression (Goldmark parser parity):
	// 1. Header `\\|` followed by a second cell (Goldmark checks immediate preceding `\`).
	// 2. Two-column table immediately followed by `# A|B|C` heading (Goldmark ends the table before the heading).
	// 3. Valid tables inside a blockquote and inside a list item (slice from row.Pos(), after container prefix).
	md := strings.Join([]string{
		"| Pattern \\\\| literal | Col2 |",
		"| --- | --- |",
		"| a | b |",
		"# A|B|C",
		"",
		"> | Name | Expr |",
		"> | --- | --- |",
		"> | X | Y |",
		"",
		"- | Name | Expr |",
		"  | --- | --- |",
		"  | X | Y |",
		"",
	}, "\n")
	writeFile(t, root, "computers/laptop/notes.md", md)
	issues, err = CheckRepo(root, testConfig)
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 0 {
		t.Fatalf("expected 0 issues for Goldmark-valid tables (double-backslash pipe, following heading, blockquote, list), got: %v", issues)
	}

	// Mismatched header vs separator column count:
	// (a) fewer header cols than separator (Goldmark pads header into Table -> caught on TableHeader)
	writeFile(t, root, "computers/laptop/notes.md", "# Laptop\n\n| A | B |\n| --- | --- | --- |\n| 1 | 2 | 3 |\n")
	issues, err = CheckRepo(root, testConfig)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(joinIssues(issues), "table header has 2 columns, expected 3") {
		t.Fatalf("expected header/separator mismatch error (2 vs 3), got: %v", issues)
	}

	// (b) more header cols than separator (Goldmark leaves as Paragraph -> caught on Paragraph)
	writeFile(t, root, "computers/laptop/notes.md", "# Laptop\n\n| A | B | C |\n| --- | --- |\n| 1 | 2 |\n")
	issues, err = CheckRepo(root, testConfig)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(joinIssues(issues), "table separator has 2 columns, expected 3") {
		t.Fatalf("expected header/separator mismatch error (3 vs 2), got: %v", issues)
	}
}

func TestDefaultConfigAreaRules(t *testing.T) {
	root := makeMiniWiki(t)
	def := config.DefaultWiki()

	cases := []struct {
		name    string
		area    string
		staged  []StagedFile
		wantErr string
	}{
		{
			name:   "default wiki scope covers any root file",
			area:   "wiki",
			staged: []StagedFile{{Status: "M", Path: "tasks.md"}, {Status: "A", Path: "ideas.md"}, {Status: "M", Path: config.FileName}},
		},
		{
			name:    "default wiki scope rejects folder files",
			area:    "wiki",
			staged:  []StagedFile{{Status: "M", Path: "travel/README.md"}},
			wantErr: "root scope \"wiki\" may only change root-level files matching *",
		},
		{
			name:    "tasks is not a scope by default",
			area:    "tasks",
			staged:  []StagedFile{{Status: "M", Path: "tasks.md"}},
			wantErr: "unknown area \"tasks\"",
		},
		{
			name:   "README.md rides along by default",
			area:   "travel",
			staged: []StagedFile{{Status: "M", Path: "travel/README.md"}, {Status: "M", Path: "README.md"}},
		},
		{
			name:    "other root files do not ride along by default",
			area:    "travel",
			staged:  []StagedFile{{Status: "M", Path: "travel/README.md"}, {Status: "M", Path: "tasks.md"}},
			wantErr: "tasks.md: file is outside area",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issues, err := ValidateCommit(root, def, tc.area, "Update notes", "Testing the default area rules.", tc.staged)
			if err != nil {
				t.Fatal(err)
			}
			joined := joinIssues(issues)
			if tc.wantErr == "" && len(issues) != 0 {
				t.Fatalf("expected no issues, got:\n%s", joined)
			}
			if tc.wantErr != "" && !strings.Contains(joined, tc.wantErr) {
				t.Fatalf("expected %q in:\n%s", tc.wantErr, joined)
			}
		})
	}
}

func TestConfigDrivenChecks(t *testing.T) {
	root := makeMiniWiki(t)
	writeFile(t, root, "computers/laptop/Bad Name.md", "# Bad\n")
	writeFile(t, root, "computers/README.md", "# Computers\n\n- [laptop](laptop/notes.md)\n- [bad](laptop/Bad%20Name.md)\n")
	writeFile(t, root, "computers/laptop/notes.md", "# Laptop\n\n"+strings.Repeat("x", 200)+"\n")

	// Defaults: skills/ and tools/ are not exempt, so they need READMEs; tools/kb/main.go is an orphan.
	issues, err := CheckRepo(root, config.DefaultWiki())
	if err != nil {
		t.Fatal(err)
	}
	joined := joinIssues(issues)
	for _, want := range []string{
		"[structure] skills: top-level folder is missing skills/README.md",
		"[orphan] tools/kb/main.go",
		"[naming] computers/laptop/Bad Name.md",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("default config: expected %q in:\n%s", want, joined)
		}
	}

	custom := config.DefaultWiki()
	custom.IndexExemptDirs = []string{"skills", "tools"}
	custom.Naming.Enabled = false
	custom.MaxFileBytes = 150
	custom.Hints.LargeFile = "put it in the archive bucket"
	issues, err = CheckRepo(root, custom)
	if err != nil {
		t.Fatal(err)
	}
	joined = joinIssues(issues)
	if strings.Contains(joined, "[structure]") || strings.Contains(joined, "[orphan]") || strings.Contains(joined, "[naming]") {
		t.Errorf("custom config: unexpected structure/orphan/naming issues:\n%s", joined)
	}
	if !strings.Contains(joined, "[size] computers/laptop/notes.md: file is") || !strings.Contains(joined, "put it in the archive bucket") {
		t.Errorf("custom config: expected size issue with hint, got:\n%s", joined)
	}
}

func TestAreasListsConfiguredScopes(t *testing.T) {
	root := makeMiniWiki(t)
	cat, err := DiscoverAreas(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := cat.FormatAnnotated(testConfig)
	for _, want := range []string{"tasks         (tasks.md)", "reading_list  (reading_list.md)", "travel/lisbon"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in:\n%s", want, out)
		}
	}
}

type fakeInfo struct {
	fs.FileInfo
	mode fs.FileMode
}

func (f fakeInfo) Mode() fs.FileMode { return f.mode }

// Go reports a Windows junction as irregular but not as a folder. A OneDrive folder is
// irregular too, but still a folder, and isn't a link.
func TestIsLink(t *testing.T) {
	for mode, want := range map[fs.FileMode]bool{
		0644:                                 false,
		fs.ModeDir | 0755:                    false,
		fs.ModeSymlink | 0777:                true,
		fs.ModeIrregular | 0666:              true,
		fs.ModeDir | fs.ModeIrregular | 0777: false,
	} {
		if got := isLink(fakeInfo{mode: mode}); got != want {
			t.Errorf("isLink(%v) = %v, want %v", mode, got, want)
		}
	}
}
