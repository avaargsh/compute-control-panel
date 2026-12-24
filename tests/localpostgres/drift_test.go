package localpostgres

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// TestScriptMatchesVerifyJob is an offline check. It does not start Docker
// or open a network connection. It reads the verify job, the local validation
// script, and the operations doc from this checkout.
func TestScriptMatchesVerifyJob(t *testing.T) {
	root := repoRoot(t)
	workflow := readFile(t, filepath.Join(root, ".github", "workflows", "go.yml"))
	script := readFile(t, filepath.Join(root, "scripts", "local-postgres-validate.sh"))
	doc := readFile(t, filepath.Join(root, "docs", "operations", "LOCAL-POSTGRES-VALIDATION.md"))

	verify := between(t, workflow, "\n  verify:\n", "\n  release-fence-source:\n")
	// Later verify steps create short-lived roles for other contracts and drop
	// them before the race suite. This script follows the dedicated
	// role-provisioning step, which is what migrations 0013–0024 require.
	step := stepBody(t, verify, "Provision dedicated database roles in disposable CI database")

	const rolePattern = `CREATE ROLE [a-z0-9_]+ (?:NOLOGIN|LOGIN PASSWORD '[^']*') NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS`
	roleRE := regexp.MustCompile(rolePattern)
	roles := roleRE.FindAllString(step, -1)
	rawCreates := strings.Count(step, "CREATE ROLE ")
	if len(roles) == 0 || len(roles) != rawCreates {
		t.Fatalf("parsed %d role statements from the verify provision step, which contains %d CREATE ROLE occurrences", len(roles), rawCreates)
	}
	for _, stmt := range roles {
		if !strings.Contains(script, stmt) {
			t.Errorf("script does not create the verify-job role:\n%s", stmt)
		}
	}
	for _, name := range []string{
		"ccp_provider_audit_owner",
		"ccp_host_identity_guard_owner",
		"ccp_host_session_guard_owner",
		"ccp_host_session_writer",
		"ccp_kueue_job_binding",
		"ccp_dra_receipt_ingest",
	} {
		if !strings.Contains(step, "CREATE ROLE "+name+" ") {
			t.Errorf("verify provision step does not create %s", name)
		}
	}

	imageRE := regexp.MustCompile(`postgres:(\d+)-alpine`)
	verifyImages := imageRE.FindAllStringSubmatch(verify, -1)
	if len(verifyImages) != 1 || verifyImages[0][0] != "postgres:16-alpine" {
		t.Fatalf("verify job postgres image = %v, want one postgres:16-alpine", verifyImages)
	}
	scriptImages := imageRE.FindAllStringSubmatch(script, -1)
	if len(scriptImages) == 0 {
		t.Fatal("script does not name a postgres:<major>-alpine image")
	}
	for _, match := range scriptImages {
		if match[1] != verifyImages[0][1] {
			t.Errorf("script image %s major %s, verify job major %s", match[0], match[1], verifyImages[0][1])
		}
	}

	const constraint = "migrations/tests/0001_compute_core_constraints.sql"
	if !strings.Contains(verify, constraint) {
		t.Fatalf("verify job does not reference %s", constraint)
	}
	if !strings.Contains(script, constraint) {
		t.Fatalf("script does not reference %s", constraint)
	}

	if strings.Count(script, "go run ./cmd/migrate") != 2 {
		t.Fatalf("script invokes go run ./cmd/migrate %d times, want 2", strings.Count(script, "go run ./cmd/migrate"))
	}
	for _, snippet := range []string{
		"set -euo pipefail",
		"GOTOOLCHAIN=local",
		"127.0.0.1",
		"55432",
		"ccp-postgres-local-validate",
		"compute-ci",
		"sslmode=disable",
		"go test -race -count=1 ./...",
		"go test -race -count=3 -run '^TestSIGKILLRecoveryLeaseIsFencedBeforeInspection$' ./internal/recovery",
		"CCP_PG_KEEP",
		"--skip-race",
		"docker exec",
		"docker rm -f",
		"container inspect",
	} {
		if !strings.Contains(script, snippet) {
			t.Errorf("script missing %q", snippet)
		}
	}
	if strings.Contains(script, "127.0.0.1:5432:5432") {
		t.Error("script publishes host port 5432, which collides with a local PostgreSQL")
	}

	for _, snippet := range []string{
		"bash scripts/local-postgres-validate.sh",
		"scripts/local-postgres-validate.sh",
		"## One command",
	} {
		if !strings.Contains(doc, snippet) {
			t.Errorf("LOCAL-POSTGRES-VALIDATION.md missing %q", snippet)
		}
	}
}

func TestScriptSyntax(t *testing.T) {
	root := repoRoot(t)
	cmd := exec.Command("bash", "-n", filepath.Join(root, "scripts", "local-postgres-validate.sh"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bash -n: %v\n%s", err, out)
	}
}

// TestDockerEndpointScope exercises command routing with an offline Docker
// stub. It cannot contact a daemon or establish PostgreSQL readiness.
func TestDockerEndpointScope(t *testing.T) {
	root := repoRoot(t)
	cmd := exec.Command("bash", filepath.Join(root, "scripts", "test-local-postgres-docker-scope.sh"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("local Docker endpoint scope: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "CCP_LOCAL_POSTGRES_DOCKER_SCOPE_PASS") {
		t.Fatalf("missing Docker scope result:\n%s", out)
	}
	t.Logf("%s", out)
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
			t.Fatal("go.mod not found above the test file")
		}
		dir = parent
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func between(t *testing.T, text, start, end string) string {
	t.Helper()
	i := strings.Index(text, start)
	if i < 0 {
		t.Fatalf("start marker %q not found", start)
	}
	rest := text[i+len(start):]
	j := strings.Index(rest, end)
	if j < 0 {
		t.Fatalf("end marker %q not found", end)
	}
	return text[i : i+len(start)+j]
}

func stepBody(t *testing.T, job, name string) string {
	t.Helper()
	i := strings.Index(job, name)
	if i < 0 {
		t.Fatalf("step %q not found", name)
	}
	rest := job[i:]
	const next = "\n      - name:"
	j := strings.Index(rest, next)
	if j < 0 {
		t.Fatalf("step %q has no following step", name)
	}
	return rest[:j]
}
