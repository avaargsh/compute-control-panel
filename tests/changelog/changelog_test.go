package changelog

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestUnreleasedChangelog(t *testing.T) {
	text := string(readRepoFile(t, "../../CHANGELOG.md"))
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")

	var h2, h3 []string
	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "####"):
			t.Fatalf("unexpected heading %q", line)
		case strings.HasPrefix(line, "### "):
			h3 = append(h3, line)
		case strings.HasPrefix(line, "## "):
			h2 = append(h2, line)
		}
	}
	if len(h2) != 1 || h2[0] != "## [Unreleased]" {
		t.Fatalf("## headings = %#v, want exactly %[2]q", h2, "## [Unreleased]")
	}
	allowed := []string{"### Added", "### Changed", "### Security", "### Fixed", "### Documentation"}
	if strings.Join(h3, "\n") != strings.Join(allowed, "\n") {
		t.Fatalf("section headings = %#v, want %#v", h3, allowed)
	}

	prLink := regexp.MustCompile(`https://github\.com/avaargsh/compute-control-panel/pull/[1-9][0-9]*\b`)
	bullets := 0
	for i, line := range lines {
		if !strings.HasPrefix(line, "- ") {
			continue
		}
		bullets++
		if !prLink.MatchString(line) {
			t.Fatalf("line %d bullet missing a pull request link: %s", i+1, line)
		}
	}
	if bullets == 0 {
		t.Fatal("CHANGELOG.md has no entries")
	}

	unreleased := text[strings.Index(text, "## [Unreleased]"):]
	scope := strings.Join(strings.Fields(unreleased[:strings.Index(unreleased, "\n### ")]), " ")
	for _, phrase := range []string{
		"Scope and limitations",
		"pre-release",
		"does not implement a custom scheduler",
		"default listener does not mount workload, provider, host-session, or receipt handlers",
		"separately opt-in native batch service",
		"read-only",
		"not a production API",
		"does not claim physical GPU readiness",
		"can persist evidence; it does not release devices",
		"Release preflight is a read-only evidence check",
		"unmerged work is excluded",
	} {
		if !strings.Contains(scope, phrase) {
			t.Fatalf("scope note missing %q", phrase)
		}
	}

	readme := string(readRepoFile(t, "../../README.md"))
	if !strings.Contains(readme, "](CHANGELOG.md)") {
		t.Fatal("README.md does not link CHANGELOG.md")
	}
	docs := string(readRepoFile(t, "../../docs/README.md"))
	if !strings.Contains(docs, "](../CHANGELOG.md)") {
		t.Fatal("docs/README.md does not link the changelog")
	}
}

func readRepoFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
