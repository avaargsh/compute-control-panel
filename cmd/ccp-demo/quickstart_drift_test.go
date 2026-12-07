package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/buildinfo"
)

// TestDocumentedQuickstartDoesNotDrift locks the local install commands,
// Make targets, and file paths quoted by the README, the Demo quickstart,
// and CONTRIBUTING. It does not start the Demo, PostgreSQL, or a cluster.
func TestDocumentedQuickstartDoesNotDrift(t *testing.T) {
	root := repoRoot(t)
	readme := readRepoFile(t, root, "README.md")
	quickstart := readRepoFile(t, root, "docs/product/DEMO-CONSOLE-QUICKSTART.md")
	contributing := readRepoFile(t, root, "CONTRIBUTING.md")
	makefile := readRepoFile(t, root, "Makefile")
	gitignore := readRepoFile(t, root, ".gitignore")

	phony := phonyTargets(t, makefile)
	for _, target := range []string{"help", "build", "build-candidate", "package", "lint", "test", "demo", "clean"} {
		if _, ok := phony[target]; !ok {
			t.Fatalf("Makefile is missing .PHONY target %q", target)
		}
	}
	for _, target := range makeTargetsIn(section(t, readme, "## Local checks\n", "## Interview highlights\n")) {
		if _, ok := phony[target]; !ok {
			t.Fatalf("README local checks name make %s, which is not a Makefile target", target)
		}
	}
	demoSection := section(t, quickstart, "## Try the first three screens\n", "## User-visible scope\n")
	for _, target := range makeTargetsIn(demoSection) {
		if _, ok := phony[target]; !ok {
			t.Fatalf("Demo quickstart names make %s, which is not a Makefile target", target)
		}
	}

	const demoCmd = "go run ./cmd/ccp-demo -addr 127.0.0.1:8081"
	if !strings.Contains(makefile, demoCmd) || !strings.Contains(readme, demoCmd) || !strings.Contains(quickstart, demoCmd) {
		t.Fatalf("documented demo command %q is missing from Makefile, README, or the quickstart", demoCmd)
	}
	if !strings.Contains(demoSection, "GOTOOLCHAIN=local go test ./internal/demoinventory ./cmd/ccp-demo") {
		t.Fatal("quickstart no longer documents the local go test command")
	}
	for _, dir := range []string{
		"internal/demoinventory",
		"cmd/ccp-demo",
		"cmd/ccp-console",
		"cmd/compute-control-panel",
		"cmd/migrate",
		"cmd/kueue-observe",
		"cmd/ccp-pd-cleanup",
	} {
		info, err := os.Stat(filepath.Join(root, dir))
		if err != nil || !info.IsDir() {
			t.Fatalf("documented command path %s is not a directory: %v", dir, err)
		}
	}

	binaries := buildBinaries(t, root, "build")
	wantBins := []string{"ccp-demo", "ccp-console", "compute-control-panel", "migrate", "kueue-observe", "ccp-pd-cleanup"}
	if strings.Join(binaries, " ") != strings.Join(wantBins, " ") {
		t.Fatalf("make build binaries = %v, want %v", binaries, wantBins)
	}
	candidateBins := buildBinaries(t, root, "build-candidate")
	if want := wantBins[:len(wantBins)-1]; strings.Join(candidateBins, " ") != strings.Join(want, " ") {
		t.Fatalf("make build-candidate binaries = %v, want %v", candidateBins, want)
	}
	if !strings.Contains(readme, "bin/"+strings.Join(wantBins, ", bin/")) {
		t.Fatalf("README build line does not list %s", wantBins)
	}
	if !strings.Contains(readme, "GOBIN=\"$(pwd)/bin\" GOTOOLCHAIN=local go install ./cmd/"+strings.Join(wantBins, " ./cmd/")) {
		t.Fatal("README go install line does not match the source-built commands")
	}

	helpDoc := fencedBlock(t, contributing, "`make help` prints:", "text")
	// Exercise nested Make even when the test is invoked directly with go test.
	t.Setenv("MAKELEVEL", "1")
	helpOut := makeHelp(t, root)
	if helpDoc != helpOut {
		t.Fatalf("CONTRIBUTING make help text drifted\ndocumented:\n%s\nmake help:\n%s", helpDoc, helpOut)
	}

	line := documentedDemoRecipeLine(t, contributing)
	recipe := strings.Split(makefile, "\n")
	if line < 1 || line > len(recipe) || !strings.Contains(recipe[line-1], demoCmd) {
		got := ""
		if line >= 1 && line <= len(recipe) {
			got = recipe[line-1]
		}
		t.Fatalf("CONTRIBUTING points at Makefile:%d for demo; that line is %q", line, got)
	}

	if strings.Contains(contributing, "node --check cmd/ccp-demo/assets/app.js") {
		t.Fatal("CONTRIBUTING still checks the removed cmd/ccp-demo/assets path")
	}
	for _, cmd := range []string{
		"node --check internal/consoleui/assets/app.js",
		"node --test cmd/ccp-demo/app_test.cjs",
	} {
		if !strings.Contains(contributing, cmd) {
			t.Fatalf("CONTRIBUTING is missing %q", cmd)
		}
	}
	for _, path := range []string{
		"internal/consoleui/assets/app.js",
		"internal/consoleui/assets/index.html",
		"cmd/ccp-demo/app_test.cjs",
		"cmd/ccp-demo/main.go",
	} {
		if _, err := os.Stat(filepath.Join(root, path)); err != nil {
			t.Fatalf("documented path %s: %v", path, err)
		}
	}
	mustContain(t, root, "internal/consoleui/assets/index.html", "模拟数据 · 非真实 GPU 监控")
	mustContain(t, root, "internal/consoleui/assets/app.js", `readObservationSnapshot("demo")`)
	mustContain(t, root, "cmd/ccp-demo/main.go", `host != "127.0.0.1"`)
	mustContain(t, root, "cmd/ccp-demo/main.go", "No production credentials")
	for _, phrase := range []string{
		"internal/consoleui/assets/index.html",
		"internal/consoleui/assets/app.js",
		`readObservationSnapshot("demo")`,
		`host != "127.0.0.1"`,
		"No production credentials",
	} {
		if !strings.Contains(contributing, phrase) {
			t.Fatalf("CONTRIBUTING static-check note is missing %q", phrase)
		}
	}

	if strings.Contains(contributing, "has no `LICENSE` file") {
		t.Fatal("CONTRIBUTING still says the repository has no LICENSE file")
	}
	if !strings.Contains(contributing, "Apache License, Version 2.0") {
		t.Fatal("CONTRIBUTING does not name the Apache License, Version 2.0")
	}
	for _, name := range []string{"LICENSE", "NOTICE"} {
		info, err := os.Stat(filepath.Join(root, name))
		if err != nil || info.Size() == 0 || info.IsDir() {
			t.Fatalf("documented %s is missing or empty: %v", name, err)
		}
	}
	if !strings.Contains(gitignore, "/bin/") || !strings.Contains(gitignore, "/dist/") {
		t.Fatalf(".gitignore = %q, want /bin/ and /dist/", gitignore)
	}
	if !strings.Contains(contributing, "`/bin/` and `/dist/`") {
		t.Fatal("CONTRIBUTING does not record both gitignore output directories")
	}

	const versionShape = "`<binary> <version> (commit <sha>[, dirty], built <date>)`"
	if !strings.Contains(readme, versionShape) {
		t.Fatalf("README no longer quotes the version line %s", versionShape)
	}
	clean := buildinfo.Format("compute-control-panel", buildinfo.Info{Version: "v", Commit: "abc", Date: "2026-01-02T03:04:05Z"})
	if clean != "compute-control-panel v (commit abc, built 2026-01-02T03:04:05Z)" {
		t.Fatalf("version format drifted: %s", clean)
	}
	dirty := buildinfo.Format("compute-control-panel", buildinfo.Info{Version: "v", Commit: "abc", Date: "2026-01-02T03:04:05Z", Dirty: true})
	if dirty != "compute-control-panel v (commit abc, dirty, built 2026-01-02T03:04:05Z)" {
		t.Fatalf("dirty version format drifted: %s", dirty)
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime caller unavailable")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "../.."))
}

func readRepoFile(t *testing.T, root, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func section(t *testing.T, doc, start, end string) string {
	t.Helper()
	i := strings.Index(doc, start)
	if i < 0 {
		t.Fatalf("missing section %q", start)
	}
	rest := doc[i+len(start):]
	j := strings.Index(rest, end)
	if j < 0 {
		t.Fatalf("missing section end %q", end)
	}
	return rest[:j]
}

func fencedBlock(t *testing.T, doc, marker, lang string) string {
	t.Helper()
	i := strings.Index(doc, marker)
	if i < 0 {
		t.Fatalf("missing marker %q", marker)
	}
	rest := doc[i+len(marker):]
	open := "```" + lang + "\n"
	j := strings.Index(rest, open)
	if j < 0 {
		t.Fatalf("missing %s fence after %q", lang, marker)
	}
	rest = rest[j+len(open):]
	k := strings.Index(rest, "\n```")
	if k < 0 {
		t.Fatalf("unclosed fence after %q", marker)
	}
	return rest[:k+1]
}

func phonyTargets(t *testing.T, makefile string) map[string]struct{} {
	t.Helper()
	m := regexp.MustCompile(`(?m)^\.PHONY:\s*(.+)$`).FindStringSubmatch(makefile)
	if m == nil {
		t.Fatal("Makefile has no .PHONY line")
	}
	out := map[string]struct{}{}
	for _, target := range strings.Fields(m[1]) {
		out[target] = struct{}{}
	}
	return out
}

func makeTargetsIn(text string) []string {
	var targets []string
	seen := map[string]struct{}{}
	for _, m := range regexp.MustCompile(`(?m)^make\s+([A-Za-z0-9_-]+)\b`).FindAllStringSubmatch(text, -1) {
		if _, ok := seen[m[1]]; ok {
			continue
		}
		seen[m[1]] = struct{}{}
		targets = append(targets, m[1])
	}
	return targets
}

func buildBinaries(t *testing.T, root, target string) []string {
	t.Helper()
	cmd := exec.Command("make", "--no-print-directory", "-n", target)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("make -n %s: %v: %s", target, err, out)
	}
	m := regexp.MustCompile(`for binary in ([^;]+); do`).FindStringSubmatch(string(out))
	if m == nil {
		t.Fatalf("Makefile %s build loop is missing", target)
	}
	return strings.Fields(m[1])
}

func documentedDemoRecipeLine(t *testing.T, contributing string) int {
	t.Helper()
	m := regexp.MustCompile(`\[Makefile:(\d+): demo\] Error 1`).FindStringSubmatch(contributing)
	if m == nil {
		t.Fatal("CONTRIBUTING does not record the make demo interrupt line")
	}
	line, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatal(err)
	}
	return line
}

func makeHelp(t *testing.T, root string) string {
	t.Helper()
	cmd := exec.Command("make", "--no-print-directory", "help")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("make help: %v", err)
	}
	return string(out)
}

func mustContain(t *testing.T, root, name, phrase string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), phrase) {
		t.Fatalf("%s is missing %q", name, phrase)
	}
}
