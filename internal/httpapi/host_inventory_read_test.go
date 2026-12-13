package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

type inventoryHTTPAuth struct {
	principal WorkloadPrincipal
	grant     pd.PoolGrantSnapshot
	mode      string
	calls     int
}

func (a *inventoryHTTPAuth) Authenticate(context.Context, *http.Request) (WorkloadPrincipal, error) {
	a.calls++
	if a.mode == "revoked" && a.calls == 2 {
		return WorkloadPrincipal{}, errors.New("private auth failure")
	}
	return a.principal, nil
}
func (a *inventoryHTTPAuth) Read(context.Context, WorkloadPrincipal, pd.InventoryPoolBinding) (pd.PoolGrantSnapshot, error) {
	g := a.grant
	if a.mode == "denied" || (a.mode == "grant revoked" && a.calls == 2) {
		return pd.PoolGrantSnapshot{}, errors.New("private grant failure")
	}
	if a.calls == 2 {
		g.ObservedAt = g.ObservedAt.Add(2 * time.Second)
		if a.mode == "grant changed" {
			g.ProjectVersion++
		}
	}
	return g, nil
}
func TestHostInventoryHTTPBoundary(t *testing.T) {
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	b := pd.InventoryPoolBinding{Scope: pd.Scope{Tenant: "tenant-a", Project: "project-a", Pool: "pool-a", Model: "model-a", GPU: "gpu-a", Shape: "shape-a", Fabric: "fabric-a"}, ProviderID: "provider-a", ClusterUID: "cluster-uid-a"}
	f := pd.InventoryRevisionFence{Scope: b.Scope, ProviderID: b.ProviderID, ClusterUID: b.ClusterUID, PoolRevision: 1, TopologyRevision: 1}
	for _, tc := range []struct {
		name, method, path string
		want, resolves     int
	}{
		{"verified", "GET", "/api/v1/host-inventory", 200, 2},
		{"empty", "GET", "/api/v1/host-inventory", 200, 2},
		{"anonymous", "GET", "/api/v1/host-inventory", 401, 0},
		{"browser principal", "GET", "/api/v1/host-inventory", 401, 0},
		{"foreign project", "GET", "/api/v1/host-inventory", 403, 0},
		{"denied", "GET", "/api/v1/host-inventory", 403, 0},
		{"revoked", "GET", "/api/v1/host-inventory", 401, 2},
		{"grant revoked", "GET", "/api/v1/host-inventory", 403, 2},
		{"grant changed", "GET", "/api/v1/host-inventory", 403, 2},
		{"source failed", "GET", "/api/v1/host-inventory", 502, 1},
		{"expired empty", "GET", "/api/v1/host-inventory", 502, 2},
		{"query", "GET", "/api/v1/host-inventory?project=foreign", 400, 0},
		{"mutation", "POST", "/api/v1/host-inventory", 405, 0},
		{"wrong path", "GET", "/api/v1/observations", 404, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &inventoryHTTPAuth{mode: tc.name, principal: WorkloadPrincipal{TenantID: b.Scope.Tenant, Subject: "spiffe://fixture/reader", Service: "reader", ProjectIDs: []string{b.Scope.Project}}, grant: pd.PoolGrantSnapshot{GrantID: "grant-a", ClusterScope: "cluster-a", Subject: "spiffe://fixture/reader", Service: "reader", ProjectVersion: 1, PoolVersion: 1, ProviderVersion: 1, Fence: f, ObservedAt: now, ExpiresAt: now.Add(4 * time.Second)}}
			switch tc.name {
			case "anonymous":
				a.principal = WorkloadPrincipal{}
			case "browser principal":
				a.principal.Subject = "ccp-console-admin:admin"
			case "foreign project":
				a.principal.ProjectIDs = []string{"foreign"}
			}
			resolves := 0
			h, err := NewHostInventoryReadHandler(HostInventoryReadDependencies{Authenticator: a, Authorizer: a, Binding: b, MaxWindow: 10 * time.Second, Now: func() time.Time {
				if tc.name == "expired empty" {
					return now.Add(4 * time.Second)
				}
				return now.Add(2 * time.Second)
			}, Resolve: func(ctx context.Context, g pd.PoolGrantSnapshot) (pd.InventoryPoolHostAuthority, error) {
				resolves++
				if tc.name == "source failed" {
					return pd.InventoryPoolHostAuthority{}, errors.New("private source failure")
				}
				at := now.Add(time.Duration(resolves) * time.Second)
				out := pd.InventoryPoolHostAuthority{Authority: pd.InventoryPoolAuthority{Fence: f, Revision: "grant-a", ProviderVersion: 1, Registered: true, ObservedAt: at}}
				if tc.name == "empty" || tc.name == "expired empty" {
					return out, nil
				}
				s := hostidentity.ObservationScope{TenantID: b.Scope.Tenant, HostID: "host-a", ProviderID: b.ProviderID, ClusterScope: g.ClusterScope, NodeUID: "node-a"}
				heartbeat := hostidentity.HeartbeatObservation{Scope: s, Epoch: 1, Sequence: 1, ObservedAt: at.Add(-2 * time.Millisecond), LastRecordedAt: now.Add(-time.Second), Freshness: hostidentity.HeartbeatFreshness{State: hostidentity.HeartbeatFresh, ExpiresAt: now.Add(9 * time.Second)}}
				lease := hostidentity.NodeLeaseEvidence{Scope: s, ObservedAt: at.Add(-time.Millisecond), ExpiresAt: now.Add(9 * time.Second), NodeResourceVersion: "1", LeaseUID: "lease-a", LeaseResourceVersion: "2", Fresh: true}
				reads := 0
				live, e := hostidentity.ObserveHostLiveness(ctx, s, func(context.Context) (hostidentity.HeartbeatObservation, error) {
					reads++
					if reads == 2 {
						heartbeat.ObservedAt = at
					}
					return heartbeat, nil
				}, func(context.Context) (hostidentity.NodeLeaseEvidence, error) { return lease, nil }, 10*time.Second)
				receipt, ok := live.Receipt()
				if e != nil || !ok {
					t.Fatal("fixture receipt missing")
				}
				out.Hosts = []pd.PoolHostObservation{{Route: pd.PoolHostRoute{Pool: b, Host: s}, Receipt: receipt}}
				return out, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			body := w.Body.String()
			if w.Code != tc.want || resolves != tc.resolves || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status=%d resolves=%d body=%s", w.Code, resolves, body)
			}
			if strings.Contains(body, "private ") || strings.Contains(body, "spiffe://") || strings.Contains(body, "grant-a") || strings.Contains(body, "tenant-a") {
				t.Fatal("private identity or error exposed")
			}
			if tc.want != 200 {
				if strings.Contains(body, `"items"`) || strings.Contains(body, "host-a") {
					t.Fatal("failure exposed evidence")
				}
				return
			}
			if !strings.Contains(body, `"physical_gpu_verified":false`) || !strings.Contains(body, `"expires_at":"2026-12-14T00:00:04Z"`) {
				t.Fatal("response lacks bounded evidence contract")
			}
			if tc.name == "empty" {
				if !strings.Contains(body, `"items":[]`) {
					t.Fatal("empty result is not an array")
				}
			} else if !strings.Contains(body, `"host_id":"host-a"`) {
				t.Fatal("verified host missing")
			}
		})
	}
}
