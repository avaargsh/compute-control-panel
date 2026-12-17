package troubleshooting

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// Symptom text blocks in docs/operations/TROUBLESHOOTING.md are the pinned
// error strings. Each non-empty line in a ```text fence under a heading
// whose title is Symptom must appear verbatim in a Go, shell, or Python
// file under cmd/, internal/, or scripts/.
//
// Command-line flags for the cmd binaries are the -name/--name tokens that
// follow go run ./cmd/<bin>, ./cmd/<bin>, bin/<bin>, or a docker run of
// ccp-demo:local on the same logical line (backslash continuations are
// joined). The flag name must appear in that command's Go source as
// "name", "-name", or "--name".

func TestTroubleshootingSymptomsStayInSource(t *testing.T) {
	root := repoRoot(t)
	doc := readRepoFile(t, root, filepath.Join("docs", "operations", "TROUBLESHOOTING.md"))
	if !strings.Contains(doc, "pre-release") || !strings.Contains(doc, "physical GPU readiness") {
		t.Fatal("guide must state that the project is pre-release and does not establish physical GPU readiness")
	}
	symptoms := symptomLines(t, doc)
	if len(symptoms) == 0 {
		t.Fatal("no Symptom text blocks found; the marker convention was not recognized")
	}
	sources := sourceTexts(t, root)
	for _, symptom := range symptoms {
		if !containsAny(sources, symptom) {
			t.Errorf("symptom %q not found under cmd/, internal/, or scripts/", symptom)
		}
	}
	t.Logf("pinned symptom lines: %d; troubleshooting entries: %d", len(symptoms), entryCount(doc))
}

func TestTroubleshootingCommandFlagsExist(t *testing.T) {
	root := repoRoot(t)
	doc := readRepoFile(t, root, filepath.Join("docs", "operations", "TROUBLESHOOTING.md"))
	flags := commandFlags(doc)
	if len(flags) == 0 {
		t.Fatal("no cmd binary flags found; flag marker convention was not recognized")
	}
	for _, flag := range flags {
		if !flagDefined(t, root, flag.bin, flag.name) {
			t.Errorf("cmd/%s has no flag %q", flag.bin, flag.name)
		}
	}
	t.Logf("checked %d cmd flags", len(flags))
}

func symptomLines(t *testing.T, doc string) []string {
	t.Helper()
	lines := strings.Split(strings.ReplaceAll(doc, "\r\n", "\n"), "\n")
	var out []string
	inSymptom := false
	symptomLevel := 0
	inFence := false
	fenceIsText := false
	for i, line := range lines {
		if !inFence && strings.HasPrefix(line, "#") {
			level, title, ok := heading(line)
			if ok && inSymptom && level <= symptomLevel {
				inSymptom = false
			}
			if ok && title == "Symptom" {
				inSymptom = true
				symptomLevel = level
			}
			continue
		}
		if inSymptom && strings.HasPrefix(line, "```") {
			if !inFence {
				inFence = true
				fenceIsText = strings.TrimSpace(strings.TrimPrefix(line, "```")) == "text"
				continue
			}
			inFence = false
			fenceIsText = false
			continue
		}
		if inSymptom && inFence && fenceIsText {
			symptom := strings.TrimSpace(line)
			if symptom != "" {
				out = append(out, symptom)
			}
		}
		if inFence && i == len(lines)-1 {
			t.Fatal("unclosed code fence in troubleshooting guide")
		}
	}
	if inFence {
		t.Fatal("unclosed code fence in troubleshooting guide")
	}
	return out
}

func heading(line string) (level int, title string, ok bool) {
	if !strings.HasPrefix(line, "#") {
		return 0, "", false
	}
	rest := line
	for strings.HasPrefix(rest, "#") {
		level++
		rest = rest[1:]
	}
	if level == 0 || !strings.HasPrefix(rest, " ") {
		return 0, "", false
	}
	return level, strings.TrimSpace(rest), true
}

func entryCount(doc string) int {
	n := 0
	for _, line := range strings.Split(doc, "\n") {
		if strings.HasPrefix(line, "### ") {
			n++
		}
	}
	return n
}

func sourceTexts(t *testing.T, root string) []string {
	t.Helper()
	var texts []string
	for _, dir := range []string{"cmd", "internal", "scripts"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			switch filepath.Ext(path) {
			case ".go", ".sh", ".py":
			default:
				return nil
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			texts = append(texts, string(body))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(texts) == 0 {
		t.Fatal("no Go, shell, or Python sources found")
	}
	return texts
}

func containsAny(sources []string, needle string) bool {
	for _, source := range sources {
		if strings.Contains(source, needle) {
			return true
		}
	}
	return false
}

type cmdFlag struct {
	bin  string
	name string
}

var cmdInvocation = regexp.MustCompile(
	`(?:go run \./cmd/|\./cmd/|(?:^|[\s"'` + "`" + `$/])bin/)(` +
		`ccp-demo|ccp-console|compute-control-panel|migrate|kueue-observe)\b`,
)

var flagToken = regexp.MustCompile(`^--?([A-Za-z][A-Za-z0-9-]*)(?:(=.*))?$`)

func commandFlags(doc string) []cmdFlag {
	seen := map[cmdFlag]struct{}{}
	var out []cmdFlag
	add := func(bin, rest string) {
		for _, token := range strings.Fields(rest) {
			token = strings.Trim(token, `"'`)
			match := flagToken.FindStringSubmatch(token)
			if match == nil {
				continue
			}
			flag := cmdFlag{bin: bin, name: match[1]}
			if _, ok := seen[flag]; ok {
				continue
			}
			seen[flag] = struct{}{}
			out = append(out, flag)
		}
	}
	for _, line := range logicalLines(doc) {
		matches := cmdInvocation.FindAllStringSubmatchIndex(line, -1)
		if len(matches) > 0 {
			last := matches[len(matches)-1]
			add(line[last[2]:last[3]], line[last[1]:])
		}
		const image = "ccp-demo:local"
		if strings.Contains(line, "docker run") {
			if i := strings.LastIndex(line, image); i >= 0 {
				add("ccp-demo", line[i+len(image):])
			}
		}
	}
	return out
}

func logicalLines(doc string) []string {
	var out []string
	var b strings.Builder
	for _, line := range strings.Split(strings.ReplaceAll(doc, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimRight(line, " \t")
		if strings.HasSuffix(trimmed, "\\") {
			b.WriteString(strings.TrimSuffix(trimmed, "\\"))
			b.WriteByte(' ')
			continue
		}
		b.WriteString(line)
		out = append(out, b.String())
		b.Reset()
	}
	if b.Len() > 0 {
		out = append(out, b.String())
	}
	return out
}

func flagDefined(t *testing.T, root, bin, name string) bool {
	t.Helper()
	dir := filepath.Join(root, "cmd", bin)
	found := false
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := string(body)
		if strings.Contains(text, `"`+name+`"`) ||
			strings.Contains(text, `"-`+name+`"`) ||
			strings.Contains(text, `"--`+name+`"`) {
			found = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test file")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatal(err)
	}
	return root
}

func readRepoFile(t *testing.T, root, rel string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}
