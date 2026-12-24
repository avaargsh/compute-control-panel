package clidoc

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestCLIReferenceMatchesCommandHelp fails when a cmd/ main binary is missing
// from docs/operations/CLI-REFERENCE.md, or when a backtick flag in that
// binary's Flags section is not printed by -h or --help. It also fails when
// the help text prints a flag the Flags section does not name.
//
// The process is offline: the test builds with GOPROXY=off and runs each
// binary with an empty environment. Help and the opt-in refusals return
// before any network, cluster, or database use.
func TestCLIReferenceMatchesCommandHelp(t *testing.T) {
	root := moduleRoot(t)
	doc, err := os.ReadFile(filepath.Join(root, "docs", "operations", "CLI-REFERENCE.md"))
	if err != nil {
		t.Fatal(err)
	}
	sections := binarySections(string(doc))
	binaries := cmdBinaries(t, root)
	if len(binaries) == 0 {
		t.Fatal("no cmd binaries")
	}
	built := t.TempDir()
	for _, name := range binaries {
		section, ok := sections[name]
		if !ok {
			t.Errorf("cmd/%s is missing from docs/operations/CLI-REFERENCE.md", name)
			continue
		}
		flags, ok := subsection(section, "Flags")
		if !ok {
			t.Errorf("%s: docs/operations/CLI-REFERENCE.md has no ### Flags section", name)
			continue
		}
		want := backtickFlags(flags)
		got := helpFlags(t, root, built, name)
		if msg := setDiff(want, got); msg != "" {
			t.Errorf("%s:\n%s", name, msg)
		}
	}
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}

func cmdBinaries(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, "cmd"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		body, err := os.ReadFile(filepath.Join(root, "cmd", entry.Name(), "main.go"))
		if os.IsNotExist(err) && runtime.GOOS == "linux" {
			body, err = os.ReadFile(filepath.Join(root, "cmd", entry.Name(), "main_linux.go"))
		}
		if err != nil {
			continue
		}
		if bytes.Contains(body, []byte("package main")) && bytes.Contains(body, []byte("func main(")) {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	return names
}

func binarySections(doc string) map[string]string {
	heading := regexp.MustCompile(`(?m)^## ([a-z0-9-]+)\s*$`)
	matches := heading.FindAllStringSubmatchIndex(doc, -1)
	sections := map[string]string{}
	for i, match := range matches {
		name := doc[match[2]:match[3]]
		start := match[1]
		end := len(doc)
		if i+1 < len(matches) {
			end = matches[i+1][0]
		}
		sections[name] = doc[start:end]
	}
	return sections
}

func subsection(section, title string) (string, bool) {
	marker := "### " + title
	idx := strings.Index(section, marker)
	if idx < 0 {
		return "", false
	}
	rest := section[idx+len(marker):]
	if next := strings.Index(rest, "\n### "); next >= 0 {
		rest = rest[:next]
	}
	return rest, true
}

func backtickFlags(section string) map[string]struct{} {
	raw := regexp.MustCompile("`(-{1,2}[A-Za-z][A-Za-z0-9-]*)`")
	flags := map[string]struct{}{}
	for _, match := range raw.FindAllStringSubmatch(section, -1) {
		flags[match[1]] = struct{}{}
	}
	return flags
}

var helpFlag = regexp.MustCompile(`(?:^|[\s\[|])(-{1,2}[A-Za-z][A-Za-z0-9-]*)`)

func helpFlags(t *testing.T, root, built, name string) map[string]struct{} {
	t.Helper()
	bin := filepath.Join(built, name)
	buildCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	build := exec.CommandContext(buildCtx, "go", "build", "-mod=readonly", "-o", bin, "./cmd/"+name)
	build.Dir = root
	build.Env = append(os.Environ(), "GOPROXY=off", "GOTOOLCHAIN=local")
	var errBuf bytes.Buffer
	build.Stderr = &errBuf
	if err := build.Run(); err != nil {
		t.Fatalf("build %s: %v\n%s", name, err, errBuf.String())
	}
	combined := runHelp(t, bin, name, "-h") + "\n" + runHelp(t, bin, name, "--help")
	flags := map[string]struct{}{}
	for _, match := range helpFlag.FindAllStringSubmatch(combined, -1) {
		flags[match[1]] = struct{}{}
	}
	return flags
}

func runHelp(t *testing.T, bin, argv0 string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Args = append([]string{argv0}, args...)
	cmd.Env = []string{}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		t.Fatalf("%s %s timed out", argv0, strings.Join(args, " "))
	}
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("%s %s: %v", argv0, strings.Join(args, " "), err)
		}
		code = exit.ExitCode()
	}
	output := out.String()
	switch argv0 {
	case "kueue-provider-smoke":
		if code != 1 || !strings.Contains(output, "unknown kueue-provider-smoke command") {
			t.Fatalf("%s %s: expected unknown-command refusal, exit=%d output=%q", argv0, strings.Join(args, " "), code, output)
		}
	case "pd-jobset-provider-smoke":
		if code != 1 || !strings.Contains(output, "disposable JobSet cluster and namespace opt-in required") {
			t.Fatalf("%s %s: expected opt-in refusal, exit=%d output=%q", argv0, strings.Join(args, " "), code, output)
		}
	default:
		if code != 0 || !strings.Contains(output, "Usage") {
			t.Fatalf("%s %s: expected successful help, exit=%d output=%q", argv0, strings.Join(args, " "), code, output)
		}
	}
	return output
}

func setDiff(want, got map[string]struct{}) string {
	var missing, extra []string
	for flag := range want {
		if _, ok := got[flag]; !ok {
			missing = append(missing, flag)
		}
	}
	for flag := range got {
		if _, ok := want[flag]; !ok {
			extra = append(extra, flag)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	var msg strings.Builder
	if len(missing) > 0 {
		msg.WriteString("documented flags missing from -h/--help: ")
		msg.WriteString(strings.Join(missing, ", "))
		msg.WriteString("\n")
	}
	if len(extra) > 0 {
		msg.WriteString("help flags missing from Flags: ")
		msg.WriteString(strings.Join(extra, ", "))
		msg.WriteString("\n")
	}
	return msg.String()
}
