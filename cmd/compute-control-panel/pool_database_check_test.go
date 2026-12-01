package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPoolDatabaseCheckCLIRejectsMissingAndMixedArguments(t *testing.T) {
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"--check-pool-database"}, 1},
		{[]string{"--check-pool-database", "--version"}, 2},
		{[]string{"--check-pool-database", "extra"}, 2},
	} {
		stdout, stderr, code := runCLI(t, tc.args)
		if code != tc.code || stdout != "" || stderr == "" || strings.Contains(stderr, "control plane listening") {
			t.Fatalf("args=%v code=%d stdout=%q stderr=%q", tc.args, code, stdout, stderr)
		}
	}
}

func TestPoolDatabaseCheckCredentialFiles(t *testing.T) {
	file := filepath.Join(t.TempDir(), "reader.dsn")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	base := "postgres://reader:fixture-secret@127.0.0.1:5432/pooldb"
	for _, tc := range []struct {
		dsn  string
		want bool
	}{
		{base + "?sslmode=disable\n", true},
		{base + "?sslmode=disable&host=elsewhere", false},
		{base + "?sslmode=disable&user=other", false},
		{base + "?sslmode=disable&dbname=elsewhere", false},
		{base + "?sslmode=disable&sslmode=verify-full", false},
		{base + "?sslmode=require", false},
		{"postgres://reader:fixture-secret@db.example:5432/pooldb?sslmode=disable", false},
		{"postgres://reader:fixture-secret@db.example:5432/pooldb?sslmode=verify-full", true},
		{"postgres://other:fixture-secret@127.0.0.1:5432/pooldb?sslmode=disable", false},
		{base + "?sslmode=disable\nextra", false},
		{strings.Repeat("x", maxPoolDSNSize+1), false},
	} {
		write(tc.dsn)
		_, err := readPoolDBSecret(file, "reader", "pooldb")
		if (err == nil) != tc.want || (err != nil && !errors.Is(err, errPoolDBConfig)) {
			t.Fatalf("credential validation want=%t err=%v", tc.want, err)
		}
	}
	write("postgres://wrong:fixture-secret@127.0.0.1:5432/pooldb?sslmode=disable")
	other := filepath.Join(t.TempDir(), "identity.dsn")
	if err := os.WriteFile(other, []byte("postgres://identity:fixture-secret@127.0.0.1:5432/pooldb?sslmode=disable"), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := runCLI(t, []string{"--check-pool-database"},
		"CCP_POOL_IDENTITY_DSN_FILE="+other,
		"CCP_POOL_READER_DSN_FILE="+file,
		"CCP_POOL_IDENTITY_LOGIN=identity",
		"CCP_POOL_READER_LOGIN=reader",
		"CCP_POOL_DATABASE=pooldb",
		"CCP_POOL_HOST_ROUTES=not-required",
	)
	if code != 1 || stdout != "" || !strings.Contains(stderr, errPoolDBConfig.Error()) || strings.Contains(stderr, "fixture-secret") {
		t.Fatalf("invalid credentials were not safely rejected: exit=%d", code)
	}
}
