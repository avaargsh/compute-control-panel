package main

import (
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/consoleauth"
	"github.com/avaargsh/compute-control-panel/internal/kubeinventory"
	"golang.org/x/crypto/bcrypt"
)

// The real executable constructor must preserve the default route boundary,
// use a separate credential and fail closed before any local socket read if
// the scoped API denies access. This fixture is not a real cluster.
func TestLiveConsoleGPUReferenceCredentialBoundary(t *testing.T) {
	testLiveConsoleGPUReferenceCredentialBoundary(t, false)
}

// Run the same actual handler/credential boundary for API-only and tagged
// React entry points. The tagged wrapper supplies built embedded assets.
func testLiveConsoleGPUReferenceCredentialBoundary(t *testing.T, react bool) {
	t.Helper()
	var calls atomic.Int32
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/nodes/node-a" ||
			r.Header.Get("Authorization") != "Bearer scoped-reference-token" {
			t.Error("unexpected source request or reused inventory credential")
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer api.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	inventory := filepath.Join(dir, "inventory.token")
	reference := filepath.Join(dir, "reference.token")
	for path, contents := range map[string][]byte{
		ca:        pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw}),
		inventory: []byte("inventory-token"),
		reference: []byte("scoped-reference-token"),
	} {
		if err := os.WriteFile(path, contents, 0600); err != nil {
			t.Fatal(err)
		}
	}
	socket := filepath.Join(dir, "kubelet.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	hash, err := bcrypt.GenerateFromPassword([]byte("fixture-only-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	origin := "https://" + server.Listener.Addr().String()
	cfg := liveConfig{
		ReactUIEnabled: react,
		Auth: consoleauth.Config{
			Username: "admin", PasswordBcryptHash: hash, TenantID: "tenant-a", ProjectID: "project-a",
			Origin: origin, SessionTTL: time.Hour, Now: time.Now,
		},
		Inventory: kubeinventory.Config{
			APIServer: api.URL, CAFile: ca, TokenFile: inventory, ClusterID: "cluster-a",
			TenantID: "tenant-a", ProjectID: "project-a", ResourceNames: []string{"nvidia.com/gpu"},
			ObservationTTL: time.Minute, Timeout: 3 * time.Second,
		},
	}
	const path = "/api/v1/gpu-references"
	h, err := newLiveHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", origin+path, nil)
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != 404 || calls.Load() != 0 {
		t.Fatalf("default route status=%d upstream calls=%d", res.Code, calls.Load())
	}
	cfg.Reference = referenceConfig{
		Enabled: true, NodeName: "node-a", NodeUID: "uid-a", Namespace: "ns-a",
		Resource: "nvidia.com/gpu", TokenFile: reference, Socket: socket,
	}
	bad := cfg
	bad.Reference.TokenFile = inventory
	if _, err := newLiveHandler(bad); err == nil {
		t.Fatal("shared inventory/reference credential accepted")
	}
	if calls.Load() != 0 {
		t.Fatal("invalid configuration contacted Kubernetes")
	}
	bad = cfg
	bad.Reference.NodeName = "../other"
	if _, err := newLiveHandler(bad); err == nil {
		t.Fatal("invalid Node binding accepted")
	}
	h, err = newLiveHandler(cfg)
	if err != nil {
		t.Fatalf("explicit scoped reference entry rejected (react=%v): %v", react, err)
	}
	if calls.Load() != 0 {
		t.Fatal("handler construction contacted Kubernetes")
	}
	server.Config.Handler = h
	server.StartTLS()
	client := server.Client()
	client.Timeout = 15 * time.Second
	request := func(method, endpoint, body string, cookie *http.Cookie) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+endpoint, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", origin)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}
	if resp := request("GET", path, "", nil); resp.StatusCode != 401 || calls.Load() != 0 {
		t.Fatalf("anonymous status=%d calls=%d", resp.StatusCode, calls.Load())
	}
	login := request("POST", "/api/v1/console/login", "{\"username\":\"admin\",\"password\":\"fixture-only-password\"}", nil)
	if login.StatusCode != 200 || len(login.Cookies()) != 1 {
		t.Fatalf("login status=%d", login.StatusCode)
	}
	resp := request("GET", path, "", login.Cookies()[0])
	if resp.StatusCode != 502 || calls.Load() != 1 {
		t.Fatalf("scoped denial status=%d calls=%d", resp.StatusCode, calls.Load())
	}
}
