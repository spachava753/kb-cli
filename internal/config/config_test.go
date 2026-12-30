package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseWikiKeepsDefaultsForMissingFields(t *testing.T) {
	w, err := ParseWiki([]byte(`{"ride_along_files": ["README.md", "tasks.md"], "naming": {"exempt_dirs": ["tools"]}}`), "test")
	if err != nil {
		t.Fatal(err)
	}
	def := DefaultWiki()
	if !reflect.DeepEqual(w.RootScopes, def.RootScopes) {
		t.Errorf("root scopes = %v, want defaults", w.RootScopes)
	}
	if !reflect.DeepEqual(w.RideAlongFiles, []string{"README.md", "tasks.md"}) {
		t.Errorf("ride along = %v", w.RideAlongFiles)
	}
	if !w.Naming.Enabled || !reflect.DeepEqual(w.Naming.UppercaseAllowed, def.Naming.UppercaseAllowed) || !reflect.DeepEqual(w.Naming.ExemptDirs, []string{"tools"}) {
		t.Errorf("naming = %+v", w.Naming)
	}
	if w.MaxFileBytes != DefaultMaxFileBytes || w.Hints != def.Hints {
		t.Errorf("size/hints changed: %d %+v", w.MaxFileBytes, w.Hints)
	}
}

func TestParseWikiReplacesRootScopesInsteadOfMerging(t *testing.T) {
	w, err := ParseWiki([]byte(`{"root_scopes": {"tasks": ["tasks.md"]}}`), "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := w.RootScopes["wiki"]; ok || len(w.RootScopes) != 1 {
		t.Fatalf("root scopes = %v, want only tasks", w.RootScopes)
	}
	w, err = ParseWiki([]byte(`{"root_scopes": {}, "naming": {"enabled": false}}`), "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(w.RootScopes) != 0 || w.Naming.Enabled {
		t.Fatalf("got %+v", w)
	}
}

func TestParseWikiRejectsBadConfig(t *testing.T) {
	for _, tc := range []struct{ json, want string }{
		{`{"root_scope": {}}`, `unknown field "root_scope"`},
		{`{"root_scopes": {"Tasks": ["tasks.md"]}}`, "root scope name"},
		{`{"root_scopes": {"tasks": []}}`, "has no file patterns"},
		{`{"root_scopes": {"tasks": ["notes/tasks.md"]}}`, "root-level files only"},
		{`{"ride_along_files": ["["]}`, "bad pattern"},
		{`{"index_exempt_dirs": ["a/b"]}`, "top-level folder"},
		{`{"max_file_bytes": 0}`, "must be between 1 and"},
		{`{"max_file_bytes": 9223372036854775807}`, "must be between 1 and"},
		{`{"trailers": [{"key": "A", "env": "GITHUB_TOKEN"}]}`, "trailers can only be set in the user config"},
		{`{} {}`, "unexpected data"},
		{`{} ]`, "unexpected data"},
	} {
		if _, err := ParseWiki([]byte(tc.json), "test"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("ParseWiki(%s): err=%v, want %q", tc.json, err, tc.want)
		}
	}
}

func TestLoadWikiMissingFileUsesDefaults(t *testing.T) {
	w, err := LoadWiki(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(w, DefaultWiki()) {
		t.Fatalf("got %+v", w)
	}
}

func TestLoadUserAllowsCommandTrailers(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"repo": "~/notes", "remote": "home", "trailers": [{"key": "Session-Title", "command": ["my-agent", "title"], "when_env": "SESSION_ID", "required": true}]}`), 0644); err != nil {
		t.Fatal(err)
	}
	u, err := LoadUser(p)
	if err != nil {
		t.Fatal(err)
	}
	if u.Repo != "~/notes" || u.Remote != "home" || len(u.Trailers) != 1 || u.Trailers[0].Command[0] != "my-agent" {
		t.Fatalf("got %+v", u)
	}
	if _, err := LoadUser(filepath.Join(t.TempDir(), "missing.json")); err != nil {
		t.Fatalf("missing user config should not be an error: %v", err)
	}
}

func TestLoadUserRejectsBadTrailers(t *testing.T) {
	for _, tc := range []struct{ json, want string }{
		{`{"trailers": [{"key": "Agent", "env": "X"}]}`, "written by kb itself"},
		{`{"trailers": [{"key": "Bad Key", "env": "X"}]}`, "trailer key"},
		{`{"trailers": [{"key": "A"}]}`, "needs env or command"},
		{`{"trailers": [{"key": "A", "env": "X"}, {"key": "a", "env": "Y"}]}`, "more than once"},
		{`{"trailers": [{"key": "A", "command": [""]}]}`, "must name a program"},
		{`{"repo": "~/kb"} ]`, "unexpected data"},
	} {
		p := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(p, []byte(tc.json), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadUser(p); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("LoadUser(%s): err=%v, want %q", tc.json, err, tc.want)
		}
	}
}

// Windows PowerShell and some editors write UTF-8 with a byte order mark and CRLF.
func TestConfigFilesMayHaveBOMAndCRLF(t *testing.T) {
	const prefix = "\ufeff{\r\n  "
	w, err := ParseWiki([]byte(prefix+"\"max_file_bytes\": 42\r\n}\r\n"), "test")
	if err != nil || w.MaxFileBytes != 42 {
		t.Errorf("ParseWiki: max=%d err=%v", w.MaxFileBytes, err)
	}
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(prefix+"\"repo\": \"~/notes\"\r\n}\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if u, err := LoadUser(p); err != nil || u.Repo != "~/notes" {
		t.Errorf("LoadUser: %+v err=%v", u, err)
	}
}

func TestExpandHomeAndAbsPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // Windows
	for in, want := range map[string]string{
		"~":           home,
		"~/a/b":       filepath.Join(home, "a", "b"),
		"~user/notes": "~user/notes",
		"notes":       "notes",
		"":            "",
	} {
		if got := ExpandHome(in); got != want {
			t.Errorf("ExpandHome(%q) = %q, want %q", in, got, want)
		}
	}
	// The platform's own separator works too: "~\\notes" on Windows.
	want := filepath.ToSlash(filepath.Join(home, "notes"))
	if got, err := AbsPath("~" + string(filepath.Separator) + "notes"); err != nil || got != want {
		t.Errorf("AbsPath = %q (err=%v), want %q", got, err, want)
	}
}

func TestTrailerCommandTimeoutKillsChildren(t *testing.T) {
	old := TrailerCommandTimeout
	TrailerCommandTimeout = 300 * time.Millisecond
	defer func() { TrailerCommandTimeout = old }()

	start := time.Now()
	// The background sleep keeps stdout open after the shell is killed. Going through a
	// Git alias finds a POSIX shell on every platform.
	_, err := Trailer{Key: "X", Command: []string{"git", "-c", "alias.hang=!sleep 30 & wait", "hang"}}.Resolve(func(string) string { return "" })
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout error, got %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("Resolve took %s", d)
	}
}

func TestTrailerResolveAndApplies(t *testing.T) {
	env := map[string]string{"SID": "s1", "MULTI": "first\nsecond"}
	getenv := func(k string) string { return env[k] }
	if !(Trailer{WhenEnv: "SID"}).Applies(getenv) || (Trailer{WhenEnv: "NOPE"}).Applies(getenv) {
		t.Fatal("Applies wrong")
	}
	if v, _ := (Trailer{Env: "MULTI"}).Resolve(getenv); v != "first" {
		t.Fatalf("multi-line env value resolved to %q", v)
	}
	if v, err := (Trailer{Env: "NOPE"}).Resolve(getenv); v != "" || err != nil {
		t.Fatalf("got %q %v", v, err)
	}
	if got := (Trailer{LogFormat: "session:{value}"}).FormatLog("s1"); got != "session:s1" {
		t.Fatalf("FormatLog = %q", got)
	}
}

func TestMatchRoot(t *testing.T) {
	if !MatchRoot([]string{"*"}, "tasks.md") || MatchRoot([]string{"*"}, "a/tasks.md") || !MatchRoot([]string{"*.md"}, "x.md") || MatchRoot([]string{"README.md"}, "x.md") {
		t.Fatal("MatchRoot wrong")
	}
}
