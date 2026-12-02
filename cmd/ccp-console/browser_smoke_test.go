package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/consoleauth"
	"github.com/avaargsh/compute-control-panel/internal/kubeinventory"
	"golang.org/x/crypto/bcrypt"
)

// Exercise the actual Live UI, session manager and Kubernetes HTTPS adapter
// in Chromium. The upstream Node object is a fixture, not a real GPU/cluster.
func TestLiveConsoleChromium(t *testing.T) {
	if os.Getenv("CCP_TEST_BROWSER") != "1" {
		t.Skip("requires explicit disposable Chromium browser acceptance")
	}
	chrome := os.Getenv("CCP_TEST_CHROME")
	if chrome == "" {
		t.Fatal("CCP_TEST_CHROME must identify the installed browser")
	}
	var calls atomic.Int32
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/nodes" ||
			r.Header.Get("Authorization") != "Bearer browser-fixture-token" {
			t.Error("unexpected inventory request")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if calls.Add(1) > 1 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"metadata":{"resourceVersion":"42"},"items":[{"metadata":{"name":"browser-live-node","uid":"uid-live","resourceVersion":"42"},"status":{"conditions":[{"type":"Ready","status":"True"}],"capacity":{"nvidia.com/gpu":"4"},"allocatable":{"nvidia.com/gpu":"3"}}}]}`))
	}))
	defer source.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: source.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(token, []byte("browser-fixture-token"), 0600); err != nil {
		t.Fatal(err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte("browser-fixture-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	origin := "https://" + server.Listener.Addr().String()
	cfg := liveConfig{
		Auth: consoleauth.Config{
			Username: "admin", PasswordBcryptHash: hash, TenantID: "tenant-a", ProjectID: "project-a",
			Origin: origin, SessionTTL: time.Hour, Now: time.Now,
		},
		Inventory: kubeinventory.Config{
			APIServer: source.URL, CAFile: ca, TokenFile: token, ClusterID: "cluster-a",
			TenantID: "tenant-a", ProjectID: "project-a", ResourceNames: []string{"nvidia.com/gpu"},
			ObservationTTL: time.Minute, Timeout: 3 * time.Second,
		},
	}
	apiOnly, err := newLiveHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	apiOnly.ServeHTTP(w, httptest.NewRequest(http.MethodGet, origin+"/", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("default UI route status=%d", w.Code)
	}
	cfg.UIEnabled = true
	server.Config.Handler, err = newLiveHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	server.StartTLS()
	pin := sha256.Sum256(server.Certificate().RawSubjectPublicKeyInfo)
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "browser_smoke.cjs", chrome, server.URL, base64.StdEncoding.EncodeToString(pin[:]))
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Chromium UI test failed: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "live_console_chromium=PASS upstream=fixture physical_gpu=false") || calls.Load() < 2 {
		t.Fatalf("missing browser or source acceptance evidence: calls=%d output=%s", calls.Load(), output)
	}
	t.Log("live_console_chromium=PASS upstream=fixture physical_gpu=false")
}


// Exercise the same real browser flow against the existing disposable Kind
// API and its two independently scoped ServiceAccounts. No GPU is installed.
func TestLiveConsoleKindChromium(t *testing.T) {
	if os.Getenv("CCP_TEST_BROWSER_KIND") != "1" {
		t.Skip("requires explicit disposable Kind browser acceptance")
	}
	for _, name := range []string{"CCP_TEST_CHROME", "CCP_KIND_API_SERVER", "CCP_KIND_CA_FILE", "CCP_KIND_ALLOWED_TOKEN_FILE", "CCP_KIND_DENIED_TOKEN_FILE", "CCP_KIND_LEASE_NODE"} {
		if os.Getenv(name) == "" {
			t.Fatalf("missing fixture variable %s", name)
		}
	}
	if os.Getenv("CCP_KIND_LEASE_NODE") != "ccp-inventory-smoke-control-plane" {
		t.Fatal("expected disposable inventory Kind node")
	}
	allowed, err := os.ReadFile(os.Getenv("CCP_KIND_ALLOWED_TOKEN_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	denied, err := os.ReadFile(os.Getenv("CCP_KIND_DENIED_TOKEN_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	if len(allowed) == 0 || len(denied) == 0 || string(allowed) == string(denied) {
		t.Fatal("expected separate disposable credentials")
	}
	dir := t.TempDir()
	token := filepath.Join(dir, "active.token")
	deniedToken := filepath.Join(dir, "denied.token")
	if err := os.WriteFile(token, allowed, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(deniedToken, denied, 0600); err != nil {
		t.Fatal(err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte("browser-fixture-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	origin := "https://" + server.Listener.Addr().String()
	cfg := liveConfig{
		Auth: consoleauth.Config{
			Username: "admin", PasswordBcryptHash: hash, TenantID: "tenant-a", ProjectID: "project-a",
			Origin: origin, SessionTTL: time.Hour, Now: time.Now,
		},
		Inventory: kubeinventory.Config{
			APIServer: os.Getenv("CCP_KIND_API_SERVER"), CAFile: os.Getenv("CCP_KIND_CA_FILE"), TokenFile: token,
			ClusterID: "disposable-kind", TenantID: "tenant-a", ProjectID: "project-a",
			ResourceNames: []string{"ccp-browser.example/gpu"}, ObservationTTL: time.Minute, Timeout: 3 * time.Second,
		},
		UIEnabled: true,
	}
	server.Config.Handler, err = newLiveHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	server.StartTLS()
	pin := sha256.Sum256(server.Certificate().RawSubjectPublicKeyInfo)
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "browser_smoke.cjs", os.Getenv("CCP_TEST_CHROME"), server.URL,
		base64.StdEncoding.EncodeToString(pin[:]), os.Getenv("CCP_KIND_LEASE_NODE"), token, deniedToken)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Kind Chromium UI test failed: %v\n%s", err, output)
	}
	const marker = "live_console_kind_chromium=PASS upstream=real-kind rbac=denied no_gpu=true physical_gpu=false"
	if !strings.Contains(string(output), marker) {
		t.Fatal("missing real Kind browser acceptance evidence")
	}
	t.Log(marker)
}
