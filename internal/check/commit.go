package check

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/spachava753/kb-cli/internal/config"
)

const MaxSubjectRunes = 72
const MinWhyRunes = 15

// StagedFile represents a file entry from git diff --cached --name-status.
type StagedFile struct {
	Status string // A, M, D, R, C, etc.
	Path   string // destination path (slash-separated)
	Old    string // old path for renames/copies (if any)
}

// AreaCatalog holds all valid top-level folder areas and their direct subdirectories.
type AreaCatalog struct {
	TopDirs map[string]bool
	SubDirs map[string]map[string]bool
}

// DiscoverAreas scans root (plus any newly staged paths) to build the valid folder areas.
func DiscoverAreas(root string, extraPaths []string) (AreaCatalog, error) {
	cat := AreaCatalog{
		TopDirs: make(map[string]bool),
		SubDirs: make(map[string]map[string]bool),
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		return cat, err
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		top := e.Name()
		cat.TopDirs[top] = true
		cat.SubDirs[top] = make(map[string]bool)

		subEntries, err := os.ReadDir(filepath.Join(root, top))
		if err != nil {
			continue
		}
		for _, se := range subEntries {
			if se.IsDir() && !strings.HasPrefix(se.Name(), ".") {
				cat.SubDirs[top][se.Name()] = true
			}
		}
	}

	// Include directories implied by newly staged files (e.g., creating a brand-new section/subfolder).
	for _, raw := range extraPaths {
		rel := path.Clean(filepath.ToSlash(raw))
		parts := strings.Split(rel, "/")
		if len(parts) >= 2 && !strings.HasPrefix(parts[0], ".") {
			top := parts[0]
			cat.TopDirs[top] = true
			if cat.SubDirs[top] == nil {
				cat.SubDirs[top] = make(map[string]bool)
			}
			if len(parts) >= 3 && !strings.HasPrefix(parts[1], ".") {
				cat.SubDirs[top][parts[1]] = true
			}
		}
	}

	return cat, nil
}

// FolderAreas returns sorted top-level and second-level folder area prefixes.
func (c AreaCatalog) FolderAreas() []string {
	var out []string
	var tops []string
	for t := range c.TopDirs {
		tops = append(tops, t)
	}
	sort.Strings(tops)
	for _, t := range tops {
		out = append(out, t)
		var subs []string
		for s := range c.SubDirs[t] {
			subs = append(subs, s)
		}
		sort.Strings(subs)
		for _, s := range subs {
			out = append(out, t+"/"+s)
		}
	}
	return out
}

// FormatAnnotated renders root scopes (with the files each may change) separately from folder areas.
func (c AreaCatalog) FormatAnnotated(cfg config.Wiki) string {
	var b strings.Builder
	names := cfg.RootScopeNames()
	b.WriteString("Root scopes (closed, root-level files only):\n")
	if len(names) == 0 {
		b.WriteString("  (none configured)\n")
	}
	width := 0
	for _, n := range names {
		if len(n) > width {
			width = len(n)
		}
	}
	for _, n := range names {
		fmt.Fprintf(&b, "  %-*s  (%s)\n", width, n, strings.Join(cfg.RootScopes[n], ", "))
	}
	b.WriteString("\nFolder areas")
	if len(cfg.RideAlongFiles) > 0 {
		fmt.Fprintf(&b, " (may include ride-along root files %s; sub-areas also allow <area>/README.md)", strings.Join(cfg.RideAlongFiles, ", "))
	} else {
		b.WriteString(" (sub-areas also allow <area>/README.md)")
	}
	b.WriteString(":\n")
	for _, a := range c.FolderAreas() {
		if _, shadowed := cfg.RootScopes[a]; shadowed {
			fmt.Fprintf(&b, "  %s  (shadowed by the root scope of the same name)\n", a)
			continue
		}
		fmt.Fprintf(&b, "  %s\n", a)
	}
	return b.String()
}

// ValidateCommit enforces the strict area prefix, staged-file scope, subject, and body rules.
func ValidateCommit(root string, cfg config.Wiki, area, summary, why string, staged []StagedFile) ([]Issue, error) {
	var issues []Issue

	area = strings.TrimSpace(area)
	summary = strings.TrimSpace(summary)
	why = strings.TrimSpace(why)

	if len(staged) == 0 {
		issues = append(issues, Issue{Category: "commit", Message: "no changes to commit"})
		return issues, nil
	}

	var allPaths []string
	for _, sf := range staged {
		allPaths = append(allPaths, filepath.ToSlash(sf.Path))
		if sf.Old != "" {
			allPaths = append(allPaths, filepath.ToSlash(sf.Old))
		}
	}

	cat, err := DiscoverAreas(root, allPaths)
	if err != nil {
		return nil, err
	}

	issues = append(issues, validateAreaAndScope(cfg, area, cat, staged)...)

	// Validate summary.
	if summary == "" {
		issues = append(issues, Issue{Category: "commit", Message: "summary is required"})
	} else {
		if strings.ContainsAny(summary, "\r\n") {
			issues = append(issues, Issue{Category: "commit", Message: "summary must be a single line"})
		}
		first, size := utf8.DecodeRuneInString(summary)
		if !unicode.IsUpper(first) && !unicode.IsDigit(first) {
			msg := fmt.Sprintf("summary %q must start with an uppercase letter or digit", summary)
			if up := unicode.ToUpper(first); up != first && unicode.IsUpper(up) {
				msg += fmt.Sprintf(" (for example %q)", string(up)+summary[size:])
			}
			issues = append(issues, Issue{Category: "commit", Message: msg})
		}
		if strings.HasSuffix(summary, ".") {
			issues = append(issues, Issue{Category: "commit", Message: "summary must not end with a period"})
		}
		fullSubject := area + ": " + summary
		if n := utf8.RuneCountInString(fullSubject); n > MaxSubjectRunes {
			issues = append(issues, Issue{Category: "commit", Message: subjectLengthMessage(fullSubject, n, area, summary)})
		}
	}

	// Validate why body.
	if why == "" {
		issues = append(issues, Issue{Category: "commit", Message: "--why body is required to explain why this change was made"})
	} else {
		if utf8.RuneCountInString(why) < MinWhyRunes {
			issues = append(issues, Issue{Category: "commit", Message: fmt.Sprintf("--why body is too short (%d chars; min %d)", utf8.RuneCountInString(why), MinWhyRunes)})
		}
		if strings.EqualFold(why, summary) || strings.EqualFold(strings.TrimSuffix(why, "."), summary) {
			issues = append(issues, Issue{Category: "commit", Message: "--why body must add context beyond repeating the summary"})
		}
	}

	return issues, nil
}

// subjectLengthMessage explains an over-long subject in terms of the summary,
// since the summary is the part the caller can shorten.
func subjectLengthMessage(subject string, n int, area, summary string) string {
	msg := fmt.Sprintf("subject %q is %d chars (max %d)", subject, n, MaxSubjectRunes)
	if area == "" {
		return msg + fmt.Sprintf("; the summary has %d chars and may have at most %d minus the area's length", utf8.RuneCountInString(summary), MaxSubjectRunes-2)
	}
	budget := MaxSubjectRunes - utf8.RuneCountInString(area+": ")
	if budget <= 0 {
		return msg + fmt.Sprintf("; area %q leaves no room for a summary", area)
	}
	return msg + fmt.Sprintf("; with area %q the summary may have at most %d chars, and it has %d", area, budget, utf8.RuneCountInString(summary))
}

// touchedPathsForFile returns both destination and (for renames) source paths that must fit the commit area.
func touchedPathsForFile(sf StagedFile) []string {
	if sf.Status == "R" && sf.Old != "" {
		return []string{sf.Old, sf.Path}
	}
	return []string{sf.Path}
}

func validateAreaAndScope(cfg config.Wiki, area string, cat AreaCatalog, staged []StagedFile) []Issue {
	var issues []Issue
	if area == "" {
		return []Issue{{Category: "area", Message: "area prefix is required (run `kb areas` to list valid areas)"}}
	}

	if patterns, ok := cfg.RootScopes[area]; ok {
		for _, sf := range staged {
			for _, p := range touchedPathsForFile(sf) {
				if !config.MatchRoot(patterns, p) {
					issues = append(issues, Issue{
						Category: "area",
						Path:     p,
						Message:  fmt.Sprintf("root scope %q may only change root-level files matching %s; split other changes into separate commits", area, strings.Join(patterns, ", ")),
					})
				}
			}
		}
		return issues
	}

	parts := strings.Split(area, "/")
	if len(parts) > 2 {
		return []Issue{{Category: "area", Message: fmt.Sprintf("area %q has too many levels (use <area> or <area>/<subarea>)", area)}}
	}

	top := parts[0]
	if !cat.TopDirs[top] {
		valid := "a top-level folder"
		if names := cfg.RootScopeNames(); len(names) > 0 {
			valid += " or a root scope (" + strings.Join(names, ", ") + ")"
		}
		return []Issue{{Category: "area", Message: fmt.Sprintf("unknown area %q (must be %s; run `kb areas`)", area, valid)}}
	}

	if len(parts) == 1 {
		prefix := top + "/"
		matchedPrimary := false
		for _, sf := range staged {
			for _, p := range touchedPathsForFile(sf) {
				if strings.HasPrefix(p, prefix) {
					matchedPrimary = true
					continue
				}
				if config.MatchRoot(cfg.RideAlongFiles, p) {
					continue
				}
				issues = append(issues, Issue{
					Category: "area",
					Path:     p,
					Message:  fmt.Sprintf("file is outside area %q (split unrelated areas into separate commits)", area),
				})
			}
		}
		if !matchedPrimary {
			issues = append(issues, Issue{
				Category: "area",
				Message:  fmt.Sprintf("area %q selected, but no staged files are under %s", area, prefix),
			})
		}
		return issues
	}

	// <top>/<sub>
	sub := parts[1]
	if !cat.SubDirs[top][sub] {
		return []Issue{{Category: "area", Message: fmt.Sprintf("unknown sub-area %q (directory %s/%s does not exist)", area, top, sub)}}
	}

	subPrefix := top + "/" + sub + "/"
	parentReadme := top + "/README.md"
	matchedPrimary := false
	for _, sf := range staged {
		for _, p := range touchedPathsForFile(sf) {
			if strings.HasPrefix(p, subPrefix) {
				matchedPrimary = true
				continue
			}
			if p == parentReadme || config.MatchRoot(cfg.RideAlongFiles, p) {
				continue
			}
			issues = append(issues, Issue{
				Category: "area",
				Path:     p,
				Message:  fmt.Sprintf("file is outside sub-area %q (use %q or split into separate commits)", area, top),
			})
		}
	}
	if !matchedPrimary {
		issues = append(issues, Issue{
			Category: "area",
			Message:  fmt.Sprintf("sub-area %q selected, but no staged files are under %s", area, subPrefix),
		})
	}
	return issues
}
