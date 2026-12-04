package main

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// TestLiveConsoleQuickstartDoesNotDrift fails when the Live Console
// quickstart names a ccp-console flag, Make target, or repository path that
// is not in this tree. It does not start the Console or a cluster.
func TestLiveConsoleQuickstartDoesNotDrift(t *testing.T) {
	root := repoRoot(t)
	doc := readRepoFile(t, root, "docs/product/LIVE-CONSOLE-LOCAL-QUICKSTART.md")
	makefile := readRepoFile(t, root, "Makefile")
	mainSrc := readRepoFile(t, root, "cmd/ccp-console/main.go")
	bundle := readRepoFile(t, root, "docs/operations/CANDIDATE-BUNDLE.md")
	packager := readRepoFile(t, root, "scripts/package-candidate.sh")

	defined := definedConsoleFlags(t, filepath.Join(root, "cmd", "ccp-console"))
	if _, ok := defined["version"]; !ok {
		t.Fatal("ccp-console no longer defines the version flag")
	}
	referenced := documentedConsoleFlags(t, doc)
	if len(referenced) == 0 {
		t.Fatal("quickstart no longer references any ccp-console flags")
	}
	for _, name := range []string{
		"addr", "tls-cert", "tls-key", "admin-user", "admin-bcrypt-file",
		"tenant", "project", "cluster", "kube-api", "kube-ca", "kube-token-file",
		"gpu-resources", "check-config", "check-node-source", "ui-enable", "version",
		"gpu-reference-enable", "gpu-reference-node", "gpu-reference-node-uid",
		"gpu-reference-namespace", "gpu-reference-resource", "gpu-reference-token-file",
		"gpu-reference-socket",
	} {
		if _, ok := referenced[name]; !ok {
			t.Fatalf("quickstart no longer references -%s", name)
		}
	}
	for name := range referenced {
		if _, ok := defined[name]; !ok {
			t.Fatalf("quickstart references ccp-console flag -%s, which is not defined", name)
		}
	}

	targets := makeTargetsIn(doc)
	if len(targets) == 0 || !contains(targets, "build") {
		t.Fatalf("quickstart make targets = %v, want build", targets)
	}
	for _, target := range targets {
		if !phonyTarget(makefile, target) {
			t.Fatalf("quickstart names make %s, which is not a .PHONY target", target)
		}
		if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(target) + `:`).MatchString(makefile) {
			t.Fatalf("quickstart names make %s, which has no Makefile recipe", target)
		}
	}

	for _, rel := range repoPathsIn(doc) {
		if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
			t.Fatalf("quickstart path %s: %v", rel, err)
		}
	}
	docDir := filepath.Join(root, "docs", "product")
	for _, link := range markdownLinks(doc) {
		if strings.HasPrefix(link, "http://") || strings.HasPrefix(link, "https://") || strings.HasPrefix(link, "#") {
			continue
		}
		rel := filepath.Clean(filepath.Join(docDir, link))
		if _, err := os.Stat(rel); err != nil {
			t.Fatalf("quickstart link %s: %v", link, err)
		}
	}

	for _, phrase := range []string{
		"cmd/ccp-console",
		"single-administrator",
		"127.0.0.1",
		"UNKNOWN",
		"cannot allocate or release devices",
		"approved for internet/LAN exposure or production use",
		"physical_gpu_verified=false",
		"curl -k",
		"console local configuration valid (no listener or Kubernetes request)",
		"console Node source read verified (no listener)",
		"console HTTPS listener bound",
		"console does not accept positional arguments",
		"console -check-config and -check-node-source are mutually exclusive",
		"GOTOOLCHAIN=local",
		"sha256sum -c SHA256SUMS",
		"docs/operations/CANDIDATE-BUNDLE.md",
	} {
		if !strings.Contains(doc, phrase) {
			t.Fatalf("quickstart is missing %q", phrase)
		}
	}
	for _, stale := range []string{
		"not a main-branch release",
		"integrated candidate checkout",
	} {
		if strings.Contains(doc, stale) {
			t.Fatalf("quickstart still says %q", stale)
		}
	}
	for _, phrase := range []string{
		"console local configuration valid (no listener or Kubernetes request)",
		"console Node source read verified (no listener)",
		"console HTTPS listener bound",
		"console does not accept positional arguments",
		"console -check-config and -check-node-source are mutually exclusive",
		"physical_gpu_verified",
	} {
		if !strings.Contains(mainSrc, phrase) {
			t.Fatalf("cmd/ccp-console/main.go no longer contains quickstart phrase %q", phrase)
		}
	}
	if !strings.Contains(bundle, "sha256sum -c SHA256SUMS") {
		t.Fatal("candidate bundle guide no longer documents sha256sum -c SHA256SUMS")
	}
	if !strings.Contains(packager, `docs/operations/CANDIDATE-BUNDLE.md "$payload/README.md"`) {
		t.Fatal("candidate packager no longer installs the bundle guide as README.md")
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

func definedConsoleFlags(t *testing.T, dir string) map[string]struct{} {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	decl := regexp.MustCompile(`(?:flag\.(?:String|Bool)|(?:String|Bool)Var)\((?:[^,\n]+,\s*)?"([^"]+)"`)
	out := map[string]struct{}{}
	found := false
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range decl.FindAllSubmatch(data, -1) {
			out[string(match[1])] = struct{}{}
			found = true
		}
	}
	if !found {
		t.Fatal("no ccp-console flags found in cmd/ccp-console")
	}
	return out
}

func documentedConsoleFlags(t *testing.T, doc string) map[string]struct{} {
	t.Helper()
	out := map[string]struct{}{}
	add := func(token string) {
		name := strings.TrimLeft(token, "-")
		if name == "" || name == token {
			t.Fatalf("quickstart flag token %q is not a flag", token)
		}
		out[name] = struct{}{}
	}
	// The binary must be the command, not an install(1) source path.
	invoke := regexp.MustCompile(`^(?:"\$[A-Za-z_][A-Za-z0-9_]*/bin/ccp-console"|\$[A-Za-z_][A-Za-z0-9_]*/bin/ccp-console|bin/ccp-console)(?:\s|$)`)
	flagTok := regexp.MustCompile(`(?:^|[\s])(-{1,2}[A-Za-z][A-Za-z0-9-]*)`)
	for _, block := range regexp.MustCompile("(?s)```bash\n(.*?)\n```").FindAllStringSubmatch(doc, -1) {
		body := block[1]
		var group []string
		flush := func() {
			if len(group) == 0 {
				return
			}
			if invoke.MatchString(strings.TrimSpace(group[0])) {
				for _, match := range flagTok.FindAllStringSubmatch(strings.Join(group, "\n"), -1) {
					add(match[1])
				}
			}
			group = nil
		}
		for _, line := range strings.Split(body, "\n") {
			group = append(group, line)
			if !strings.HasSuffix(strings.TrimRight(line, " \t"), `\`) {
				flush()
			}
		}
		flush()
		if flagOnlyBlock(body) {
			for _, match := range flagTok.FindAllStringSubmatch(body, -1) {
				add(match[1])
			}
		}
	}
	for _, match := range regexp.MustCompile("`(-{1,2}[A-Za-z0-9]+(?:-[A-Za-z0-9]+)+)`").FindAllStringSubmatch(doc, -1) {
		add(match[1])
	}
	return out
}

func flagOnlyBlock(body string) bool {
	saw := false
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.HasPrefix(line, "-") {
			return false
		}
		saw = true
	}
	return saw
}

func makeTargetsIn(text string) []string {
	var targets []string
	seen := map[string]struct{}{}
	// Command form only. Prose such as "to make a check" is not a target.
	for _, match := range regexp.MustCompile("(?m)(?:^|`)make\\s+([A-Za-z0-9_-]+)\\b").FindAllStringSubmatch(text, -1) {
		if _, ok := seen[match[1]]; ok {
			continue
		}
		seen[match[1]] = struct{}{}
		targets = append(targets, match[1])
	}
	return targets
}

func phonyTarget(makefile, target string) bool {
	match := regexp.MustCompile(`(?m)^\.PHONY:\s*(.+)$`).FindStringSubmatch(makefile)
	if match == nil {
		return false
	}
	for _, name := range strings.Fields(match[1]) {
		if name == target {
			return true
		}
	}
	return false
}

func repoPathsIn(doc string) []string {
	var paths []string
	seen := map[string]struct{}{}
	for _, match := range regexp.MustCompile(`(?:\./)?(?:cmd|internal|docs|scripts)/[A-Za-z0-9_./-]+`).FindAllString(doc, -1) {
		rel := strings.TrimPrefix(strings.TrimRight(match, "."), "./")
		if _, ok := seen[rel]; ok {
			continue
		}
		seen[rel] = struct{}{}
		paths = append(paths, rel)
	}
	return paths
}

func markdownLinks(doc string) []string {
	var links []string
	for _, match := range regexp.MustCompile(`\]\(([^)\s]+)\)`).FindAllStringSubmatch(doc, -1) {
		links = append(links, match[1])
	}
	return links
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
