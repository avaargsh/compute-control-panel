package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestReadmeInstallSectionsNameRealCommands fails when the candidate-bundle
// or database-migration commands in the README name a Make target, repository
// path, or restricted role that is no longer in the tree. It does not build
// binaries or contact PostgreSQL.
func TestReadmeInstallSectionsNameRealCommands(t *testing.T) {
	root := filepath.Clean(filepath.Join("..", ".."))
	readme := mustRead(t, filepath.Join(root, "README.md"))
	bundle := section(t, readme, "### Candidate binary bundle (native Linux)\n", "### Apply the database migrations\n")
	migrate := section(t, readme, "### Apply the database migrations\n", "## Interview highlights\n")
	makefile := mustRead(t, filepath.Join(root, "Makefile"))
	combined := bundle + "\n" + migrate

	seen := map[string]struct{}{}
	for _, match := range regexp.MustCompile(`(?m)^make\s+([A-Za-z0-9_-]+)\b`).FindAllStringSubmatch(combined, -1) {
		target := match[1]
		if _, ok := seen[target]; ok {
			continue
		}
		seen[target] = struct{}{}
		if !phonyTarget(makefile, target) {
			t.Fatalf("README install section names make %s, which is not a .PHONY target", target)
		}
		if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(target) + `:`).MatchString(makefile) {
			t.Fatalf("README install section names make %s, which has no Makefile recipe", target)
		}
	}
	if _, ok := seen["package"]; !ok {
		t.Fatal("candidate section no longer runs make package")
	}
	if _, ok := seen["clean"]; !ok {
		t.Fatal("install sections no longer run make clean")
	}
	if !strings.Contains(makefile, "bash scripts/package-candidate.sh") {
		t.Fatal("make package no longer runs scripts/package-candidate.sh")
	}
	for _, match := range regexp.MustCompile(`Makefile:(\d+): ([A-Za-z0-9_-]+)`).FindAllStringSubmatch(bundle, -1) {
		line, name := match[1], match[2]
		if !quotedMakefileLine(t, makefile, line, name) {
			t.Fatalf("candidate section quotes Makefile:%s: %s, which is not that line", line, name)
		}
	}

	for _, rel := range []string{
		"scripts/package-candidate.sh",
		"docs/operations/CANDIDATE-BUNDLE.md",
		"docs/operations/LOCAL-POSTGRES-VALIDATION.md",
		"cmd/migrate",
		"migrations",
	} {
		if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
			t.Fatalf("install path %s: %v", rel, err)
		}
	}
	for _, match := range regexp.MustCompile(`(?:docs|scripts|cmd|migrations)/[A-Za-z0-9_./-]+`).FindAllString(combined, -1) {
		rel := strings.TrimRight(match, ".")
		if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
			t.Fatalf("README path %s: %v", rel, err)
		}
	}

	roles := regexp.MustCompile(`(?m)^CREATE ROLE ([a-z0-9_]+) `).FindAllStringSubmatch(migrate, -1)
	if len(roles) != 6 {
		t.Fatalf("migration section has %d CREATE ROLE statements, want 6", len(roles))
	}
	sqlText := numberedMigrationSQL(t, filepath.Join(root, "migrations"))
	for _, role := range roles {
		if !strings.Contains(sqlText, role[1]) {
			t.Fatalf("README role %s is not referenced by a numbered migration", role[1])
		}
	}

	for _, phrase := range []string{
		"bin/migrate --version",
		"sha256sum -c",
		"candidate_bundle=PASS",
		"production=false",
	} {
		if !strings.Contains(bundle, phrase) {
			t.Fatalf("candidate section missing %q", phrase)
		}
	}
	if strings.Contains(migrate, "--auth-local=trust") || strings.Contains(migrate, "--auth-host=trust") || strings.Contains(migrate, "--auth=trust") {
		t.Fatal("README migration rehearsal must require authentication")
	}
	for _, phrase := range []string{
		`export MIGRATIONS_DIR="$ccp_checkout/migrations"`,
		`export DATABASE_URL="postgres://postgres@127.0.0.1:54329/postgres?sslmode=disable"`,
		`"$ccp_checkout/bin/migrate"`,
		"SELECT count(*) FROM schema_migrations;",
		"INFO migrations complete applied=[]",
		`--auth=scram-sha-256 --username=postgres`,
		`export PATH="/usr/lib/postgresql/16/bin:$PATH"`,
		`-h 127.0.0.1 -p 54329`,
		`pg_ctl -D "${ccp_db:?missing temporary cluster path}/data" -m fast -w stop`,
	} {
		if !strings.Contains(migrate, phrase) {
			t.Fatalf("migration section missing %q", phrase)
		}
	}
}

func quotedMakefileLine(t *testing.T, makefile, line, name string) bool {
	t.Helper()
	n, err := strconv.Atoi(line)
	if err != nil || n < 1 {
		t.Fatalf("bad Makefile line %q", line)
	}
	rows := strings.Split(makefile, "\n")
	if n > len(rows) {
		return false
	}
	for i := n - 1; i >= 0; i-- {
		row := rows[i]
		if row == "" || strings.HasPrefix(row, "\t") || strings.HasPrefix(row, "#") {
			continue
		}
		return strings.HasPrefix(row, name+":")
	}
	return false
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

func numberedMigrationSQL(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	found := 0
	namePattern := regexp.MustCompile(`^[0-9]{4}_.+\.sql$`)
	for _, entry := range entries {
		if entry.IsDir() || !namePattern.MatchString(entry.Name()) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		b.Write(data)
		b.WriteByte('\n')
		found++
	}
	if found == 0 {
		t.Fatal("no numbered migrations")
	}
	return b.String()
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
