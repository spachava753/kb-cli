package repo

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spachava753/kb-cli/internal/config"
	"github.com/spachava753/kb-cli/internal/scaffold"
)

// Init creates a new wiki repository at dir on branch, writes the starter files,
// and makes the first commit using the caller's Git identity. dir must not exist
// or must be an empty folder. It returns the absolute path of the new wiki.
func Init(dir, branch string, files []scaffold.File) (string, error) {
	abs, err := config.AbsPath(dir)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(abs)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(abs, 0o755); err != nil {
			return "", err
		}
	case err != nil:
		return "", err
	case len(entries) > 0:
		return "", fmt.Errorf("%s is not empty; kb init only creates new wikis (to adopt an existing repo, add a %s and run `kb check`)", abs, config.FileName)
	}

	if _, stderr, err := runGit(abs, "init", "-b", branch); err != nil {
		return "", fmt.Errorf("git init: %w (%s)", err, strings.TrimSpace(stderr))
	}
	for _, f := range files {
		p := filepath.Join(abs, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(p, f.Data, 0o644); err != nil {
			return "", err
		}
	}
	if _, stderr, err := runGit(abs, "add", "-A"); err != nil {
		return "", fmt.Errorf("git add: %w (%s)", err, strings.TrimSpace(stderr))
	}
	msg := "wiki: Initialize wiki\n\nCreated the starter README.md, AGENTS.md, .gitattributes and .kb.json with\nkb init.\n\nAgent: kb init\n"
	if _, stderr, err := runGit(abs, "commit", "-m", msg); err != nil {
		return "", fmt.Errorf("git commit (files are written; set user.name and user.email, then commit them yourself): %w (%s)", err, strings.TrimSpace(stderr))
	}
	return abs, nil
}
