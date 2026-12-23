//go:build linux

package consoleauth

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
)

// Exercise the actual file reader, session Manager, bound transport, evidence
// validator and revocation bracket. The publisher and service response are
// controlled fixtures, not independently provisioned production authorities.
func TestHostInventoryUserGrantMTLSPublication(t *testing.T) {
	binding := pd.InventoryPoolBinding{Scope: pd.Scope{Tenant: "tenant-a", Project: "project-a", Pool: "pool-a", Model: "model-a", GPU: "gpu-a", Shape: "shape-a", Fabric: "fabric-a"}, ProviderID: "provider-a", ClusterUID: "cluster-uid-a"}
	now := time.Date(2026, 12, 14, 0, 0, 2, 0, time.UTC)
	grant := pd.PoolGrantSnapshot{
		GrantID: "private-user-grant", ClusterScope: "cluster-a", Subject: "ccp-console-admin:admin", Service: "console",
		ProjectVersion: 1, PoolVersion: 1, ProviderVersion: 1,
		Fence:      pd.InventoryRevisionFence{Scope: binding.Scope, ProviderID: binding.ProviderID, ClusterUID: binding.ClusterUID, PoolRevision: 1, TopologyRevision: 1},
		ObservedAt: now, ExpiresAt: now.Add(time.Second),
	}
	digest, err := pd.HostInventoryBindingDigest(binding, "cluster-a")
	if err != nil {
		t.Fatal(err)
	}
	const row = `{"host_id":"host-a","provider_id":"provider-a","cluster_scope":"cluster-a","node_uid":"node-a","node_resource_version":"42","lease_uid":"lease-a","lease_resource_version":"43","last_recorded_at":"2026-12-14T00:00:00Z","observed_at":"2026-12-14T00:00:01Z","expires_at":"2026-12-14T00:00:05Z"}`
	for _, tc := range []struct {
		name  string
		code  int
		calls int32
	}{
		{"positive", 200, 1},
		{"empty", 200, 1},
		{"missing-before-read", 403, 0},
		{"foreign-before-read", 403, 0},
		{"revoked-during-read", 403, 1},
		{"revoked-empty-during-read", 403, 1},
		{"foreign-binding-during-read", 403, 1},
		{"replaced-during-read", 403, 1},
		{"expired-during-read", 403, 1},
		{"writable-during-read", 403, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "grant.json")
			publish := func(g pd.PoolGrantSnapshot) error {
				raw, err := json.Marshal(hostInventoryUserGrantDocument{Kind: "CCP_HOST_INVENTORY_USER_GRANT_V1", Grant: g})
				if err != nil {
					return err
				}
				tmp := path + ".next"
				if err := os.WriteFile(tmp, raw, 0640); err != nil {
					return err
				}
				if err := os.Chmod(tmp, 0640); err != nil {
					return err
				}
				return os.Rename(tmp, path)
			}
			initial := grant
			if tc.name == "foreign-before-read" {
				initial.Fence.Scope.Pool = "pool-b"
			}
			if tc.name != "missing-before-read" {
				if err := publish(initial); err != nil {
					t.Fatal(err)
				}
			}
			// In-process publisher fixture; deployment process admission is
			// separately checked and must not allow this shared identity.
			source := &hostInventoryUserGrantFile{path: path, publisherUID: uint32(os.Geteuid()), readerGID: uint32(os.Getegid()), binding: binding, clusterScope: "cluster-a", now: func() time.Time { return now }}
			cfg := sessionConfig(t, func() time.Time { return now })
			roots, serverCert, clientCert := hostTransportTLS(t)
			var calls atomic.Int32
			var recovery atomic.Bool
			upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.TLS == nil || r.TLS.Version != tls.VersionTLS13 || len(r.TLS.VerifiedChains) == 0 || r.Method != http.MethodGet || r.URL.Path != "/api/v1/host-inventory" || r.URL.RawQuery != "" {
					t.Error("unexpected service request")
					http.Error(w, "fixture failure", 500)
					return
				}
				for _, key := range []string{"Cookie", "Authorization", "X-CCP-CSRF", "Origin", pd.HostInventoryBindingHeader} {
					if r.Header.Get(key) != "" {
						t.Errorf("browser header forwarded: %s", key)
					}
				}
				var changeErr error
				if !recovery.Load() {
					switch tc.name {
					case "revoked-during-read", "revoked-empty-during-read":
						changeErr = os.Remove(path)
					case "foreign-binding-during-read":
						next := grant
						next.Fence.Scope.Pool = "pool-b"
						changeErr = publish(next)
					case "replaced-during-read":
						next := grant
						next.GrantID = "replacement-grant"
						changeErr = publish(next)
					case "expired-during-read":
						next := grant
						next.ObservedAt, next.ExpiresAt = now.Add(-time.Second), now
						changeErr = publish(next)
					case "writable-during-read":
						changeErr = os.Chmod(path, 0660)
					}
				}
				if changeErr != nil {
					t.Errorf("fixture publication failed: %v", changeErr)
					http.Error(w, "fixture failure", 500)
					return
				}
				items := row
				if tc.name == "empty" || (tc.name == "revoked-empty-during-read" && !recovery.Load()) {
					items = ""
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set(pd.HostInventoryBindingHeader, digest)
				_, _ = w.Write([]byte(`{"kind":"AUTHORIZED_HOST_LIVENESS_EVIDENCE","items":[` + items + `],"expires_at":"2026-12-14T00:00:04Z","physical_gpu_verified":false}`))
			}))
			upstream.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, MinVersion: tls.VersionTLS13}
			upstream.StartTLS()
			defer upstream.Close()
			transport, err := newHostInventoryTransport(upstream.URL, roots, clientCert, 5*time.Second, digest)
			if err != nil {
				t.Fatal(err)
			}
			defer transport.client.CloseIdleConnections()
			handler, err := newHandlerWithHostInventory(cfg, &testReader{}, nil, func(m *Manager) (http.Handler, error) {
				return newBoundHostInventoryConsoleReadHandler(m, binding, "cluster-a", source.read, transport)
			})
			if err != nil {
				t.Fatal(err)
			}
			anonymous := response(handler, tlsRequest("GET", consoleHostInventoryPath, "", ""))
			if anonymous.Code != http.StatusUnauthorized || calls.Load() != 0 {
				t.Fatal("mounted route accepted anonymous read")
			}
			login := response(handler, tlsRequest("POST", "/api/v1/console/login", cfg.Origin, `{"username":"admin","password":"this-is-a-long-test-password"}`))
			if login.Code != 200 || len(login.Result().Cookies()) != 1 {
				t.Fatal("fixture login failed")
			}
			request := func(want int, wantCalls int32) {
				t.Helper()
				req := tlsRequest("GET", consoleHostInventoryPath, "", "")
				req.AddCookie(login.Result().Cookies()[0])
				req.Header.Set(pd.HostInventoryBindingHeader, "untrusted-browser-value")
				w := response(handler, req)
				body := w.Body.String()
				if w.Code != want || calls.Load() != wantCalls || w.Header().Get("Cache-Control") != "no-store" || len(w.Header().Values(pd.HostInventoryBindingHeader)) != 0 {
					t.Fatalf("status=%d source calls=%d", w.Code, calls.Load())
				}
				if strings.Contains(body, "private-user-grant") || strings.Contains(body, "replacement-grant") || strings.Contains(body, path) {
					t.Fatal("private grant metadata published")
				}
				if want != 200 {
					if strings.Contains(body, "host-a") || strings.Contains(body, `"items"`) {
						t.Fatal("denied response published evidence")
					}
					return
				}
				if !json.Valid(w.Body.Bytes()) || !strings.Contains(body, `"expires_at":"2026-12-14T00:00:03Z"`) {
					t.Fatal("authorized envelope missing or not clipped")
				}
				if tc.name == "empty" {
					if !strings.Contains(body, `"items":[]`) {
						t.Fatal("authorized empty missing")
					}
				} else if !strings.Contains(body, "host-a") {
					t.Fatal("authorized host missing")
				}
			}
			request(tc.code, tc.calls)
			if tc.code != 200 {
				recovery.Store(true)
				if err := publish(grant); err != nil {
					t.Fatal(err)
				}
				request(200, tc.calls+1)
			}
			// The same session manager must revoke access to the mounted route.
			me := tlsRequest("GET", "/api/v1/console/session", "", "")
			me.AddCookie(login.Result().Cookies()[0])
			var session struct {
				CSRF string `json:"csrf_token"`
			}
			status := response(handler, me)
			if status.Code != 200 || json.Unmarshal(status.Body.Bytes(), &session) != nil || session.CSRF == "" {
				t.Fatal("mounted route session missing")
			}
			logout := tlsRequest("POST", "/api/v1/console/logout", cfg.Origin, "")
			logout.AddCookie(login.Result().Cookies()[0])
			logout.Header.Set("X-CCP-CSRF", session.CSRF)
			if response(handler, logout).Code != 204 {
				t.Fatal("logout failed")
			}
			before := calls.Load()
			request(401, before)
		})
	}
}
