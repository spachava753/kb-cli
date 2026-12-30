package check

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Unlike symlinks, any Windows user can create junctions. A folder replaced by one must
// not let the checks read files outside the wiki.
func TestJunctionRejected(t *testing.T) {
	root := makeMiniWiki(t)
	for _, args := range [][]string{{"init", "-b", "main"}, {"add", "-A"}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	outside := t.TempDir()
	writeFile(t, outside, "notes.md", "# Outside\n")
	junction := filepath.Join(root, "computers", "laptop")
	if err := os.RemoveAll(junction); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", junction, outside).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v\n%s", err, out)
	}

	issues, err := CheckRepo(root, testConfig)
	if err != nil {
		t.Fatal(err)
	}
	if joined := joinIssues(issues); !strings.Contains(joined, `path traverses symlink "computers/laptop"`) {
		t.Errorf("expected junction to be rejected, got:\n%s", joined)
	}
	if _, err := Backlinks(root, "computers/laptop/notes.md", testConfig); err == nil || !strings.Contains(err.Error(), "traverses symlink") {
		t.Errorf("expected Backlinks to reject the junction, got: %v", err)
	}
}

// An untracked junction pointing outside the wiki must also be caught before staging.
func TestUntrackedJunctionRejected(t *testing.T) {
	root := makeMiniWiki(t)
	for _, args := range [][]string{{"init", "-b", "main"}, {"add", "-A"}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	outside := t.TempDir()
	writeFile(t, outside, "secret.md", "# Outside\n")
	junction := filepath.Join(root, "computers", "sneaky")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", junction, outside).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v\n%s", err, out)
	}

	safety, err := CheckFileSafety(root, testConfig)
	if err != nil {
		t.Fatal(err)
	}
	if joined := joinIssues(safety); !strings.Contains(joined, "symlinks are not allowed") {
		t.Errorf("expected CheckFileSafety to reject untracked junction, got:\n%s", joined)
	}
	issues, err := CheckRepo(root, testConfig)
	if err != nil {
		t.Fatal(err)
	}
	if joined := joinIssues(issues); !strings.Contains(joined, "symlinks are not allowed") {
		t.Errorf("expected CheckRepo to reject untracked junction, got:\n%s", joined)
	}
}
