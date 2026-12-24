package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixtureConfig(t *testing.T) (string, config) {
	t.Helper()
	dir := t.TempDir()
	return filepath.Join(dir, "worker.json"), config{
		TenantID: "tenant", ProjectID: "project", OwnerService: "service", OwnerResourceType: "workload", OwnerResourceID: "owner",
		ProviderID: "provider", PoolID: "pool", WorkerID: "worker",
		Namespace: "namespace", JobSetName: "jobset", LocalQueue: "queue", ResourceClaimTemplateName: "gpu-claim",
		APIURL: "https://kubernetes.default.svc", CAFile: filepath.Join(dir, "ca"), TokenFile: filepath.Join(dir, "token"),
		JournalDSNFile: filepath.Join(dir, "journal"), BindingDSNFile: filepath.Join(dir, "binding"),
		LeaseTTL: "10s", SweepInterval: "200ms",
	}
}

func writeConfig(t *testing.T, path string, c config) {
	t.Helper()
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestConfigRequiresExactScopeAndBoundedDurations(t *testing.T) {
	path, original := fixtureConfig(t)
	writeConfig(t, path, original)
	got, ttl, interval, err := loadConfig(path)
	if err != nil || got != original || ttl != 10*time.Second || interval != 200*time.Millisecond {
		t.Fatalf("valid configuration not loaded: %v", err)
	}
	for name, mutate := range map[string]func(*config){
		"missing owner":   func(c *config) { c.OwnerResourceID = "" },
		"wildcard":        func(c *config) { c.JobSetName = "*" },
		"namespace slash": func(c *config) { c.Namespace = "other/ns" },
		"relative secret": func(c *config) { c.JournalDSNFile = "journal.dsn" },
		"short lease":     func(c *config) { c.LeaseTTL = "1ms" },
		"unbounded lease": func(c *config) { c.LeaseTTL = "6m" },
		"busy loop":       func(c *config) { c.SweepInterval = "1ms" },
		"excess interval": func(c *config) { c.SweepInterval = "11s" },
	} {
		t.Run(name, func(t *testing.T) {
			c := original
			mutate(&c)
			writeConfig(t, path, c)
			if _, _, _, err := loadConfig(path); !errors.Is(err, errConfig) {
				t.Fatalf("invalid config accepted: %v", err)
			}
		})
	}
	writeConfig(t, path, original)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{
		append(append([]byte{}, raw...), []byte(" {}")...),
		append(append([]byte{}, raw[:len(raw)-1]...), []byte(`,"journal_dsn":"dont-log-secret"}`)...),
		bytes.Repeat([]byte(" "), 64<<10+1),
	} {
		if err := os.WriteFile(path, bad, 0600); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := loadConfig(path); !errors.Is(err, errConfig) || strings.Contains(err.Error(), "dont-log-secret") {
			t.Fatalf("invalid input was not rejected/redacted: %v", err)
		}
	}
}

func TestStartupRejectsMissingAndSharedCredentialsWithoutFallback(t *testing.T) {
	path, c := fixtureConfig(t)
	writeConfig(t, path, c)
	t.Setenv("DATABASE_URL", "postgresql://admin:secret@localhost/main")
	logger := slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))
	if err := run(context.Background(), path, logger); !errors.Is(err, errJournal) {
		t.Fatalf("missing file unexpectedly used environment fallback: %v", err)
	}
	const secret = "postgresql://worker:secret@localhost/main"
	for _, p := range []string{c.JournalDSNFile, c.BindingDSNFile} {
		if err := os.WriteFile(p, []byte(secret), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := run(context.Background(), path, logger); !errors.Is(err, errBinding) || strings.Contains(err.Error(), secret) {
		t.Fatalf("shared credentials unexpectedly accepted: %v", err)
	}
	if err := os.WriteFile(c.BindingDSNFile, []byte("postgresql://binding:secret@localhost/main"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), path, logger); !errors.Is(err, errKubernetes) {
		t.Fatalf("missing token/CA unexpectedly reached DB bootstrap: %v", err)
	}
}

func TestMountedSecretReadBounded(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "secret")
	mount := filepath.Join(dir, "mount")
	if err := os.WriteFile(target, []byte("postgresql://worker:password@host/db\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Kubernetes projected volumes use symlinks; reject directories and
	// oversized files, but allow the operator's projected secret.
	if err := os.Symlink(target, mount); err != nil {
		t.Fatal(err)
	}
	if dsn, err := readDSN(mount); err != nil || dsn != "postgresql://worker:password@host/db" {
		t.Fatal("projected credentials not loaded")
	}
	for _, path := range []string{dir, "relative", filepath.Join(dir, "missing")} {
		if _, err := readDSN(path); err == nil {
			t.Fatal("invalid mounted secret accepted")
		}
	}
	if err := os.WriteFile(target, bytes.Repeat([]byte("s"), 16<<10+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readDSN(mount); err == nil {
		t.Fatal("oversized secret accepted")
	}
}
