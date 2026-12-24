package doctor

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type doctorReport struct {
	SchemaVersion        string        `json:"schema_version"`
	Project              string        `json:"project"`
	Target               string        `json:"target"`
	Overall              string        `json:"overall"`
	BusinessVerification string        `json:"business_verification"`
	Checks               []doctorCheck `json:"checks"`
}

type doctorCheck struct {
	ID          string `json:"id"`
	Status      string `json:"status"`
	Code        string `json:"code"`
	Required    bool   `json:"required"`
	Remediation *struct {
		ID        string `json:"id"`
		AutoApply bool   `json:"auto_apply"`
		Scope     string `json:"scope"`
	} `json:"remediation"`
}

func decodeReport(t *testing.T, raw []byte) doctorReport {
	t.Helper()
	var report doctorReport
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("not exactly one valid JSON report: %v: %s", err, raw)
	}
	if report.SchemaVersion != "1.0" || report.Project != "ccp" ||
		report.Target != "source-demo-default-port" || report.BusinessVerification != "not_run" {
		t.Fatalf("unexpected report: %+v", report)
	}
	seen := map[string]bool{}
	for _, c := range report.Checks {
		if c.ID == "" || c.Code == "" || seen[c.ID] {
			t.Fatalf("invalid or duplicate check: %+v", c)
		}
		seen[c.ID] = true
		if c.Remediation != nil && (c.ID != "listen_port" || c.Code != "PORT_IN_USE" ||
			c.Remediation.ID != "select-free-loopback-port" || !c.Remediation.AutoApply ||
			c.Remediation.Scope != "current_demo_instance") {
			t.Fatalf("unexpected remediation: %+v", c)
		}
	}
	return report
}

func requireCheck(t *testing.T, r doctorReport, id, code, status string, required bool) doctorCheck {
	t.Helper()
	for _, c := range r.Checks {
		if c.ID == id {
			if c.Code != code || c.Status != status || c.Required != required {
				t.Fatalf("%s check = %+v", id, c)
			}
			return c
		}
	}
	t.Fatalf("missing check %s", id)
	return doctorCheck{}
}

func TestDoctorJSONContract(t *testing.T) {
	root := repoRoot(t)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, goVersion, port, overall, goCode, goStatus, portCode, portStatus string
		exit                                                                   int
	}{
		{"free", "go1.99.0", "free", "pass", "GO_OK", "pass", "PORT_FREE", "pass", 0},
		{"occupied", "go1.99.0", "open", "blocked", "GO_OK", "pass", "PORT_IN_USE", "fail", 1},
		{"unknown-port", "go1.99.0", "unknown", "unknown", "GO_OK", "pass", "PORT_UNKNOWN", "unknown", 1},
		{"old-go", "go1.0.0", "free", "blocked", "GO_VERSION_TOO_OLD", "fail", "PORT_FREE", "pass", 1},
		{"unknown-go", "invalid", "free", "blocked", "GO_VERSION_UNKNOWN", "fail", "PORT_FREE", "pass", 1},
		{"missing-go", "", "free", "blocked", "GO_NOT_FOUND", "fail", "PORT_FREE", "pass", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.goVersion != "" {
				if err := os.WriteFile(filepath.Join(dir, "go"), []byte("#!/bin/bash\nprintf '%s\\n' 'go version "+tc.goVersion+" linux/amd64'\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			// Even unexpected tool output must not become executable remediation or JSON text.
			if err := os.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/bash\nprintf '%s\\n' 'git version fake \"do not serialize this\"'\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(bash, "-c", `source "$1"; port="$2"; demo_port_class() { printf '%s\n' "$port"; }; main --json`, "_", filepath.Join(root, "scripts", "doctor.sh"), tc.port)
			// The mock only supplies deterministic input to the same detection path;
			// the separate loopback test exercises the actual socket probe.
			cmd.Env = []string{"PATH=" + dir}
			out, err := cmd.Output()
			code := 0
			if err != nil {
				e, ok := err.(*exec.ExitError)
				if !ok {
					t.Fatal(err)
				}
				code = e.ExitCode()
			}
			if code != tc.exit {
				t.Fatalf("exit=%d want %d: %s", code, tc.exit, out)
			}
			r := decodeReport(t, out)
			if r.Overall != tc.overall || strings.Contains(string(out), "do not serialize") {
				t.Fatalf("unexpected report: %s", out)
			}
			requireCheck(t, r, "go", tc.goCode, tc.goStatus, true)
			requireCheck(t, r, "git", "GIT_OK", "pass", true)
			requireCheck(t, r, "tool_docker", "OPTIONAL_TOOL_MISSING", "warn", false)
			port := requireCheck(t, r, "listen_port", tc.portCode, tc.portStatus, true)
			if (port.Remediation != nil) != (tc.port == "open") {
				t.Fatal("only an occupied Demo port should recommend a scoped remediation")
			}
		})
	}
}

func TestDoctorJSONActualLoopbackPortInUse(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:8081")
	if err != nil {
		t.Skip("cannot reserve the disposable default Demo port: ", err)
	}
	defer listener.Close()
	cmd := exec.Command("bash", filepath.Join(repoRoot(t), "scripts", "doctor.sh"), "--json")
	out, err := cmd.Output()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
		t.Fatalf("occupied port did not block JSON target: %v: %s", err, out)
	}
	r := decodeReport(t, out)
	if r.Overall != "blocked" {
		t.Fatalf("occupied port not blocked: %s", out)
	}
	requireCheck(t, r, "listen_port", "PORT_IN_USE", "fail", true)
	// The pre-existing human command stays a warning for port occupancy.
	cmd = exec.Command("bash", filepath.Join(repoRoot(t), "scripts", "doctor.sh"))
	out, err = cmd.Output()
	if err != nil || !strings.Contains(string(out), "WARN 127.0.0.1:8081 is in use") {
		t.Fatalf("human doctor changed: %v: %s", err, out)
	}
}
