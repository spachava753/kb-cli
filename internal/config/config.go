// Package config loads kb settings from two places:
//
//   - The wiki config file (.kb.json at the wiki root), which is checked into the
//     wiki and holds the wiki's rules: root scopes, ride-along files, folders
//     exempt from checks, naming rules, and the file size limit.
//   - The user config file ($XDG_CONFIG_HOME/kb/config.json, usually
//     ~/.config/kb/config.json), which is local to one machine and holds where
//     the wiki lives, which remote and branch to use, and extra commit trailers.
//     Trailers live only here because their values come from the environment or
//     from running a command: if the wiki could define them, anyone who can push
//     to the wiki could copy a local secret into a pushed commit message or make
//     kb run a program.
package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/spachava753/kb-cli/internal/proc"
)

// FileName is the name of the wiki config file at the wiki root.
const FileName = ".kb.json"

// DefaultMaxFileBytes is the default per-file size limit (1 MiB).
const DefaultMaxFileBytes int64 = 1 << 20

// MaxAllowedFileBytes is the largest max_file_bytes accepted (1 GiB). Files are read
// into memory to be checked, so the limit has to stay reasonable.
const MaxAllowedFileBytes int64 = 1 << 30

// TrailerCommandTimeout bounds how long a trailer command may run. It is a
// variable so tests can shorten it.
var TrailerCommandTimeout = 5 * time.Second

// Wiki holds the effective rules for one wiki, after defaults are applied.
type Wiki struct {
	// RootScopes maps a root scope name (used as the commit area) to glob patterns
	// of root-level files that scope may change.
	RootScopes map[string][]string `json:"root_scopes"`
	// RideAlongFiles are root-level files that may be changed in any folder-area commit.
	RideAlongFiles []string `json:"ride_along_files"`
	// IndexExemptDirs are top-level folders exempt from the orphan check and from
	// needing a README.md linked from the root README.md (for example tooling folders).
	IndexExemptDirs []string `json:"index_exempt_dirs"`
	// Naming configures the file and folder naming check.
	Naming Naming `json:"naming"`
	// MaxFileBytes is the largest file the wiki accepts.
	MaxFileBytes int64 `json:"max_file_bytes"`
	// Hints are appended to some error messages to tell people where things belong instead.
	Hints Hints `json:"hints"`
}

// Naming configures the naming check.
type Naming struct {
	// Enabled turns the lowercase naming check on or off.
	Enabled bool `json:"enabled"`
	// UppercaseAllowed lists file names that may keep uppercase letters.
	UppercaseAllowed []string `json:"uppercase_allowed"`
	// ExemptDirs lists top-level folders whose contents are not name-checked.
	ExemptDirs []string `json:"exempt_dirs"`
}

// Hints are short pieces of advice appended to check failures.
type Hints struct {
	LargeFile string `json:"large_file"`
	Secret    string `json:"secret"`
}

// Trailer describes one extra commit trailer, defined in the user config.
type Trailer struct {
	// Key is the trailer name, for example "Session".
	Key string `json:"key"`
	// Env is the environment variable that supplies the value.
	Env string `json:"env,omitempty"`
	// Command, if set, is run when Env is unset or empty; the first non-empty line
	// of its standard output becomes the value.
	Command []string `json:"command,omitempty"`
	// WhenEnv makes the trailer apply only when this environment variable is non-empty.
	WhenEnv string `json:"when_env,omitempty"`
	// Required fails `kb finish` when the trailer applies but has no value.
	Required bool `json:"required,omitempty"`
	// LogFormat, if set, shows the trailer in `kb log` output. "{value}" is replaced
	// with the trailer value, for example "session:{value}".
	LogFormat string `json:"log_format,omitempty"`
}

// rawWiki mirrors Wiki with pointers so absent fields can be told apart from empty ones.
type rawWiki struct {
	RootScopes      *map[string][]string `json:"root_scopes"`
	RideAlongFiles  *[]string            `json:"ride_along_files"`
	IndexExemptDirs *[]string            `json:"index_exempt_dirs"`
	Naming          *rawNaming           `json:"naming"`
	MaxFileBytes    *int64               `json:"max_file_bytes"`
	Hints           *rawHints            `json:"hints"`
	// Trailers is rejected with a pointer to the user config.
	Trailers json.RawMessage `json:"trailers"`
}

type rawNaming struct {
	Enabled          *bool     `json:"enabled"`
	UppercaseAllowed *[]string `json:"uppercase_allowed"`
	ExemptDirs       *[]string `json:"exempt_dirs"`
}

type rawHints struct {
	LargeFile *string `json:"large_file"`
	Secret    *string `json:"secret"`
}

// DefaultWiki returns the rules used when a wiki has no .kb.json, or for fields it leaves out.
func DefaultWiki() Wiki {
	return Wiki{
		RootScopes:      map[string][]string{"wiki": {"*"}},
		RideAlongFiles:  []string{"README.md"},
		IndexExemptDirs: []string{},
		Naming: Naming{
			Enabled:          true,
			UppercaseAllowed: []string{"README.md", "AGENTS.md", "CLAUDE.md", "SKILL.md"},
			ExemptDirs:       []string{},
		},
		MaxFileBytes: DefaultMaxFileBytes,
		Hints: Hints{
			LargeFile: "store large files outside the wiki and link to where they live",
			Secret:    "store secrets in a password manager and reference them by name",
		},
	}
}

var (
	scopeNameRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	trailerKeyRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`)
	envNameRE    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// reservedTrailers are written by kb itself and cannot be configured.
var reservedTrailers = map[string]bool{"agent": true}

// LoadWiki reads root/.kb.json and applies defaults for anything it leaves out.
// A missing file is not an error.
func LoadWiki(root string) (Wiki, error) {
	cfg := DefaultWiki()
	p := filepath.Join(root, FileName)
	info, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if !info.Mode().IsRegular() {
		return cfg, fmt.Errorf("%s must be a regular file", p)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return cfg, err
	}
	return ParseWiki(data, p)
}

// ParseWiki parses wiki config bytes. name is used in error messages.
func ParseWiki(data []byte, name string) (Wiki, error) {
	cfg := DefaultWiki()
	var raw rawWiki
	if err := decodeStrict(data, &raw); err != nil {
		return cfg, fmt.Errorf("parse %s: %w", name, err)
	}
	if raw.RootScopes != nil {
		cfg.RootScopes = *raw.RootScopes
		if cfg.RootScopes == nil {
			cfg.RootScopes = map[string][]string{}
		}
	}
	if raw.RideAlongFiles != nil {
		cfg.RideAlongFiles = nonNil(*raw.RideAlongFiles)
	}
	if raw.IndexExemptDirs != nil {
		cfg.IndexExemptDirs = nonNil(*raw.IndexExemptDirs)
	}
	if raw.Naming != nil {
		if raw.Naming.Enabled != nil {
			cfg.Naming.Enabled = *raw.Naming.Enabled
		}
		if raw.Naming.UppercaseAllowed != nil {
			cfg.Naming.UppercaseAllowed = nonNil(*raw.Naming.UppercaseAllowed)
		}
		if raw.Naming.ExemptDirs != nil {
			cfg.Naming.ExemptDirs = nonNil(*raw.Naming.ExemptDirs)
		}
	}
	if raw.MaxFileBytes != nil {
		cfg.MaxFileBytes = *raw.MaxFileBytes
	}
	if raw.Hints != nil {
		if raw.Hints.LargeFile != nil {
			cfg.Hints.LargeFile = *raw.Hints.LargeFile
		}
		if raw.Hints.Secret != nil {
			cfg.Hints.Secret = *raw.Hints.Secret
		}
	}
	if raw.Trailers != nil {
		return cfg, fmt.Errorf("invalid %s: trailers can only be set in the user config (see `kb config`), because a wiki must not choose which local environment values or commands end up in commit messages", name)
	}
	if err := cfg.validate(); err != nil {
		return cfg, fmt.Errorf("invalid %s: %w", name, err)
	}
	return cfg, nil
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func decodeStrict(data []byte, v any) error {
	// Some Windows editors and PowerShell versions save UTF-8 with a byte order mark.
	data = bytes.TrimPrefix(data, []byte("\ufeff"))
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("unexpected data after the JSON object")
	}
	return nil
}

func (w Wiki) validate() error {
	for name, patterns := range w.RootScopes {
		if !scopeNameRE.MatchString(name) {
			return fmt.Errorf("root scope name %q must be lowercase letters, digits, '_' or '-'", name)
		}
		if len(patterns) == 0 {
			return fmt.Errorf("root scope %q has no file patterns", name)
		}
		for _, p := range patterns {
			if err := validateRootPattern(p); err != nil {
				return fmt.Errorf("root scope %q: %w", name, err)
			}
		}
	}
	for _, p := range w.RideAlongFiles {
		if err := validateRootPattern(p); err != nil {
			return fmt.Errorf("ride_along_files: %w", err)
		}
	}
	for _, d := range w.IndexExemptDirs {
		if err := validateTopDir(d); err != nil {
			return fmt.Errorf("index_exempt_dirs: %w", err)
		}
	}
	for _, d := range w.Naming.ExemptDirs {
		if err := validateTopDir(d); err != nil {
			return fmt.Errorf("naming.exempt_dirs: %w", err)
		}
	}
	for _, n := range w.Naming.UppercaseAllowed {
		if n == "" || strings.Contains(n, "/") {
			return fmt.Errorf("naming.uppercase_allowed: %q must be a plain file name", n)
		}
	}
	if w.MaxFileBytes <= 0 || w.MaxFileBytes > MaxAllowedFileBytes {
		return fmt.Errorf("max_file_bytes must be between 1 and %d", MaxAllowedFileBytes)
	}
	return nil
}

func validateTrailers(trailers []Trailer) error {
	seen := map[string]bool{}
	for _, t := range trailers {
		if !trailerKeyRE.MatchString(t.Key) {
			return fmt.Errorf("trailer key %q must be letters, digits and '-' (starting with a letter)", t.Key)
		}
		lk := strings.ToLower(t.Key)
		if reservedTrailers[lk] {
			return fmt.Errorf("trailer %q is written by kb itself and cannot be configured", t.Key)
		}
		if seen[lk] {
			return fmt.Errorf("trailer %q is defined more than once", t.Key)
		}
		seen[lk] = true
		if t.Env == "" && len(t.Command) == 0 {
			return fmt.Errorf("trailer %q needs env or command", t.Key)
		}
		if t.Env != "" && !envNameRE.MatchString(t.Env) {
			return fmt.Errorf("trailer %q: invalid env name %q", t.Key, t.Env)
		}
		if t.WhenEnv != "" && !envNameRE.MatchString(t.WhenEnv) {
			return fmt.Errorf("trailer %q: invalid when_env name %q", t.Key, t.WhenEnv)
		}
		if len(t.Command) > 0 {
			if t.Command[0] == "" {
				return fmt.Errorf("trailer %q: command[0] must name a program", t.Key)
			}
		}
	}
	return nil
}

func validateRootPattern(p string) error {
	if p == "" || strings.Contains(p, "/") {
		return fmt.Errorf("pattern %q must match root-level files only (no '/')", p)
	}
	if _, err := path.Match(p, "x"); err != nil {
		return fmt.Errorf("bad pattern %q: %w", p, err)
	}
	return nil
}

func validateTopDir(d string) error {
	if d == "" || strings.Contains(d, "/") || d == "." || d == ".." {
		return fmt.Errorf("%q must be a top-level folder name", d)
	}
	return nil
}

// MatchRoot reports whether a root-level path matches any pattern.
func MatchRoot(patterns []string, rel string) bool {
	if strings.Contains(rel, "/") {
		return false
	}
	for _, p := range patterns {
		if ok, _ := path.Match(p, rel); ok {
			return true
		}
	}
	return false
}

// RootScopeNames returns the root scope names in sorted order.
func (w Wiki) RootScopeNames() []string {
	names := make([]string, 0, len(w.RootScopes))
	for n := range w.RootScopes {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// IsIndexExempt reports whether a top-level folder is exempt from index checks.
func (w Wiki) IsIndexExempt(top string) bool { return contains(w.IndexExemptDirs, top) }

// IsNamingExempt reports whether a top-level folder is exempt from naming checks.
func (w Wiki) IsNamingExempt(top string) bool { return contains(w.Naming.ExemptDirs, top) }

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// Applies reports whether the trailer applies in the current environment.
func (t Trailer) Applies(getenv func(string) string) bool {
	return t.WhenEnv == "" || strings.TrimSpace(getenv(t.WhenEnv)) != ""
}

// Resolve returns the trailer's value from its env var or command. An empty value
// with a nil error means the trailer has no value.
func (t Trailer) Resolve(getenv func(string) string) (string, error) {
	if t.Env != "" {
		if v := singleLine(getenv(t.Env)); v != "" {
			return v, nil
		}
	}
	if len(t.Command) == 0 {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), TrailerCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, t.Command[0], t.Command[1:]...)
	// proc.Run kills the command and its children on timeout. Also stop waiting for
	// output shortly after, so a child that keeps stdout open can't hang kb finish.
	cmd.WaitDelay = time.Second
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := proc.Run(cmd); err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("run %s: timed out after %s", t.Command[0], TrailerCommandTimeout)
		}
		return "", fmt.Errorf("run %s: %w", t.Command[0], err)
	}
	out := stdout.Bytes()
	for _, line := range strings.Split(string(out), "\n") {
		if v := strings.TrimSpace(line); v != "" {
			return v, nil
		}
	}
	return "", nil
}

func singleLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}

// FormatLog renders the trailer for `kb log`, or "" if it has no log format.
func (t Trailer) FormatLog(value string) string {
	if t.LogFormat == "" || value == "" {
		return ""
	}
	return strings.ReplaceAll(t.LogFormat, "{value}", value)
}

// User holds machine-local settings from the user config file.
type User struct {
	Repo         string    `json:"repo,omitempty"`
	WorktreesDir string    `json:"worktrees_dir,omitempty"`
	Remote       string    `json:"remote,omitempty"`
	Branch       string    `json:"branch,omitempty"`
	Trailers     []Trailer `json:"trailers,omitempty"`
}

// UserConfigPath returns the user config path: $KB_CONFIG if set, otherwise
// $XDG_CONFIG_HOME/kb/config.json, falling back to ~/.config/kb/config.json.
func UserConfigPath() string {
	if p := os.Getenv("KB_CONFIG"); p != "" {
		return ExpandHome(p)
	}
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "kb", "config.json")
}

// LoadUser reads the user config file. A missing file is not an error.
func LoadUser(p string) (User, error) {
	var u User
	if p == "" {
		return u, nil
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return u, nil
	}
	if err != nil {
		return u, err
	}
	if err := decodeStrict(data, &u); err != nil {
		return u, fmt.Errorf("parse %s: %w", p, err)
	}
	if err := validateTrailers(u.Trailers); err != nil {
		return u, fmt.Errorf("invalid %s: %w", p, err)
	}
	return u, nil
}

// ExpandHome replaces a leading "~/" (or "~\" on Windows) with the user's home directory.
func ExpandHome(p string) string {
	if p == "~" || (len(p) > 1 && p[0] == '~' && os.IsPathSeparator(p[1])) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}

// AbsPath expands a leading "~/" and returns p as a clean absolute path. On Windows it
// uses forward slashes, as Git does: kb prints these paths for people and agents to paste
// into commands, and an unquoted backslash is an escape character in Git Bash.
func AbsPath(p string) (string, error) {
	abs, err := filepath.Abs(ExpandHome(p))
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(abs), nil
}
