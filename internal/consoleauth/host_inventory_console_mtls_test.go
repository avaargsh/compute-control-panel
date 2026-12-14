package consoleauth

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/httpapi"
)

// The actual browser authorization adapter composes with the server-only
// mTLS transport. Grant and upstream data are fixtures, not provisioned RBAC.
func TestHostInventoryConsoleMTLSPublication(t *testing.T) {
	binding := pd.InventoryPoolBinding{Scope: pd.Scope{Tenant: "tenant-a", Project: "project-a", Pool: "pool-a", Model: "model-a", GPU: "gpu-a", Shape: "shape-a", Fabric: "fabric-a"}, ProviderID: "provider-a", ClusterUID: "cluster-uid-a"}
	const row = `{"host_id":"host-a","provider_id":"provider-a","cluster_scope":"cluster-a","node_uid":"node-a","node_resource_version":"42","lease_uid":"lease-a","lease_resource_version":"43","last_recorded_at":"2026-12-14T00:00:00Z","observed_at":"2026-12-14T00:00:01Z","expires_at":"2026-12-14T00:00:05Z"}`
	for _, tc := range []struct {
		name  string
		code  int
		calls int32
	}{
		{"positive", 200, 1},
		{"empty", 200, 1},
		{"initial-denial", 403, 0},
		{"revoked-during-source-read", 403, 1},
		{"foreign-provider", 502, 1},
		{"upstream-denial", 502, 1},
		{"redirect", 502, 1},
		{"foreign-pool", 502, 1},
		{"foreign-pool-empty", 502, 1},
		{"missing-binding", 502, 1},
		{"duplicate-binding", 502, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 12, 14, 0, 0, 2, 0, time.UTC)
			cfg := sessionConfig(t, func() time.Time { return now })
			m := &Manager{cfg: cfg, originHost: "ccp.example.test", sessions: make(map[[32]byte]storedSession)}
			login := response(http.HandlerFunc(m.login), tlsRequest("POST", "/api/v1/console/login", cfg.Origin, `{"username":"admin","password":"this-is-a-long-test-password"}`))
			if login.Code != 200 || len(login.Result().Cookies()) != 1 {
				t.Fatal("fixture login failed")
			}
			req := tlsRequest("GET", consoleHostInventoryPath, "", "")
			req.AddCookie(login.Result().Cookies()[0])
			req.Header.Set("Authorization", "Bearer browser-only")
			req.Header.Set("X-CCP-CSRF", "browser-only")
			req.Header.Set("X-Forwarded-Host", "browser-only")
			req.Header.Set(pd.HostInventoryBindingHeader, "browser-only")
			expectedDigest, err := pd.HostInventoryBindingDigest(binding, "cluster-a")
			if err != nil {
				t.Fatal(err)
			}
			foreignBinding := binding
			foreignBinding.Scope.Pool = "pool-b"
			foreignDigest, err := pd.HostInventoryBindingDigest(foreignBinding, "cluster-a")
			if err != nil {
				t.Fatal(err)
			}
			roots, serverCert, clientCert := hostTransportTLS(t)
			var calls atomic.Int32
			var revoked atomic.Bool
			upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/host-inventory" || r.URL.RawQuery != "" ||
					r.TLS == nil || r.TLS.Version != tls.VersionTLS13 || len(r.TLS.VerifiedChains) == 0 {
					t.Error("unexpected upstream request or missing verified service certificate")
				}
				for _, key := range []string{"Cookie", "Authorization", "X-CCP-CSRF", "X-Forwarded-Host", "Origin", pd.HostInventoryBindingHeader} {
					if r.Header.Get(key) != "" {
						t.Errorf("browser header forwarded: %s", key)
					}
				}
				switch tc.name {
				case "upstream-denial":
					http.Error(w, "private upstream detail", http.StatusForbidden)
					return
				case "redirect":
					http.Redirect(w, r, "/private", http.StatusFound)
					return
				case "revoked-during-source-read":
					revoked.Store(true)
				}
				items := row
				if tc.name == "empty" || tc.name == "foreign-pool-empty" {
					items = ""
				}
				if tc.name == "foreign-provider" {
					items = strings.Replace(row, "provider-a", "foreign-secret", 1)
				}
				w.Header().Set("Content-Type", "application/json")
				switch tc.name {
				case "foreign-pool", "foreign-pool-empty":
					w.Header().Set(pd.HostInventoryBindingHeader, foreignDigest)
				case "missing-binding":
				case "duplicate-binding":
					w.Header().Add(pd.HostInventoryBindingHeader, expectedDigest)
					w.Header().Add(pd.HostInventoryBindingHeader, expectedDigest)
				default:
					w.Header().Set(pd.HostInventoryBindingHeader, expectedDigest)
				}
				_, _ = w.Write([]byte(`{"kind":"AUTHORIZED_HOST_LIVENESS_EVIDENCE","items":[` + items + `],"expires_at":"2026-12-14T00:00:04Z","physical_gpu_verified":false}`))
			}))
			upstream.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, MinVersion: tls.VersionTLS13}
			upstream.StartTLS()
			defer upstream.Close()
			transport, err := newHostInventoryTransport(upstream.URL, roots, clientCert, 5*time.Second, expectedDigest)
			if err != nil {
				t.Fatal(err)
			}
			defer transport.client.CloseIdleConnections()
			authorizations := 0
			authorize := func(_ context.Context, principal httpapi.WorkloadPrincipal, requested pd.InventoryPoolBinding) (pd.PoolGrantSnapshot, error) {
				authorizations++
				if principal.Subject != "ccp-console-admin:admin" || principal.Service != "console" || principal.TenantID != "tenant-a" || len(principal.ProjectIDs) != 1 || principal.ProjectIDs[0] != "project-a" || requested != binding {
					t.Fatal("incorrect browser identity or full binding")
				}
				if tc.name == "initial-denial" || revoked.Load() {
					return pd.PoolGrantSnapshot{}, errors.New("private grant detail")
				}
				return pd.PoolGrantSnapshot{GrantID: "grant-a", ClusterScope: "cluster-a", Subject: principal.Subject, Service: principal.Service, ProjectVersion: 1, PoolVersion: 1, ProviderVersion: 1, Fence: pd.InventoryRevisionFence{Scope: binding.Scope, ProviderID: binding.ProviderID, ClusterUID: binding.ClusterUID, PoolRevision: 1, TopologyRevision: 1}, ObservedAt: now, ExpiresAt: now.Add(time.Second)}, nil
			}
			handler, err := newBoundHostInventoryConsoleReadHandler(m, binding, "cluster-a", authorize, transport)
			if err != nil {
				t.Fatal(err)
			}
			w := response(handler, req)
			wantAuth := 2
			if tc.calls == 0 {
				wantAuth = 1
			}
			if w.Code != tc.code || calls.Load() != tc.calls || authorizations != wantAuth || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status=%d calls=%d authorizations=%d", w.Code, calls.Load(), authorizations)
			}
			if len(w.Header().Values(pd.HostInventoryBindingHeader)) != 0 {
				t.Fatal("server-only binding exposed to browser")
			}
			body := w.Body.String()
			if tc.code != 200 {
				for _, private := range []string{"host-a", "foreign-secret", "private", "browser-only", "grant-a", "items"} {
					if strings.Contains(body, private) {
						t.Fatal("failure leaked private evidence")
					}
				}
				return
			}
			if !json.Valid(w.Body.Bytes()) || !strings.Contains(body, `"expires_at":"2026-12-14T00:00:03Z"`) || strings.Contains(body, "grant-a") {
				t.Fatal("publication lacks clipped sanitized envelope")
			}
			if tc.name == "empty" {
				if !strings.Contains(body, `"items":[]`) {
					t.Fatal("authorized empty missing")
				}
			} else if !strings.Contains(body, "host-a") {
				t.Fatal("positive evidence missing")
			}
		})
	}
}

func TestBoundHostInventoryConsoleRejectsMismatchedTransport(t *testing.T) {
	now := time.Date(2026, 12, 14, 0, 0, 2, 0, time.UTC)
	cfg := sessionConfig(t, func() time.Time { return now })
	m := &Manager{cfg: cfg, originHost: "ccp.example.test", sessions: make(map[[32]byte]storedSession)}
	binding := pd.InventoryPoolBinding{Scope: pd.Scope{Tenant: "tenant-a", Project: "project-a", Pool: "pool-a", Model: "model-a", GPU: "gpu-a", Shape: "shape-a", Fabric: "fabric-a"}, ProviderID: "provider-a", ClusterUID: "cluster-uid-a"}
	roots, _, cert := hostTransportTLS(t)
	authorize := func(context.Context, httpapi.WorkloadPrincipal, pd.InventoryPoolBinding) (pd.PoolGrantSnapshot, error) {
		t.Fatal("construction must not authorize or read")
		return pd.PoolGrantSnapshot{}, errors.New("unexpected authorization")
	}
	for _, name := range []string{"match", "pool", "cluster-uid", "cluster-scope", "nil", "uninitialized"} {
		t.Run(name, func(t *testing.T) {
			source, scope := binding, "cluster-a"
			switch name {
			case "pool":
				source.Scope.Pool = "pool-b"
			case "cluster-uid":
				source.ClusterUID = "cluster-uid-b"
			case "cluster-scope":
				scope = "cluster-b"
			}
			digest, err := pd.HostInventoryBindingDigest(source, scope)
			if err != nil {
				t.Fatal(err)
			}
			transport, err := newHostInventoryTransport("https://127.0.0.1:1", roots, cert, time.Second, digest)
			if err != nil {
				t.Fatal(err)
			}
			defer transport.client.CloseIdleConnections()
			switch name {
			case "nil":
				transport = nil
			case "uninitialized":
				transport = &hostInventoryTransport{expectedBinding: digest}
			}
			h, err := newBoundHostInventoryConsoleReadHandler(m, binding, "cluster-a", authorize, transport)
			if name == "match" {
				if err != nil || h == nil {
					t.Fatal("matching source rejected")
				}
			} else if err == nil || h != nil {
				t.Fatal("mismatched or unavailable source accepted")
			}
		})
	}
}
