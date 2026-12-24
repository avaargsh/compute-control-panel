package issuetemplate

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// TestIssueTemplatePathsAndMakeTargetsExist fails when bug_report.yml,
// config.yml, or SECURITY.md names a repository path or Makefile target
// that is not present in this checkout. Prose in those files must not use
// the word "make" except as "make <target>".
func TestIssueTemplatePathsAndMakeTargetsExist(t *testing.T) {
	root := filepath.Clean("..")
	relFiles := []string{
		".github/ISSUE_TEMPLATE/bug_report.yml",
		".github/ISSUE_TEMPLATE/config.yml",
		".github/ISSUE_TEMPLATE/feature_suggestion.yml",
		"SECURITY.md",
	}
	bodies := make(map[string]string, len(relFiles))
	for _, rel := range relFiles {
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		bodies[rel] = string(data)
	}

	makefile, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	targets := makefileTargets(string(makefile))

	for _, rel := range relFiles {
		checkDocumentRefs(t, root, targets, rel, bodies[rel])
	}

	bug := bodies[".github/ISSUE_TEMPLATE/bug_report.yml"]
	for _, needle := range []string{
		"make demo",
		"cmd/ccp-demo",
		"docs/product/DEMO-CONSOLE-QUICKSTART.md",
		"docs/operations/docker-demo.md",
		"Dockerfile",
		"make package",
		"docs/operations/CANDIDATE-BUNDLE.md",
		"docs/operations/REACT-PREVIEW-BUNDLE.md",
		"cmd/migrate",
		"migrations",
		"Makefile",
		"go.mod",
		"SECURITY.md",
	} {
		if !strings.Contains(bug, needle) {
			t.Errorf("bug_report.yml does not reference %q", needle)
		}
	}

	config := bodies[".github/ISSUE_TEMPLATE/config.yml"]
	for _, path := range []string{
		"docs/product/DEMO-CONSOLE-QUICKSTART.md",
		"docs/operations/docker-demo.md",
		"docs/operations/CANDIDATE-BUNDLE.md",
		"docs/operations/REACT-PREVIEW-BUNDLE.md",
		"SECURITY.md",
	} {
		needle := "https://github.com/avaargsh/compute-control-panel/blob/main/" + path
		if !strings.Contains(config, needle) {
			t.Errorf("config.yml missing contact link %s", needle)
		}
	}
	if !strings.Contains(config, "blank_issues_enabled:") {
		t.Error("config.yml does not set blank_issues_enabled")
	}

	suggestion := bodies[".github/ISSUE_TEMPLATE/feature_suggestion.yml"]
	for _, needle := range []string{"id: goal", "id: existing_behavior", "id: success", "id: safety", "SECURITY.md", "no credentials"} {
		if !strings.Contains(suggestion, needle) {
			t.Errorf("feature_suggestion.yml missing %q", needle)
		}
	}
	security := bodies["SECURITY.md"]
	if !strings.Contains(security, "If GitHub shows **Report a vulnerability**") ||
		!strings.Contains(security, "If that private form is unavailable") {
		t.Error("SECURITY.md does not explain when private reporting is available")
	}
	for _, body := range []string{security, config} {
		if strings.Contains(body, "/security/advisories/new") {
			t.Error("reporting guidance must not promise a direct advisory form")
		}
	}
	if !strings.Contains(security, "Do not open a public issue") || !strings.Contains(security, "exploit details") {
		t.Error("SECURITY.md does not tell reporters to keep exploit details out of public issues")
	}
}

func TestDriftCheckerRejectsMissingPathAndTarget(t *testing.T) {
	body := "See `make absent` and `docs/does-not-exist.md`.\n"
	if got := makeTargets(body); len(got) != 1 || got[0] != "absent" {
		t.Fatalf("targets %#v", got)
	}
	if got := repoPaths(body); len(got) != 1 || got[0] != "docs/does-not-exist.md" {
		t.Fatalf("paths %#v", got)
	}
	if _, ok := makefileTargets(".PHONY: demo\n\ndemo:\n\ttrue\n")["absent"]; ok {
		t.Fatal("absent target parsed from Makefile")
	}
	if _, ok := makefileTargets(".PHONY: demo\n\ndemo:\n\ttrue\n")["demo"]; !ok {
		t.Fatal("demo target missing from Makefile parse")
	}
	if err := pathExists(t.TempDir(), "docs/does-not-exist.md"); err == nil {
		t.Fatal("missing path accepted")
	}
}

func checkDocumentRefs(t *testing.T, root string, targets map[string]struct{}, rel, body string) {
	t.Helper()
	for _, path := range unique(append(githubBlobPaths(body), repoPaths(body)...)) {
		if err := pathExists(root, path); err != nil {
			t.Errorf("%s references missing path %q: %v", rel, path, err)
		}
	}
	for _, target := range unique(makeTargets(body)) {
		if _, ok := targets[target]; !ok {
			t.Errorf("%s references make target %q, which is not in the Makefile", rel, target)
		}
	}
}

func pathExists(root, rel string) error {
	rel = strings.TrimPrefix(rel, "./")
	rel = strings.TrimRight(rel, "/")
	if rel == "" || filepath.IsAbs(rel) || strings.Contains(rel, "..") {
		return os.ErrInvalid
	}
	info, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	if info.IsDir() || info.Mode().IsRegular() {
		return nil
	}
	return os.ErrInvalid
}

func makefileTargets(src string) map[string]struct{} {
	out := map[string]struct{}{}
	for _, line := range strings.Split(src, "\n") {
		if strings.HasPrefix(line, ".PHONY:") {
			fields := strings.Fields(line)
			for _, field := range fields[1:] {
				out[field] = struct{}{}
			}
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") || line[0] == '\t' || line[0] == ' ' {
			continue
		}
		name, _, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if name == "" || strings.ContainsAny(name, "=$%?* ") {
			continue
		}
		out[name] = struct{}{}
	}
	return out
}

var (
	githubBlobPath = regexp.MustCompile(`https://github\.com/avaargsh/compute-control-panel/(?:blob|tree)/main/([A-Za-z0-9_./+-]+)`)
	repoPath       = regexp.MustCompile(`(?:\A|[\s` + "`" + `'"(\[/])((?:\.github|docs|cmd|scripts|migrations|internal|native)/[A-Za-z0-9_./+-]+|(?:Makefile|Dockerfile|SECURITY\.md|README\.md|CONTRIBUTING\.md|go\.mod|AGENTS\.md|migrations))\b`)
	makeTarget     = regexp.MustCompile(`(?:\A|[\s` + "`" + `'"(\[])make\s+([A-Za-z0-9_.-]+)`)
)

func githubBlobPaths(body string) []string {
	var paths []string
	for _, match := range githubBlobPath.FindAllStringSubmatch(body, -1) {
		paths = append(paths, trimRef(match[1]))
	}
	return paths
}

func repoPaths(body string) []string {
	var paths []string
	for _, match := range repoPath.FindAllStringSubmatch(body, -1) {
		paths = append(paths, trimRef(match[1]))
	}
	return paths
}

func makeTargets(body string) []string {
	var targets []string
	for _, match := range makeTarget.FindAllStringSubmatch(body, -1) {
		targets = append(targets, match[1])
	}
	return targets
}

func trimRef(path string) string {
	return strings.TrimRight(path, ".,:);")
}

func unique(items []string) []string {
	seen := map[string]struct{}{}
	for _, item := range items {
		if item == "" {
			continue
		}
		seen[item] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for item := range seen {
		out = append(out, item)
	}
	sort.Strings(out)
	return out
}
