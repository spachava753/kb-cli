package check

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/spachava753/kb-cli/internal/config"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

// Issue represents a single deterministic guardrail violation.
type Issue struct {
	Category string
	Path     string
	Line     int
	Message  string
}

func (i Issue) String() string {
	loc := i.Path
	if i.Line > 0 {
		loc = fmt.Sprintf("%s:%d", i.Path, i.Line)
	}
	if loc != "" {
		return fmt.Sprintf("[%s] %s: %s", i.Category, loc, i.Message)
	}
	return fmt.Sprintf("[%s] %s", i.Category, i.Message)
}

var (
	// unlinkedOK lists file names that never need an inbound link.
	unlinkedOK = map[string]bool{
		"README.md":      true,
		"AGENTS.md":      true,
		"CLAUDE.md":      true,
		"SKILL.md":       true,
		".gitignore":     true,
		".gitattributes": true,
		config.FileName:  true,
	}
	// namingExemptRootFiles are root-level dotfiles the naming check skips.
	namingExemptRootFiles = map[string]bool{
		".gitignore":     true,
		".gitattributes": true,
		config.FileName:  true,
	}
	driveLinkRE    = regexp.MustCompile(`^[a-zA-Z]:`)
	schemeRE       = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
	dirSegRE       = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	fileNameRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)
	badHeadingRE   = regexp.MustCompile(`^ {0,3}(#{1,6})([^#\s]|$)`)
	spacedLinkRE   = regexp.MustCompile(`\[[^\]\n]+\][ \t]+\([^)\n]+\)`)
	inlineCodeRE   = regexp.MustCompile("`[^`\n]+`")
	tableSepCellRE = regexp.MustCompile(`^:?-{1,}:?$`)
	listPrefixRE   = regexp.MustCompile(`^(?:[ \t]*>[ \t]?)*[ \t]*(?:[-*+]|\d+[.)])[ \t]+`)
	quotePrefixRE  = regexp.MustCompile(`^(?:[ \t]*>[ \t]?)+`)

	// Secret patterns are constructed so this source file does not trip its own scanner.
	secretPatterns = []struct {
		name string
		re   *regexp.Regexp
	}{
		{"private key block", regexp.MustCompile("-----BEGIN " + `(?:[A-Z0-9 ]+ )?PRIVATE KEY-----`)},
		{"GitHub personal access token", regexp.MustCompile(`\b` + "ghp_" + `[A-Za-z0-9]{20,}\b`)},
		{"GitHub fine-grained token", regexp.MustCompile(`\b` + "github_pat_" + `[A-Za-z0-9_]{20,}\b`)},
		{"OpenAI project API key", regexp.MustCompile(`\b` + "sk-proj-" + `[A-Za-z0-9_-]{20,}\b`)},
		{"Anthropic API key", regexp.MustCompile(`\b` + "sk-ant-" + `[A-Za-z0-9_-]{20,}\b`)},
		{"AWS access key ID", regexp.MustCompile(`\b` + "AKIA" + `[0-9A-Z]{16}\b`)},
		{"Slack token", regexp.MustCompile(`\b` + "xox" + `[baprs]-[0-9A-Za-z-]{10,}\b`)},
	}
)

var mdParser = goldmark.New(goldmark.WithExtensions(extension.GFM))

func topSegment(rel string) string {
	rel = path.Clean(filepath.ToSlash(rel))
	if idx := strings.IndexByte(rel, '/'); idx >= 0 {
		return rel[:idx]
	}
	return ""
}

type mdLink struct {
	target string
	line   int
}

type tableIssueSpec struct {
	line    int
	message string
}

type parsedDoc struct {
	links             []mdLink
	headings          map[string]bool
	fencedCodeLines   map[int]bool // 1-based lines inside Goldmark fenced code blocks
	indentedCodeLines map[int]bool // 1-based lines inside Goldmark indented code blocks
	tableIssues       []tableIssueSpec
}

func parseMarkdownDoc(data []byte) parsedDoc {
	reader := text.NewReader(data)
	root := mdParser.Parser().Parse(reader)

	doc := parsedDoc{
		headings:          make(map[string]bool),
		fencedCodeLines:   make(map[int]bool),
		indentedCodeLines: make(map[int]bool),
	}

	_ = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := n.(type) {
		case *ast.Link:
			line := nodeLine(node, data)
			doc.links = append(doc.links, mdLink{target: string(node.Destination), line: line})
		case *ast.Image:
			line := nodeLine(node, data)
			doc.links = append(doc.links, mdLink{target: string(node.Destination), line: line})
		case *ast.Heading:
			raw := extractPlainText(node, data)
			base := githubSlug(raw)
			if base != "" {
				slug := base
				for n := 1; doc.headings[slug]; n++ {
					slug = fmt.Sprintf("%s-%d", base, n)
				}
				doc.headings[slug] = true
			}
		case *ast.FencedCodeBlock:
			markBlockCodeLines(node, data, doc.fencedCodeLines)
		case *ast.CodeBlock:
			markBlockCodeLines(node, data, doc.indentedCodeLines)
		case *extast.Table:
			expected := len(node.Alignments)
			for child := node.FirstChild(); child != nil; child = child.NextSibling() {
				var pos int
				var label string
				switch r := child.(type) {
				case *extast.TableHeader:
					pos = r.Pos()
					label = "table header"
				case *extast.TableRow:
					pos = r.Pos()
					label = "table row"
				default:
					continue
				}
				if pos < 0 || pos > len(data) {
					continue
				}
				lineNo := 1 + bytes.Count(data[:pos], []byte("\n"))
				rowBytes := data[pos:]
				if nl := bytes.IndexByte(rowBytes, '\n'); nl >= 0 {
					rowBytes = rowBytes[:nl]
				}
				got := goldmarkTableCellCount(string(rowBytes))
				if got != expected {
					doc.tableIssues = append(doc.tableIssues, tableIssueSpec{
						line:    lineNo,
						message: fmt.Sprintf("%s has %d columns, expected %d", label, got, expected),
					})
				}
			}
		case *ast.Paragraph:
			// Catch malformed tables that Goldmark left as a paragraph because header and separator
			// column counts did not match (strictly within the paragraph's own line range).
			lines := node.Lines()
			for i := 1; i < lines.Len(); i++ {
				sepSeg := lines.At(i)
				sepLine := string(sepSeg.Value(data))
				sepCols, ok := parseDelimiterCols(sepLine)
				if !ok {
					continue
				}
				hdrSeg := lines.At(i - 1)
				hdrLine := string(hdrSeg.Value(data))
				if !strings.Contains(hdrLine, "|") {
					continue
				}
				hdrCols := goldmarkTableCellCount(hdrLine)
				if hdrCols != sepCols {
					lineNo := 1 + bytes.Count(data[:sepSeg.Start], []byte("\n"))
					doc.tableIssues = append(doc.tableIssues, tableIssueSpec{
						line:    lineNo,
						message: fmt.Sprintf("table separator has %d columns, expected %d to match header", sepCols, hdrCols),
					})
				}
			}
		}
		return ast.WalkContinue, nil
	})

	return doc
}

func markBlockCodeLines(n ast.Node, src []byte, out map[int]bool) {
	lines := n.Lines()
	for i := 0; i < lines.Len(); i++ {
		seg := lines.At(i)
		lineNo := 1 + bytes.Count(src[:seg.Start], []byte("\n"))
		out[lineNo] = true
	}
}

func nodeLine(n ast.Node, src []byte) int {
	for cur := n; cur != nil; cur = cur.Parent() {
		if cur.Type() == ast.TypeBlock && cur.Lines().Len() > 0 {
			seg := cur.Lines().At(0)
			return 1 + bytes.Count(src[:seg.Start], []byte("\n"))
		}
		if cur.FirstChild() != nil {
			if t, ok := cur.FirstChild().(*ast.Text); ok {
				return 1 + bytes.Count(src[:t.Segment.Start], []byte("\n"))
			}
		}
	}
	return 0
}

func extractPlainText(n ast.Node, src []byte) string {
	var b strings.Builder
	_ = ast.Walk(n, func(cur ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch v := cur.(type) {
		case *ast.Text:
			b.Write(v.Segment.Value(src))
			if v.SoftLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.String:
			b.Write(v.Value)
		}
		return ast.WalkContinue, nil
	})
	return b.String()
}

// githubSlug converts a heading's plain text into a GitHub-style anchor slug.
func githubSlug(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		case r == ' ' || r == '-':
			b.WriteByte('-')
		case r == '_':
			b.WriteByte('_')
		}
	}
	return b.String()
}

func runGitLsFiles(root string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", root, "ls-files"}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git ls-files %s in %s: %w (%s)", strings.Join(args, " "), root, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// listRepoFiles returns tracked and non-ignored candidate files in root (including dotfiles,
// excluding .git). For Git repos/worktrees, git ls-files errors are surfaced instead of falling
// back to a filesystem walk; gitlinks (mode 160000) and untracked embedded repositories are
// preserved so readBoundedRegularFile rejects them explicitly.
func listRepoFiles(root string) ([]string, error) {
	if _, err := os.Lstat(filepath.Join(root, ".git")); err == nil {
		stageOut, err := runGitLsFiles(root, "--stage", "-z")
		if err != nil {
			return nil, err
		}
		otherOut, err := runGitLsFiles(root, "--others", "--exclude-standard", "-z")
		if err != nil {
			return nil, err
		}

		seen := make(map[string]bool)
		var files []string

		// 1. Tracked/staged index entries: format `<mode> <hash> <stage>\t<path>\0`.
		for _, rec := range bytes.Split(stageOut, []byte{0}) {
			if len(rec) == 0 {
				continue
			}
			tab := bytes.IndexByte(rec, '\t')
			if tab < 0 {
				continue
			}
			metaFields := strings.Fields(string(rec[:tab]))
			mode := ""
			if len(metaFields) > 0 {
				mode = metaFields[0]
			}
			rel := path.Clean(filepath.ToSlash(strings.TrimRight(string(rec[tab+1:]), "/")))
			if rel == "." || rel == ".git" || strings.HasPrefix(rel, ".git/") || seen[rel] {
				continue
			}
			if badAnc, _ := findSymlinkAncestor(root, rel); badAnc == "" {
				full := filepath.Join(root, filepath.FromSlash(rel))
				info, statErr := os.Lstat(full)
				if os.IsNotExist(statErr) || errors.Is(statErr, syscall.ENOTDIR) {
					continue
				}
				// Skip obsolete cached regular files replaced on disk by an ordinary directory
				// (not a 160000 gitlink and not an embedded Git repo).
				if mode != "160000" && statErr == nil && info.IsDir() {
					if _, dotGitErr := os.Lstat(filepath.Join(full, ".git")); dotGitErr != nil {
						continue
					}
				}
			}
			seen[rel] = true
			files = append(files, rel)
		}

		// 2. Untracked non-ignored entries (including untracked embedded repos, which git emits with trailing '/').
		for _, tok := range bytes.Split(otherOut, []byte{0}) {
			if len(tok) == 0 {
				continue
			}
			rel := path.Clean(filepath.ToSlash(strings.TrimRight(string(tok), "/")))
			if rel == "." || rel == ".git" || strings.HasPrefix(rel, ".git/") || seen[rel] {
				continue
			}
			seen[rel] = true
			files = append(files, rel)
		}

		sort.Strings(files)
		return files, nil
	}

	var files []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != root && d.Name() == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	sort.Strings(files)
	return files, err
}

// isLink reports whether an Lstat result is a symlink or, on Windows, a junction or other
// link-like reparse point, which Go reports as an irregular file that isn't a directory.
func isLink(info fs.FileInfo) bool {
	return info.Mode()&fs.ModeSymlink != 0 || info.Mode()&(fs.ModeIrregular|fs.ModeDir) == fs.ModeIrregular
}

// findSymlinkAncestor checks every directory prefix of rel under root using Lstat.
// Returns the first ancestor path (slash-separated) that is a symlink or junction, if any.
func findSymlinkAncestor(root, rel string) (string, error) {
	parts := strings.Split(path.Clean(filepath.ToSlash(rel)), "/")
	cur := root
	for i := 0; i < len(parts)-1; i++ {
		if parts[i] == "" || parts[i] == "." {
			continue
		}
		cur = filepath.Join(cur, parts[i])
		info, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				return "", nil
			}
			return "", err
		}
		if isLink(info) {
			return strings.Join(parts[:i+1], "/"), nil
		}
	}
	return "", nil
}

// readBoundedRegularFile checks symlinked ancestors, final lstat type, and size BEFORE opening/reading,
// confines the open to root via os.OpenRoot, and bounds reads to maxBytes.
func readBoundedRegularFile(root, rel string, maxBytes int64, largeFileHint string) (data []byte, fileIssue *Issue, err error) {
	anc, err := findSymlinkAncestor(root, rel)
	if err != nil {
		return nil, nil, err
	}
	if anc != "" {
		return nil, &Issue{
			Category: "file",
			Path:     rel,
			Message:  fmt.Sprintf("path traverses symlink %q (symlinks are not allowed in the wiki)", anc),
		}, nil
	}

	full := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Lstat(full)
	if err != nil {
		return nil, nil, err
	}
	if isLink(info) {
		return nil, &Issue{
			Category: "file",
			Path:     rel,
			Message:  "symlinks are not allowed in the wiki",
		}, nil
	}
	if !info.Mode().IsRegular() {
		if info.IsDir() {
			return nil, &Issue{
				Category: "file",
				Path:     rel,
				Message:  "embedded git repository or gitlink is not allowed in the wiki",
			}, nil
		}
		return nil, &Issue{
			Category: "file",
			Path:     rel,
			Message:  fmt.Sprintf("non-regular file (%s) is not allowed in the wiki", info.Mode().Type()),
		}, nil
	}
	if info.Size() > maxBytes {
		return nil, &Issue{
			Category: "size",
			Path:     rel,
			Message:  withHint(fmt.Sprintf("file is %d bytes (limit is %d bytes)", info.Size(), maxBytes), largeFileHint),
		}, nil
	}

	rootFS, err := os.OpenRoot(root)
	if err != nil {
		return nil, nil, err
	}
	defer rootFS.Close()

	f, err := rootFS.Open(filepath.FromSlash(rel))
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()

	limited, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(limited)) > maxBytes {
		return nil, &Issue{
			Category: "size",
			Path:     rel,
			Message:  withHint(fmt.Sprintf("file exceeds the %d byte limit", maxBytes), largeFileHint),
		}, nil
	}
	return limited, nil, nil
}

func withHint(msg, hint string) string {
	if hint == "" {
		return msg
	}
	return msg + "; " + hint
}

// CheckFileSafety validates file types (no symlinks/special files), the configured size limit,
// and secret patterns across all tracked/non-ignored files BEFORE `git add -A` stages blobs.
func CheckFileSafety(root string, cfg config.Wiki) ([]Issue, error) {
	allFiles, err := listRepoFiles(root)
	if err != nil {
		return nil, err
	}
	var issues []Issue
	for _, rel := range allFiles {
		data, fileIss, err := readBoundedRegularFile(root, rel, cfg.MaxFileBytes, cfg.Hints.LargeFile)
		if err != nil {
			return nil, err
		}
		if fileIss != nil {
			issues = append(issues, *fileIss)
			continue
		}
		issues = append(issues, checkSecrets(rel, data, cfg.Hints.Secret)...)
	}
	return issues, nil
}

// CheckRepo runs all structural, Markdown hygiene, naming, size, file-type, and secret checks
// unconditionally across the entire repo, using the rules in cfg.
func CheckRepo(root string, cfg config.Wiki) ([]Issue, error) {
	allFiles, err := listRepoFiles(root)
	if err != nil {
		return nil, err
	}

	fileSet := make(map[string]bool, len(allFiles))
	dirSet := map[string]bool{".": true}
	for _, f := range allFiles {
		fileSet[f] = true
		for d := path.Dir(f); d != "." && d != "/"; d = path.Dir(d) {
			dirSet[d] = true
		}
	}

	var issues []Issue
	docs := make(map[string]parsedDoc)

	// 1. Validate file type, bounded size, secrets, naming, and parse Markdown (all repo .md files).
	for _, rel := range allFiles {
		if cfg.Naming.Enabled && !cfg.IsNamingExempt(topSegment(rel)) {
			issues = append(issues, checkNaming(rel, cfg.Naming.UppercaseAllowed)...)
		}

		data, fileIss, err := readBoundedRegularFile(root, rel, cfg.MaxFileBytes, cfg.Hints.LargeFile)
		if err != nil {
			return nil, err
		}
		if fileIss != nil {
			issues = append(issues, *fileIss)
			continue
		}

		issues = append(issues, checkSecrets(rel, data, cfg.Hints.Secret)...)
		if strings.HasSuffix(rel, ".md") {
			doc := parseMarkdownDoc(data)
			docs[rel] = doc
			issues = append(issues, checkMarkdownHygiene(rel, data, doc)...)
		}
	}

	// 2. Repo-wide relative link, heading-anchor, and orphan checks.
	linked := make(map[string]bool)
	rootLinks := make(map[string]bool)
	var mdPaths []string
	for p := range docs {
		mdPaths = append(mdPaths, p)
	}
	sort.Strings(mdPaths)

	for _, src := range mdPaths {
		doc := docs[src]
		srcDir := path.Dir(src)
		for _, lnk := range doc.links {
			target := strings.TrimSpace(lnk.target)
			if target == "" {
				issues = append(issues, Issue{
					Category: "link",
					Path:     src,
					Line:     lnk.line,
					Message:  "empty link destination",
				})
				continue
			}
			if driveLinkRE.MatchString(unescapeQuiet(target)) {
				issues = append(issues, absoluteLinkIssue(src, lnk.line, target))
				continue
			}
			if schemeRE.MatchString(target) {
				continue
			}

			filePart := target
			fragment := ""
			if idx := strings.IndexByte(target, '#'); idx >= 0 {
				filePart = target[:idx]
				fragment = target[idx+1:]
			}

			if filePart == "" {
				if fragment != "" {
					frag := strings.ToLower(unescapeQuiet(fragment))
					if !doc.headings[frag] {
						issues = append(issues, Issue{
							Category: "link",
							Path:     src,
							Line:     lnk.line,
							Message:  fmt.Sprintf("broken heading anchor #%s", fragment),
						})
					}
				}
				continue
			}

			decoded := unescapeQuiet(filePart)
			if strings.HasPrefix(decoded, "/") || strings.HasPrefix(decoded, "\\") {
				issues = append(issues, absoluteLinkIssue(src, lnk.line, target))
				continue
			}

			var resolved string
			if srcDir == "." {
				resolved = path.Clean(decoded)
			} else {
				resolved = path.Clean(path.Join(srcDir, decoded))
			}
			if resolved == ".." || strings.HasPrefix(resolved, "../") {
				issues = append(issues, Issue{
					Category: "link",
					Path:     src,
					Line:     lnk.line,
					Message:  fmt.Sprintf("link escapes wiki root: %s", target),
				})
				continue
			}

			isTrackedFile := fileSet[resolved]
			isTrackedDir := dirSet[resolved]
			if !isTrackedFile && !isTrackedDir {
				issues = append(issues, Issue{
					Category: "link",
					Path:     src,
					Line:     lnk.line,
					Message:  fmt.Sprintf("broken relative link -> %s", target),
				})
				continue
			}

			if resolved != src {
				linked[resolved] = true
			}
			if src == "README.md" {
				rootLinks[resolved] = true
			}
			targetDocPath := resolved
			if isTrackedDir {
				dirReadme := path.Join(resolved, "README.md")
				if dirReadme != src {
					linked[dirReadme] = true
				}
				if src == "README.md" {
					rootLinks[dirReadme] = true
				}
				targetDocPath = dirReadme
			}

			if fragment != "" && strings.HasSuffix(targetDocPath, ".md") {
				if targetDoc, ok := docs[targetDocPath]; ok {
					frag := strings.ToLower(unescapeQuiet(fragment))
					if !targetDoc.headings[frag] {
						issues = append(issues, Issue{
							Category: "link",
							Path:     src,
							Line:     lnk.line,
							Message:  fmt.Sprintf("broken heading anchor %s -> #%s", targetDocPath, fragment),
						})
					}
				}
			}
		}
	}

	// Orphan check.
	for _, rel := range allFiles {
		if cfg.IsIndexExempt(topSegment(rel)) || unlinkedOK[path.Base(rel)] {
			continue
		}
		if !linked[rel] {
			issues = append(issues, Issue{
				Category: "orphan",
				Path:     rel,
				Message:  "not linked from any page (add it to its folder README.md)",
			})
		}
	}

	// Top-level content folder README & root index check (index_exempt_dirs are skipped).
	topDirs := make(map[string]bool)
	for _, rel := range allFiles {
		if top := topSegment(rel); top != "" && !strings.HasPrefix(top, ".") && !cfg.IsIndexExempt(top) {
			topDirs[top] = true
		}
	}
	var sortedTops []string
	for top := range topDirs {
		sortedTops = append(sortedTops, top)
	}
	sort.Strings(sortedTops)
	for _, top := range sortedTops {
		readme := path.Join(top, "README.md")
		if !fileSet[readme] {
			issues = append(issues, Issue{
				Category: "structure",
				Path:     top,
				Message:  fmt.Sprintf("top-level folder is missing %s", readme),
			})
		} else if !rootLinks[readme] && !rootLinks[top] {
			issues = append(issues, Issue{
				Category: "structure",
				Path:     "README.md",
				Message:  fmt.Sprintf("root README.md does not link to %s", readme),
			})
		}
	}

	return issues, nil
}

func absoluteLinkIssue(src string, line int, target string) Issue {
	return Issue{
		Category: "link",
		Path:     src,
		Line:     line,
		Message:  fmt.Sprintf("absolute link %q (use a relative path)", target),
	}
}

func checkSecrets(rel string, data []byte, hint string) []Issue {
	if !utf8.Valid(data) {
		return nil
	}
	var issues []Issue
	lines := strings.Split(string(data), "\n")
	for idx, line := range lines {
		for _, pat := range secretPatterns {
			if pat.re.MatchString(line) {
				issues = append(issues, Issue{
					Category: "secret",
					Path:     rel,
					Line:     idx + 1,
					Message:  withHint(fmt.Sprintf("looks like a committed %s", pat.name), hint),
				})
			}
		}
	}
	return issues
}

func checkNaming(rel string, uppercaseAllowed []string) []Issue {
	if namingExemptRootFiles[rel] {
		return nil
	}
	var issues []Issue
	parts := strings.Split(rel, "/")
	for i := 0; i < len(parts)-1; i++ {
		if !dirSegRE.MatchString(parts[i]) {
			issues = append(issues, Issue{
				Category: "naming",
				Path:     rel,
				Message:  fmt.Sprintf("directory %q must be lowercase with underscores/hyphens", parts[i]),
			})
		}
	}
	base := parts[len(parts)-1]
	allowed := false
	for _, n := range uppercaseAllowed {
		if n == base {
			allowed = true
			break
		}
	}
	if !allowed && !fileNameRE.MatchString(base) {
		msg := fmt.Sprintf("filename %q must be lowercase with underscores/hyphens", base)
		if len(uppercaseAllowed) > 0 {
			msg += fmt.Sprintf(" (only %s may keep uppercase letters)", strings.Join(uppercaseAllowed, ", "))
		}
		issues = append(issues, Issue{
			Category: "naming",
			Path:     rel,
			Message:  msg,
		})
	}
	return issues
}

func stripContainerPrefix(line string) string {
	s := listPrefixRE.ReplaceAllString(line, "")
	if s == line {
		s = quotePrefixRE.ReplaceAllString(line, "")
	}
	return s
}

func checkMarkdownHygiene(rel string, data []byte, doc parsedDoc) []Issue {
	fencedCodeLines := doc.fencedCodeLines
	indentedCodeLines := doc.indentedCodeLines
	var issues []Issue
	if !utf8.Valid(data) {
		issues = append(issues, Issue{
			Category: "markdown",
			Path:     rel,
			Message:  "file is not valid UTF-8",
		})
		return issues
	}
	if bytes.Contains(data, []byte("\r\n")) {
		issues = append(issues, Issue{
			Category: "markdown",
			Path:     rel,
			Message:  "contains CRLF (Windows) line endings; use LF",
		})
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		issues = append(issues, Issue{
			Category: "markdown",
			Path:     rel,
			Message:  "missing trailing newline",
		})
	}

	// CRLF is reported above; drop the \r so the line checks below still work.
	normalized := strings.ReplaceAll(string(data), "\r\n", "\n")
	rawLines := strings.Split(strings.TrimSuffix(normalized, "\n"), "\n")
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	fenceStartLine := 0

	inCode := make([]bool, len(rawLines))
	for i := range rawLines {
		if fencedCodeLines[i+1] || indentedCodeLines[i+1] {
			inCode[i] = true
		}
	}

	openConflictLine := 0

	for idx, line := range rawLines {
		lineNo := idx + 1
		effective := stripContainerPrefix(line)
		trimmed := strings.TrimLeft(effective, " ")

		if !inFence {
			// Indented code blocks are literal content, never fence boundaries.
			if indentedCodeLines[lineNo] {
				continue
			}
			// Detect opening fences (both top-level and indented inside lists/blockquotes).
			leadingSpaces := len(line) - len(strings.TrimLeft(line, " "))
			isContainerFence := effective != line
			if (leadingSpaces <= 3 || isContainerFence || (lineNo < len(rawLines) && fencedCodeLines[lineNo+1])) &&
				(strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")) {
				ch := trimmed[0]
				cnt := 0
				for cnt < len(trimmed) && trimmed[cnt] == ch {
					cnt++
				}
				if ch == '~' || !strings.ContainsRune(trimmed[cnt:], '`') {
					inFence = true
					fenceChar = ch
					fenceLen = cnt
					fenceStartLine = lineNo
					inCode[idx] = true
					continue
				}
			}
		} else {
			inCode[idx] = true
			// Never treat a line Goldmark parsed as interior fenced-block content as a closing fence
			// (e.g. a literal `> ``` ` line inside a top-level fenced Markdown example).
			if fencedCodeLines[lineNo] {
				continue
			}
			if len(trimmed) >= fenceLen && trimmed[0] == fenceChar {
				cnt := 0
				for cnt < len(trimmed) && trimmed[cnt] == fenceChar {
					cnt++
				}
				if cnt >= fenceLen && strings.TrimSpace(trimmed[cnt:]) == "" {
					inFence = false
					fenceChar = 0
					fenceLen = 0
				}
			}
			continue
		}

		if inCode[idx] {
			continue
		}

		// Conflict marker group check (never flag standalone Setext H1 `=======`).
		switch {
		case strings.HasPrefix(line, "<<<<<<< "):
			openConflictLine = lineNo
			issues = append(issues, Issue{
				Category: "markdown",
				Path:     rel,
				Line:     lineNo,
				Message:  "contains unresolved Git conflict marker",
			})
		case strings.HasPrefix(line, ">>>>>>> "):
			openConflictLine = 0
			issues = append(issues, Issue{
				Category: "markdown",
				Path:     rel,
				Line:     lineNo,
				Message:  "contains unresolved Git conflict marker",
			})
		case line == "=======" && openConflictLine > 0:
			issues = append(issues, Issue{
				Category: "markdown",
				Path:     rel,
				Line:     lineNo,
				Message:  "contains unresolved Git conflict marker",
			})
		}

		// Heading spacing check.
		if badHeadingRE.MatchString(line) {
			issues = append(issues, Issue{
				Category: "markdown",
				Path:     rel,
				Line:     lineNo,
				Message:  "heading must have a space after '#' and non-empty title",
			})
		}

		// Spaced link syntax like [text] (url) outside inline code.
		stripped := inlineCodeRE.ReplaceAllString(line, "")
		if spacedLinkRE.MatchString(stripped) {
			issues = append(issues, Issue{
				Category: "markdown",
				Path:     rel,
				Line:     lineNo,
				Message:  "malformed Markdown link with space between ']' and '('",
			})
		}
	}

	if inFence {
		issues = append(issues, Issue{
			Category: "markdown",
			Path:     rel,
			Line:     fenceStartLine,
			Message:  "unclosed fenced code block",
		})
	}

	// Report GFM table column mismatches discovered from Goldmark's parsed table/paragraph AST.
	for _, ti := range doc.tableIssues {
		issues = append(issues, Issue{
			Category: "markdown",
			Path:     rel,
			Line:     ti.line,
			Message:  ti.message,
		})
	}

	return issues
}

// goldmarkTableCellCount counts raw cells on a GFM table row using the pinned Goldmark
// table parser's exact delimiter rule (extension/table.go:parseRow): a `|` splits cells
// unless the byte immediately preceding it is `\`.
func goldmarkTableCellCount(rawLine string) int {
	line := strings.TrimSpace(rawLine)
	pos := 0
	limit := len(line)
	if limit > 0 && line[pos] == '|' {
		pos++
	}
	if limit > pos && line[limit-1] == '|' && (limit-1 == 0 || line[limit-2] != '\\') {
		limit--
	}
	count := 0
	for pos < limit {
		closure := pos
		for ; closure < limit; closure++ {
			if line[closure] == '|' && (closure == 0 || line[closure-1] != '\\') {
				break
			}
		}
		count++
		pos = closure + 1
	}
	return count
}

func parseDelimiterCols(line string) (int, bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.Contains(trimmed, "-") || !strings.Contains(trimmed, "|") {
		return 0, false
	}
	cols := strings.Split(trimmed, "|")
	if len(cols) > 0 && strings.TrimSpace(cols[0]) == "" {
		cols = cols[1:]
	}
	if len(cols) > 0 && strings.TrimSpace(cols[len(cols)-1]) == "" {
		cols = cols[:len(cols)-1]
	}
	if len(cols) == 0 {
		return 0, false
	}
	for _, c := range cols {
		if !tableSepCellRE.MatchString(strings.TrimSpace(c)) {
			return 0, false
		}
	}
	return len(cols), true
}

func unescapeQuiet(s string) string {
	u, err := url.PathUnescape(s)
	if err != nil {
		return s
	}
	return u
}

// Backlinks returns all Markdown files in root that link to targetPath.
// Returns an error if targetPath does not exist inside root or is a symlink.
func Backlinks(root, targetPath string, cfg config.Wiki) ([]string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	absTarget := targetPath
	if !filepath.IsAbs(absTarget) {
		absTarget = filepath.Join(absRoot, targetPath)
	}
	absTarget, err = filepath.Abs(absTarget)
	if err != nil {
		return nil, err
	}
	relTarget, err := filepath.Rel(absRoot, absTarget)
	relTarget = path.Clean(filepath.ToSlash(relTarget))
	// Rel fails when the paths are on different Windows drives.
	if err != nil || relTarget == ".." || strings.HasPrefix(relTarget, "../") {
		return nil, fmt.Errorf("path %q is outside wiki root %s", targetPath, absRoot)
	}

	if anc, err := findSymlinkAncestor(absRoot, relTarget); err != nil {
		return nil, err
	} else if anc != "" {
		return nil, fmt.Errorf("target path %q traverses symlink %q (symlinks are not allowed in the wiki)", targetPath, anc)
	}

	info, err := os.Lstat(absTarget)
	if err != nil {
		return nil, fmt.Errorf("target path %q does not exist: %w", targetPath, err)
	}
	if isLink(info) {
		return nil, fmt.Errorf("target path %q is a symlink (not allowed in the wiki)", targetPath)
	}

	targetSet := map[string]bool{relTarget: true}
	if info.IsDir() {
		targetSet[path.Join(relTarget, "README.md")] = true
	} else if path.Base(relTarget) == "README.md" && path.Dir(relTarget) != "." {
		targetSet[path.Dir(relTarget)] = true
	}

	allFiles, err := listRepoFiles(absRoot)
	if err != nil {
		return nil, err
	}
	var sources []string
	for _, rel := range allFiles {
		if !strings.HasSuffix(rel, ".md") {
			continue
		}
		data, fileIss, err := readBoundedRegularFile(absRoot, rel, cfg.MaxFileBytes, "")
		if err != nil {
			return nil, err
		}
		if fileIss != nil {
			continue
		}
		doc := parseMarkdownDoc(data)
		srcDir := path.Dir(rel)
		found := false
		for _, lnk := range doc.links {
			target := strings.TrimSpace(lnk.target)
			if target == "" || driveLinkRE.MatchString(unescapeQuiet(target)) || schemeRE.MatchString(target) {
				continue
			}
			filePart := target
			if idx := strings.IndexByte(target, '#'); idx >= 0 {
				filePart = target[:idx]
			}
			if filePart == "" {
				continue
			}
			decoded := unescapeQuiet(filePart)
			if strings.HasPrefix(decoded, "/") || strings.HasPrefix(decoded, "\\") {
				continue
			}
			resolved := path.Clean(decoded)
			if srcDir != "." {
				resolved = path.Clean(path.Join(srcDir, decoded))
			}
			if targetSet[resolved] || targetSet[path.Join(resolved, "README.md")] {
				found = true
				break
			}
		}
		if found {
			sources = append(sources, rel)
		}
	}
	sort.Strings(sources)
	return sources, nil
}
