package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSaveGPUObservationScriptArguments(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("save-gpu-observation.sh requires Linux Bash and GNU coreutils")
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "save-gpu-observation.sh"))
	if err != nil {
		t.Fatal(err)
	}
	usage := "Usage: save-gpu-observation.sh {--observe-nvidia|--observe-node-nvidia|--observe-node-gpu} [--html|--host-evidence] OUTPUT\n" +
		"       save-gpu-observation.sh MODE --series COUNT DELAY_SECONDS PRIVATE_REPORT_ROOT\n"
	fail := func(reason string) string {
		return "GPU report save failed: " + reason + "\n"
	}

	private := t.TempDir()
	if err := os.Chmod(private, 0o700); err != nil {
		t.Fatal(err)
	}
	shared := t.TempDir()
	if err := os.Chmod(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(private, "existing.json")
	const kept = "keep prior report\n"
	if err := os.WriteFile(existing, []byte(kept), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(private, "link.json")
	if err := os.Symlink(existing, link); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(private, "missing")

	for _, tc := range []struct {
		name   string
		args   []string
		code   int
		stderr string
	}{
		{name: "no arguments", code: 2, stderr: usage},
		{name: "mode only", args: []string{"--observe-nvidia"}, code: 2, stderr: usage},
		{name: "html without output", args: []string{"--observe-nvidia", "--html"}, code: 2, stderr: usage},
		{name: "host evidence without output", args: []string{"--observe-nvidia", "--host-evidence"}, code: 2, stderr: usage},
		{name: "unknown flag without output", args: []string{"--observe-nvidia", "--unknown"}, code: 2, stderr: usage},
		{name: "html used as filename", args: []string{"--observe-nvidia", "--html", "--html"}, code: 2, stderr: usage},
		{name: "host evidence used as filename", args: []string{"--observe-nvidia", "--host-evidence", "--host-evidence"}, code: 2, stderr: usage},
		{name: "unknown flag with output", args: []string{"--observe-nvidia", "--unknown", filepath.Join(private, "out.json")}, code: 2, stderr: usage},
		{name: "html before mode", args: []string{"--html", "--observe-nvidia", filepath.Join(private, "out.json")}, code: 2, stderr: usage},
		{name: "host evidence on node mode", args: []string{"--observe-node-nvidia", "--host-evidence", filepath.Join(private, "out.json")}, code: 2, stderr: usage},
		{name: "empty output", args: []string{"--observe-nvidia", ""}, code: 2, stderr: usage},
		{name: "dot output", args: []string{"--observe-nvidia", private + "/."}, code: 2, stderr: usage},
		{name: "dotdot output", args: []string{"--observe-node-gpu", private + "/.."}, code: 2, stderr: usage},
		{name: "trailing slash", args: []string{"--observe-node-nvidia", private + "/"}, code: 2, stderr: usage},
		{name: "series missing count", args: []string{"--observe-nvidia", "--series"}, code: 2, stderr: usage},
		{name: "series count out of range", args: []string{"--observe-node-gpu", "--series", "121", "1", private}, code: 2, stderr: usage},
		{
			name: "html with missing directory",
			args: []string{"--observe-nvidia", "--html", filepath.Join(missing, "out.html")},
			code: 1, stderr: fail("output directory unavailable"),
		},
		{
			name: "host evidence with missing directory",
			args: []string{"--observe-nvidia", "--host-evidence", filepath.Join(missing, "out.json")},
			code: 1, stderr: fail("output directory unavailable"),
		},
		{
			name: "node gpu missing directory",
			args: []string{"--observe-node-gpu", filepath.Join(missing, "scoped.json")},
			code: 1, stderr: fail("output directory unavailable"),
		},
		{
			name: "series missing directory",
			args: []string{"--observe-nvidia", "--series", "2", "30", missing},
			code: 1, stderr: fail("output directory unavailable"),
		},
		{
			name: "shared directory",
			args: []string{"--observe-nvidia", filepath.Join(shared, "out.json")},
			code: 1, stderr: fail("output directory must not grant group or other access"),
		},
		{
			name: "existing file",
			args: []string{"--observe-nvidia", existing},
			code: 1, stderr: fail("output already exists; use a new filename"),
		},
		{
			name: "existing symlink",
			args: []string{"--observe-node-nvidia", "--html", link},
			code: 1, stderr: fail("output already exists; use a new filename"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, code := runSaveScript(t, script, tc.args)
			if code != tc.code || stdout != "" || stderr != tc.stderr {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
		})
	}

	body, err := os.ReadFile(existing)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != kept {
		t.Fatalf("existing report changed: %q", body)
	}
	if target, err := os.Readlink(link); err != nil || target != existing {
		t.Fatalf("symlink = %q, %v", target, err)
	}
	matches, err := filepath.Glob(filepath.Join(private, ".ccp-observation.*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("argument rejection left temporary reports: %v", matches)
	}
	seriesRuns, err := filepath.Glob(filepath.Join(private, "series.*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(seriesRuns) != 0 {
		t.Fatalf("series rejection left a run directory: %v", seriesRuns)
	}
	if _, err := os.Stat(filepath.Join(shared, "out.json")); !os.IsNotExist(err) {
		t.Fatalf("shared directory received a report: %v", err)
	}
}

func runSaveScript(t *testing.T, script string, args []string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Dir = t.TempDir()
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	if err == nil {
		return out.String(), errb.String(), 0
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("run: %v stdout=%q stderr=%q", err, out.String(), errb.String())
	}
	return out.String(), errb.String(), exit.ExitCode()
}
