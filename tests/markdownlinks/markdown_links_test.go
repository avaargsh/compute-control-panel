// Package markdownlinks checks that relative links in the repository's
// Markdown files point at files and headings that exist in this checkout.
//
// The check is offline: links with a URL scheme (https:, mailto:, ...) are
// not fetched. docs/operations/CANDIDATE-BUNDLE.md is installed as the
// bundle's README.md by scripts/package-candidate.sh, so its links resolve
// from the bundle root and each target must also be copied by that script.
package markdownlinks

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode"
)

const (
	bundleReadme  = "docs/operations/CANDIDATE-BUNDLE.md"
	packageScript = "scripts/package-candidate.sh"
)

// skipDirs are never walked: build output and dependencies. Hidden
// directories other than .github are skipped too: CI checks out other
// revisions into paths such as .pool-main-baseline inside the workspace,
// and those copies are not this checkout's documentation.
var skipDirs = map[string]bool{
	"bin":          true,
	"dist":         true,
	"node_modules": true,
	"vendor":       true,
}

type link struct {
	line   int
	target string
}

func TestRelativeMarkdownLinksResolve(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	files := markdownFiles(t, root)
	if len(files) == 0 {
		t.Fatal("no Markdown files found; the repository root was not located")
	}
	script, err := os.ReadFile(filepath.Join(root, packageScript))
	if err != nil {
		t.Fatal(err)
	}

	anchors := map[string]map[string]bool{}
	anchorsFor := func(rel string) map[string]bool {
		if a, ok := anchors[rel]; ok {
			return a
		}
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		anchors[rel] = headingAnchors(string(data))
		return anchors[rel]
	}

	checked := 0
	for _, rel := range files {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		for _, l := range extractLinks(string(data)) {
			problem := checkLink(root, rel, l.target, string(script), anchorsFor)
			checked++
			if problem != "" {
				t.Errorf("%s:%d: link %q: %s", rel, l.line, l.target, problem)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no relative links were checked")
	}
	t.Logf("checked %d links in %d Markdown files", checked, len(files))
}

// checkLink returns "" when target resolves, or a short reason when it does not.
func checkLink(root, rel, target, script string, anchorsFor func(string) map[string]bool) string {
	if hasScheme(target) || strings.HasPrefix(target, "//") {
		return ""
	}
	pathPart, fragment, _ := strings.Cut(target, "#")
	if pathPart == "" {
		if fragment == "" || anchorsFor(rel)[fragment] {
			return ""
		}
		return fmt.Sprintf("no heading or anchor %q in this file", fragment)
	}
	if q := strings.IndexByte(pathPart, '?'); q >= 0 {
		pathPart = pathPart[:q]
	}

	base := path.Dir(rel)
	if rel == bundleReadme {
		base = "."
	}
	var resolved string
	if strings.HasPrefix(pathPart, "/") {
		resolved = path.Clean(strings.TrimPrefix(pathPart, "/"))
	} else {
		resolved = path.Clean(path.Join(base, pathPart))
	}
	if resolved == ".." || strings.HasPrefix(resolved, "../") {
		return "resolves outside the repository"
	}
	info, err := os.Stat(filepath.Join(root, filepath.FromSlash(resolved)))
	if err != nil {
		return fmt.Sprintf("target %s does not exist", resolved)
	}
	if rel == bundleReadme && !strings.Contains(script, resolved) {
		return fmt.Sprintf("bundle README links %s, which %s does not copy into the bundle", resolved, packageScript)
	}
	if fragment != "" && !info.IsDir() && strings.HasSuffix(strings.ToLower(resolved), ".md") {
		if !anchorsFor(resolved)[fragment] {
			return fmt.Sprintf("no heading or anchor %q in %s", fragment, resolved)
		}
	}
	return ""
}

var schemeRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)

func hasScheme(target string) bool { return schemeRE.MatchString(target) }

func markdownFiles(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && skipDir(p, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 || !strings.EqualFold(filepath.Ext(p), ".md") {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	return files
}

// skipDir reports whether the walk should not descend into dir: a
// listed output directory, a hidden directory other than .github, or a
// nested checkout that has its own .git entry.
func skipDir(dir, name string) bool {
	if skipDirs[name] || (strings.HasPrefix(name, ".") && name != ".github") {
		return true
	}
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

var (
	fenceRE      = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")
	inlineLinkRE = regexp.MustCompile(`!?\[[^\]]*\]\(\s*(<[^>]*>|[^)\s]+)(?:\s+(?:"[^"]*"|'[^']*'|\([^)]*\)))?\s*\)`)
	refDefRE     = regexp.MustCompile(`^ {0,3}\[[^\]]+\]:\s*(<[^>]*>|\S+)`)
	headingRE    = regexp.MustCompile(`^ {0,3}(#{1,6})\s+(.*?)\s*#*\s*$`)
	htmlAnchorRE = regexp.MustCompile(`<a\s+[^>]*(?:id|name)\s*=\s*"([^"]+)"`)
)

// extractLinks returns inline, image, and reference-definition link targets
// outside fenced code blocks and code spans.
func extractLinks(doc string) []link {
	var links []link
	forEachProseLine(doc, func(n int, line string) {
		line = stripCodeSpans(line)
		if m := refDefRE.FindStringSubmatch(line); m != nil {
			links = append(links, link{n, strings.Trim(m[1], "<>")})
			return
		}
		for _, m := range inlineLinkRE.FindAllStringSubmatch(line, -1) {
			links = append(links, link{n, strings.Trim(m[1], "<>")})
		}
	})
	return links
}

// forEachProseLine calls fn with the 1-based number of each line outside a
// fenced code block.
func forEachProseLine(doc string, fn func(int, string)) {
	fence := ""
	for i, line := range strings.Split(doc, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if m := fenceRE.FindStringSubmatch(line); m != nil {
			marker := m[1]
			switch {
			case fence == "":
				fence = marker
				continue
			case marker[0] == fence[0] && len(marker) >= len(fence) &&
				strings.TrimSpace(line[strings.Index(line, marker)+len(marker):]) == "":
				fence = ""
				continue
			}
		}
		if fence != "" {
			continue
		}
		fn(i+1, line)
	}
}

// headingAnchors returns the GitHub-style anchors of a document's ATX
// headings plus any explicit <a id> or <a name> anchors.
func headingAnchors(doc string) map[string]bool {
	anchors := map[string]bool{}
	seen := map[string]int{}
	forEachProseLine(doc, func(_ int, line string) {
		for _, m := range htmlAnchorRE.FindAllStringSubmatch(line, -1) {
			anchors[m[1]] = true
		}
		m := headingRE.FindStringSubmatch(line)
		if m == nil {
			return
		}
		slug := slugify(m[2])
		if n := seen[slug]; n > 0 {
			anchors[fmt.Sprintf("%s-%d", slug, n)] = true
		} else {
			anchors[slug] = true
		}
		seen[slug]++
	})
	return anchors
}

var (
	mdLinkTextRE = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	htmlTagRE    = regexp.MustCompile(`<[^>]+>`)
)

// slugify approximates GitHub's heading anchors: inline links keep their
// text, HTML tags are dropped, letters are lower-cased, characters other
// than letters, digits, marks, spaces, hyphens, and underscores are
// removed, and each space becomes a hyphen.
func slugify(heading string) string {
	heading = mdLinkTextRE.ReplaceAllString(heading, "$1")
	heading = htmlTagRE.ReplaceAllString(heading, "")
	var b strings.Builder
	for _, r := range strings.ToLower(heading) {
		switch {
		case r == ' ':
			b.WriteRune('-')
		case r == '-' || r == '_':
			b.WriteRune(r)
		case isWordRune(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)
}

// stripCodeSpans removes `code` spans, matching a backtick run only with a
// closing run of the same length. An unmatched run is kept as text.
func stripCodeSpans(line string) string {
	var b strings.Builder
	for i := 0; i < len(line); {
		if line[i] != '`' {
			b.WriteByte(line[i])
			i++
			continue
		}
		j := i
		for j < len(line) && line[j] == '`' {
			j++
		}
		run := line[i:j]
		end := -1
		for k := j; k < len(line); {
			if line[k] != '`' {
				k++
				continue
			}
			m := k
			for m < len(line) && line[m] == '`' {
				m++
			}
			if m-k == len(run) {
				end = m
				break
			}
			k = m
		}
		if end < 0 {
			b.WriteString(run)
			i = j
			continue
		}
		i = end
	}
	return b.String()
}
