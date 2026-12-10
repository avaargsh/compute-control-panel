package markdownlinks

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestExtractLinksSkipsCodeAndKeepsLineNumbers(t *testing.T) {
	doc := strings.Join([]string{
		"See [guide](docs/a.md) and ![img](img/x.png \"title\").",
		"Inline `[not](a-link.md)` code and [ok](<b c.md>).",
		"```bash",
		"echo [nope](inside-fence.md)",
		"# not a heading",
		"```",
		"~~~~",
		"```",
		"[still](fenced.md)",
		"~~~~",
		"[ref]: ../other.md#part",
		"[web](https://example.com/x.md) [top](#intro)",
	}, "\n")
	got := extractLinks(doc)
	want := []link{
		{1, "docs/a.md"},
		{1, "img/x.png"},
		{2, "b c.md"},
		{11, "../other.md#part"},
		{12, "https://example.com/x.md"},
		{12, "#intro"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("extractLinks =\n%v\nwant\n%v", got, want)
	}
}

func TestHeadingAnchorsFollowGitHubSlugs(t *testing.T) {
	doc := strings.Join([]string{
		"# Compute Control Panel",
		"## Current status (2026-11-24)",
		"### Apply the database migrations",
		"## `make demo` & [Docker](docs/x.md) ##",
		"## 本地 Demo 快速开始",
		"## Repeat",
		"## Repeat",
		"```",
		"## Fenced",
		"```",
		`<a id="custom-anchor"></a>`,
	}, "\n")
	got := headingAnchors(doc)
	for _, a := range []string{
		"compute-control-panel",
		"current-status-2026-11-24",
		"apply-the-database-migrations",
		"make-demo--docker",
		"本地-demo-快速开始",
		"repeat",
		"repeat-1",
		"custom-anchor",
	} {
		if !got[a] {
			t.Errorf("anchor %q missing from %v", a, got)
		}
	}
	if got["fenced"] {
		t.Error("heading inside a code fence produced an anchor")
	}
}

func TestCheckLinkReportsBrokenTargets(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("README.md", "# Title\n## Local checks\n")
	write("docs/guide.md", "# Guide\n")
	write("docs/product/QUICK.md", "# Quick\n")
	write(bundleReadme, "# Bundle\n")
	script := "install -D docs/product/QUICK.md \"$payload/docs/product/QUICK.md\"\n"
	anchorsFor := func(rel string) map[string]bool {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		return headingAnchors(string(data))
	}

	for _, tc := range []struct {
		from, target, wantProblem string
	}{
		{"docs/guide.md", "../README.md#local-checks", ""},
		{"docs/guide.md", "../README.md", ""},
		{"docs/guide.md", "/README.md#title", ""},
		{"docs/guide.md", "#guide", ""},
		{"docs/guide.md", "product/", ""},
		{"docs/guide.md", "https://example.com/missing.md", ""},
		{"docs/guide.md", "mailto:someone@example.com", ""},
		{"docs/guide.md", "../README.md#missing", `no heading or anchor "missing" in README.md`},
		{"docs/guide.md", "#missing", `no heading or anchor "missing" in this file`},
		{"docs/guide.md", "missing.md", "target docs/missing.md does not exist"},
		{"docs/guide.md", "../../outside.md", "resolves outside the repository"},
		{bundleReadme, "docs/product/QUICK.md", ""},
		{bundleReadme, "docs/guide.md", "which " + packageScript + " does not copy"},
		{bundleReadme, "QUICK.md", "target QUICK.md does not exist"},
	} {
		got := checkLink(root, tc.from, tc.target, script, anchorsFor)
		if tc.wantProblem == "" && got != "" {
			t.Errorf("%s -> %s: unexpected problem %q", tc.from, tc.target, got)
		}
		if tc.wantProblem != "" && !strings.Contains(got, tc.wantProblem) {
			t.Errorf("%s -> %s: problem %q, want it to contain %q", tc.from, tc.target, got, tc.wantProblem)
		}
	}
}

func TestMarkdownFilesSkipsOtherCheckoutsAndOutput(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{
		"README.md",
		"docs/guide.md",
		".github/PULL_REQUEST_TEMPLATE.md",
		".pool-main-baseline/CONTRIBUTING.md",
		".git/info.md",
		"nested/.git",
		"nested/README.md",
		"bin/notes.md",
		"dist/README.md",
		"node_modules/pkg/README.md",
		"docs/image.png",
	} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("# x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := markdownFiles(t, root)
	want := []string{".github/PULL_REQUEST_TEMPLATE.md", "README.md", "docs/guide.md"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("markdownFiles = %v, want %v", got, want)
	}
}
