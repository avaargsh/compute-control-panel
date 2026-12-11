package doctor

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

func TestDoctorDerivesMinimumGoFromModule(t *testing.T) {
	root := repoRoot(t)
	script := string(mustRead(t, filepath.Join(root, "scripts", "doctor.sh")))
	minimum := goDirective(t, filepath.Join(root, "go.mod"))
	if strings.Contains(script, minimum) {
		t.Fatalf("scripts/doctor.sh hardcodes go.mod version %s", minimum)
	}
	if !strings.Contains(script, "go.mod") {
		t.Fatal("scripts/doctor.sh does not read go.mod")
	}
	got := bashFunc(t, root, `doctor_go_mod_version "$1"`, filepath.Join(root, "go.mod"))
	if got != minimum {
		t.Fatalf("doctor_go_mod_version = %q, go.mod directive = %q", got, minimum)
	}
}

func TestDoctorDerivesCIGoPinFromWorkflow(t *testing.T) {
	root := repoRoot(t)
	script := string(mustRead(t, filepath.Join(root, "scripts", "doctor.sh")))
	workflow := filepath.Join(root, ".github", "workflows", "go.yml")
	pins := workflowGoPins(t, workflow)
	if len(pins) == 0 {
		t.Fatal(".github/workflows/go.yml has no go-version pin")
	}
	for _, pin := range pins {
		if strings.Contains(script, pin) {
			t.Fatalf("scripts/doctor.sh hardcodes CI Go pin %s", pin)
		}
	}
	if !strings.Contains(script, ".github/workflows/go.yml") || !strings.Contains(script, "go-version") {
		t.Fatal("scripts/doctor.sh does not read the go-version pin from .github/workflows/go.yml")
	}
	got := bashFunc(t, root, `doctor_workflow_go_pins "$1"`, workflow)
	if got != strings.Join(pins, "\n") {
		t.Fatalf("doctor_workflow_go_pins =\n%s\nworkflow pins =\n%s", got, strings.Join(pins, "\n"))
	}
}

func TestMakefileExposesDoctor(t *testing.T) {
	root := repoRoot(t)
	body := string(mustRead(t, filepath.Join(root, "Makefile")))
	if !regexp.MustCompile(`(?m)^\.PHONY:[^\n]*\bdoctor\b`).MatchString(body) {
		t.Fatal("Makefile .PHONY does not include doctor")
	}
	help, ok := helpBody(body)
	if !ok || !strings.Contains(help, "make doctor") {
		t.Fatal("make help text does not mention make doctor")
	}
	if !regexp.MustCompile(`(?m)^doctor:\n\t@bash scripts/doctor\.sh\s*$`).MatchString(body) {
		t.Fatal("doctor target must run @bash scripts/doctor.sh")
	}

	script := string(mustRead(t, filepath.Join(root, "scripts", "doctor.sh")))
	addr := demoAddress(t, body)
	if !strings.Contains(script, addr) {
		t.Fatalf("scripts/doctor.sh does not mention make demo address %s", addr)
	}
}

func TestOptionalToolsAreDocumented(t *testing.T) {
	root := repoRoot(t)
	script := string(mustRead(t, filepath.Join(root, "scripts", "doctor.sh")))
	names := optionalTools(t, script)
	if len(names) == 0 {
		t.Fatal("scripts/doctor.sh names no optional tools")
	}
	for _, name := range names {
		if !toolReferenced(t, root, name) {
			t.Fatalf("optional tool %q is not referenced in docs/, Makefile, or .github/workflows", name)
		}
	}
	if toolReferenced(t, root, "not-a-real-doctor-tool-xyz") {
		t.Fatal("reference search matched a tool name that is not in the repo")
	}
}

func TestDoctorHelp(t *testing.T) {
	root := repoRoot(t)
	cmd := exec.Command("bash", filepath.Join(root, "scripts", "doctor.sh"), "--help")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("make doctor --help equivalent: %v\n%s", err, out)
	}
	text := string(out)
	if !strings.Contains(text, "Usage:") || !strings.Contains(text, "make doctor") {
		t.Fatalf("help text missing usage:\n%s", text)
	}
	if strings.Contains(text, "\033") {
		t.Fatal("help text contains a color sequence")
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above tests/doctor")
		}
		dir = parent
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func goDirective(t *testing.T, path string) string {
	t.Helper()
	for _, line := range strings.Split(string(mustRead(t, path)), "\n") {
		line = strings.TrimSpace(strings.TrimRight(line, "\r"))
		if !strings.HasPrefix(line, "go ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			t.Fatalf("malformed go directive in %s", path)
		}
		return fields[1]
	}
	t.Fatalf("no go directive in %s", path)
	return ""
}

func workflowGoPins(t *testing.T, path string) []string {
	t.Helper()
	var pins []string
	for _, line := range strings.Split(string(mustRead(t, path)), "\n") {
		line = strings.TrimRight(line, "\r")
		const key = "go-version:"
		idx := strings.Index(line, key)
		if idx < 0 {
			continue
		}
		value := strings.TrimSpace(line[idx+len(key):])
		if hash := strings.Index(value, "#"); hash >= 0 {
			value = strings.TrimSpace(value[:hash])
		}
		value = strings.Trim(value, `"'`)
		value = strings.TrimSpace(value)
		if value == "" {
			t.Fatalf("empty go-version in %s", path)
		}
		pins = append(pins, value)
	}
	return pins
}

func helpBody(makefile string) (string, bool) {
	var b strings.Builder
	in := false
	for _, line := range strings.Split(makefile, "\n") {
		if !in {
			if line == "help:" {
				in = true
			}
			continue
		}
		if line == "" || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "#") {
			b.WriteString(line)
			b.WriteByte('\n')
			continue
		}
		break
	}
	if !in {
		return "", false
	}
	return b.String(), true
}

func demoAddress(t *testing.T, makefile string) string {
	t.Helper()
	re := regexp.MustCompile(`(?m)^demo:\n(?:.*\n)*?\tgo run \S+ -addr (\S+)\s*$`)
	m := re.FindStringSubmatch(makefile)
	if m == nil {
		t.Fatal("Makefile demo target has no -addr")
	}
	return m[1]
}

func optionalTools(t *testing.T, script string) []string {
	t.Helper()
	re := regexp.MustCompile(`(?m)^[ \t]*optional_tool[[:space:]]+([a-z0-9][a-z0-9.+_-]*)\b`)
	var names []string
	seen := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(script, -1) {
		name := m[1]
		if seen[name] {
			t.Fatalf("optional tool %s listed twice", name)
		}
		seen[name] = true
		names = append(names, name)
	}
	return names
}

func toolReferenced(t *testing.T, root, tool string) bool {
	t.Helper()
	re := regexp.MustCompile(`(?:^|[^A-Za-z0-9_])` + regexp.QuoteMeta(tool) + `(?:[^A-Za-z0-9_]|$)`)
	var files []string
	files = append(files, filepath.Join(root, "Makefile"))
	for _, rel := range []string{"docs", filepath.Join(".github", "workflows")} {
		err := filepath.WalkDir(filepath.Join(root, rel), func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				if err == nil && (d.Name() == ".pool-main-baseline" || d.Name() == "vendor" || d.Name() == "node_modules") {
					return filepath.SkipDir
				}
				return nil
			}
			switch filepath.Ext(path) {
			case ".md", ".yml", ".yaml":
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range files {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if re.Match(body) {
			return true
		}
	}
	return false
}

func bashFunc(t *testing.T, root, invocation string, arg string) string {
	t.Helper()
	script := "set -euo pipefail\nsource \"$DOCTOR_SCRIPT\"\n" + invocation + "\n"
	cmd := exec.Command("bash", "-c", script, "doctor-test", arg)
	cmd.Env = append(os.Environ(), "DOCTOR_SCRIPT="+filepath.Join(root, "scripts", "doctor.sh"))
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			t.Fatalf("bash %s: %v\n%s", invocation, err, exitErr.Stderr)
		}
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}
