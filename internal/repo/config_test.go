package repo

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spachava753/kb-cli/internal/config"
)

func TestResolveConfigPrecedence(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	none := func(string) string { return "" }

	got := resolveConfig(Flags{}, config.User{}, "", none)
	if got.RepoDir != filepath.Join(home, "kb") || got.WorktreesDir != filepath.Join(home, "kb-worktrees") || got.Remote != "origin" || got.Branch != "main" {
		t.Fatalf("defaults: %+v", got)
	}

	user := config.User{Repo: "~/notes", WorktreesDir: "/tmp/wt-user", Remote: "home", Branch: "trunk"}
	got = resolveConfig(Flags{}, user, "", none)
	if got.RepoDir != filepath.Join(home, "notes") || got.WorktreesDir != "/tmp/wt-user" || got.Remote != "home" || got.Branch != "trunk" {
		t.Fatalf("user config: %+v", got)
	}

	env := map[string]string{"KB_REPO": "/srv/wiki", "KB_REMOTE": "upstream"}
	got = resolveConfig(Flags{}, user, "", func(k string) string { return env[k] })
	if got.RepoDir != "/srv/wiki" || got.Remote != "upstream" || got.Branch != "trunk" || got.WorktreesDir != "/tmp/wt-user" {
		t.Fatalf("env over user config: %+v", got)
	}

	got = resolveConfig(Flags{Repo: "/data/wiki", Branch: "dev"}, config.User{}, "", func(k string) string { return env[k] })
	if got.RepoDir != "/data/wiki" || got.WorktreesDir != "/data/wiki-worktrees" || got.Branch != "dev" || got.Remote != "upstream" {
		t.Fatalf("flags over env: %+v", got)
	}
}
