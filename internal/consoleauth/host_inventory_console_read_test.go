package consoleauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/httpapi"
)

func TestHostInventoryConsoleAuthorization(t *testing.T) {
	binding := pd.InventoryPoolBinding{Scope: pd.Scope{Tenant: "tenant-a", Project: "project-a", Pool: "pool-a", Model: "model-a", GPU: "gpu-a", Shape: "shape-a", Fabric: "fabric-a"}, ProviderID: "provider-a", ClusterUID: "cluster-uid-a"}
	const row = `{"host_id":"host-a","provider_id":"provider-a","cluster_scope":"cluster-a","node_uid":"node-a","node_resource_version":"42","lease_uid":"lease-a","lease_resource_version":"43","last_recorded_at":"2026-12-14T00:00:00Z","observed_at":"2026-12-14T00:00:01Z","expires_at":"2026-12-14T00:00:05Z"}`
	for _, tc := range []struct {
		name  string
		code  int
		reads int
	}{
		{"positive", 200, 1},
		{"empty", 200, 1},
		{"clipped", 200, 1},
		{"anonymous", 401, 0},
		{"method", 405, 0},
		{"query", 400, 0},
		{"denied", 403, 0},
		{"foreign-binding", 403, 0},
		{"service-impersonation", 403, 0},
		{"replacement", 403, 1},
		{"revoked-grant", 403, 1},
		{"logout", 401, 1},
		{"session-expired", 401, 1},
		{"clock-rollback", 401, 1},
		{"source-error", 502, 1},
		{"foreign-data", 502, 1},
		{"encoded-alias", 404, 0},
		{"stale-initial-grant", 403, 0},
		{"cancelled-during-authorization", 502, 0},
		{"logout-during-authorization", 401, 0},
		{"expired-during-authorization", 401, 0},
		{"publication-window-clipped", 200, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 12, 14, 0, 0, 2, 0, time.UTC)
			cfg := sessionConfig(t, func() time.Time { return now })
			m := &Manager{cfg: cfg, originHost: "ccp.example.test", sessions: make(map[[32]byte]storedSession)}
			login := response(http.HandlerFunc(m.login), tlsRequest("POST", "/api/v1/console/login", cfg.Origin, `{"username":"admin","password":"this-is-a-long-test-password"}`))
			if login.Code != 200 || len(login.Result().Cookies()) != 1 {
				t.Fatal("fixture login failed")
			}
			cookie := login.Result().Cookies()[0]
			req := tlsRequest("GET", consoleHostInventoryPath, "", "")
			if tc.name != "anonymous" {
				req.AddCookie(cookie)
			}
			if tc.name == "method" {
				req.Method = "POST"
			}
			if tc.name == "query" {
				req.URL.RawQuery = "pool=foreign"
			}
			ctx, cancel := context.WithCancel(req.Context())
			defer cancel()
			req = req.WithContext(ctx)
			if tc.name == "encoded-alias" {
				req.URL.RawPath = "/api/v1/console/host-%69nventory"
			}
			grant := pd.PoolGrantSnapshot{GrantID: "grant-a", ClusterScope: "cluster-a", Subject: "ccp-console-admin:admin", Service: "console", ProjectVersion: 1, PoolVersion: 1, ProviderVersion: 1, Fence: pd.InventoryRevisionFence{Scope: binding.Scope, ProviderID: binding.ProviderID, ClusterUID: binding.ClusterUID, PoolRevision: 1, TopologyRevision: 1}, ObservedAt: now, ExpiresAt: now.Add(time.Minute)}
			if tc.name == "clipped" {
				grant.ExpiresAt = now.Add(time.Second)
			}
			reads, authorizations := 0, 0
			authorize := func(ctx context.Context, p httpapi.WorkloadPrincipal, b pd.InventoryPoolBinding) (pd.PoolGrantSnapshot, error) {
				authorizations++
				if p.Subject != "ccp-console-admin:admin" || p.Service != "console" || p.TenantID != "tenant-a" || len(p.ProjectIDs) != 1 || p.ProjectIDs[0] != "project-a" || b != binding {
					t.Fatal("authorization received wrong identity or scope")
				}
				if tc.name == "denied" || (tc.name == "revoked-grant" && authorizations == 2) {
					return pd.PoolGrantSnapshot{}, errors.New("private grant error")
				}
				g := grant
				g.ObservedAt = now
				if tc.name == "stale-initial-grant" {
					g.ObservedAt = now.Add(-30 * time.Second)
				}
				if tc.name == "publication-window-clipped" && authorizations == 1 {
					g.ObservedAt = now.Add(-29 * time.Second)
				}
				if tc.name == "cancelled-during-authorization" {
					cancel()
				}
				if tc.name == "expired-during-authorization" {
					now = now.Add(2 * time.Hour)
					g.ObservedAt = now
					g.ExpiresAt = now.Add(time.Minute)
				}
				if tc.name == "logout-during-authorization" {
					_, session, err := m.authSession(req)
					if err != nil {
						t.Fatal("fixture session missing")
					}
					logout := tlsRequest("POST", "/api/v1/console/logout", cfg.Origin, "")
					logout.AddCookie(cookie)
					logout.Header.Set("X-CCP-CSRF", session.csrf)
					if response(http.HandlerFunc(m.logout), logout).Code != 204 {
						t.Fatal("fixture logout failed")
					}
				}
				if tc.name == "foreign-binding" {
					g.Fence.Scope.Model = "other"
				}
				if tc.name == "service-impersonation" {
					g.Subject = "spiffe://fixture/service"
				}
				if tc.name == "replacement" && authorizations == 2 {
					g.PoolVersion++
				}
				return g, nil
			}
			read := func(ctx context.Context) (json.RawMessage, error) {
				reads++
				switch tc.name {
				case "logout":
					_, session, err := m.authSession(req)
					if err != nil {
						t.Fatal(err)
					}
					logout := tlsRequest("POST", "/api/v1/console/logout", cfg.Origin, "")
					logout.AddCookie(cookie)
					logout.Header.Set("X-CCP-CSRF", session.csrf)
					if response(http.HandlerFunc(m.logout), logout).Code != 204 {
						t.Fatal("fixture logout failed")
					}
				case "session-expired":
					now = now.Add(2 * time.Hour)
				case "clock-rollback":
					now = now.Add(-time.Second)
				case "source-error":
					return nil, errors.New("private upstream error")
				}
				items := row
				if tc.name == "empty" {
					items = ""
				}
				if tc.name == "foreign-data" {
					items = strings.Replace(row, "provider-a", "provider-secret", 1)
				}
				return json.RawMessage(`{"kind":"AUTHORIZED_HOST_LIVENESS_EVIDENCE","items":[` + items + `],"expires_at":"2026-12-14T00:00:04Z","physical_gpu_verified":false}`), nil
			}
			h, err := newHostInventoryConsoleReadHandler(m, binding, "cluster-a", authorize, read)
			if err != nil {
				t.Fatal(err)
			}
			w := response(h, req)
			if w.Code != tc.code || reads != tc.reads || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status=%d reads=%d body=%s", w.Code, reads, w.Body.String())
			}
			if tc.code != 200 {
				if strings.Contains(w.Body.String(), "host-a") || strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), "provider-secret") {
					t.Fatal("failure leaked evidence")
				}
				return
			}
			if authorizations != 2 || !json.Valid(w.Body.Bytes()) || strings.Contains(w.Body.String(), "grant-a") {
				t.Fatal("missing reauthorization or unsafe response")
			}
			if tc.name == "empty" {
				if !strings.Contains(w.Body.String(), `"items":[]`) {
					t.Fatal("empty result not preserved")
				}
			} else if !strings.Contains(w.Body.String(), "host-a") {
				t.Fatal("positive evidence absent")
			}
			if (tc.name == "clipped" || tc.name == "publication-window-clipped") && !strings.Contains(w.Body.String(), `"expires_at":"2026-12-14T00:00:03Z"`) {
				t.Fatal("publication outlives grant")
			}
		})
	}
}
