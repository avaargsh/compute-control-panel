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
	"github.com/avaargsh/compute-control-panel/internal/pdtest"
)

type poolTestAuth struct {
	referenceTestAuth
	expected pd.InventoryPoolBinding
	grant    pd.PoolGrantSnapshot
	change   string
}

func (a *poolTestAuth) Read(_ context.Context, p WorkloadPrincipal, binding pd.InventoryPoolBinding) (pd.PoolGrantSnapshot, error) {
	if a.deny || binding != a.expected {
		return pd.PoolGrantSnapshot{}, errors.New("pool grant denied")
	}
	g := a.grant
	g.Subject, g.Service = p.Subject, p.Service
	if a.calls > 1 {
		g.ObservedAt = g.ObservedAt.Add(time.Millisecond)
		switch a.change {
		case "grant replaced":
			g.GrantID = "replacement"
		case "grant version changed":
			g.ProjectVersion++
		case "grant expiry changed":
			g.ExpiresAt = g.ExpiresAt.Add(time.Second)
		case "grant clock rollback":
			g.ObservedAt = a.grant.ObservedAt.Add(-time.Millisecond)
		}
	}
	return g, nil
}

func poolHTTPFixture(t *testing.T, now time.Time) (pd.InventoryPoolBinding, pd.InventoryPoolAuthority, pd.InventoryPoolEvidence) {
	t.Helper()
	binding := pd.InventoryPoolBinding{
		Scope:      pd.Scope{Tenant: "tenant-a", Project: "project-a", Pool: "pool-a", Model: "model-a", GPU: "gpu-a", Shape: "shape-a", Fabric: "fabric-a"},
		ProviderID: "provider-a", ClusterUID: "cluster-uid-a",
	}
	authority, evidence := pdtest.SignedPool(t, now, binding, "node-a")
	return binding, authority, evidence
}

// Exercise the actual observer and receipt constructor rather than inventing
// a corroborated HostCoverage. The real PG/Kind source path is tested separately.
func poolHTTPHost(t *testing.T, binding pd.InventoryPoolBinding, base, observed time.Time, sequence int64) pd.PoolHostObservation {
	t.Helper()
	scope := hostidentity.ObservationScope{TenantID: binding.Scope.Tenant, HostID: "host-a", ProviderID: binding.ProviderID, ClusterScope: "cluster-route-a", NodeUID: "node-a"}
	h := hostidentity.HeartbeatObservation{Scope: scope, Epoch: 1, Sequence: sequence, ObservedAt: observed.Add(-2 * time.Millisecond), LastRecordedAt: base.Add(-time.Second), Freshness: hostidentity.HeartbeatFreshness{State: hostidentity.HeartbeatFresh, ExpiresAt: base.Add(10 * time.Second)}}
	l := hostidentity.NodeLeaseEvidence{Scope: scope, ObservedAt: observed.Add(-time.Millisecond), ExpiresAt: base.Add(10 * time.Second), NodeResourceVersion: "1", LeaseUID: "lease-a", LeaseResourceVersion: "2", Fresh: true}
	reads := 0
	got, err := hostidentity.ObserveHostLiveness(context.Background(), scope, func(context.Context) (hostidentity.HeartbeatObservation, error) {
		reads++
		if reads == 2 {
			h.ObservedAt = observed
		}
		return h, nil
	}, func(context.Context) (hostidentity.NodeLeaseEvidence, error) { return l, nil }, 10*time.Second)
	receipt, ok := got.Receipt()
	if err != nil || !ok {
		t.Fatalf("host receipt missing: %+v err=%v", got, err)
	}
	return pd.PoolHostObservation{Route: pd.PoolHostRoute{Pool: binding, Host: scope}, Receipt: receipt}
}

func TestComputePoolReadBoundary(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	binding, authority, evidence := poolHTTPFixture(t, now)
	for _, tc := range []struct {
		name, method, path string
		want, reads        int
	}{
		{"verified", "GET", computePoolReadPath, 200, 1},
		{"grant replaced", "GET", computePoolReadPath, 403, 1},
		{"grant version changed", "GET", computePoolReadPath, 403, 1},
		{"grant expiry changed", "GET", computePoolReadPath, 403, 1},
		{"grant clock rollback", "GET", computePoolReadPath, 403, 1},
		{"wrong authority revision", "GET", computePoolReadPath, 502, 0},
		{"wrong provider version", "GET", computePoolReadPath, 502, 0},
		{"wrong host cluster scope", "GET", computePoolReadPath, 502, 0},
		{"grant expiry clips response", "GET", computePoolReadPath, 200, 1},
		{"uncovered", "GET", computePoolReadPath, 200, 1},
		{"changed host receipt", "GET", computePoolReadPath, 502, 1},
		{"host removed", "GET", computePoolReadPath, 502, 1},
		{"foreign host route", "GET", computePoolReadPath, 502, 1},
		{"raw coverage injection", "GET", computePoolReadPath, 502, 1},
		{"anonymous", "GET", computePoolReadPath, 401, 0},
		{"wrong project", "GET", computePoolReadPath, 403, 0},
		{"pool grant denied", "GET", computePoolReadPath, 403, 0},
		{"session revoked", "GET", computePoolReadPath, 401, 1},
		{"authority revoked", "GET", computePoolReadPath, 502, 1},
		{"invalid signature", "GET", computePoolReadPath, 502, 1},
		{"expired before response", "GET", computePoolReadPath, 502, 1},
		{"scope injection", "GET", computePoolReadPath + "?pool=other", 400, 0},
		{"mutation", "POST", computePoolReadPath, 405, 0},
		{"wrong path", "GET", "/api/v1/observations", 404, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth := &poolTestAuth{expected: binding, referenceTestAuth: referenceTestAuth{
				principal: WorkloadPrincipal{TenantID: binding.Scope.Tenant, Subject: "admin", Service: "console", ProjectIDs: []string{binding.Scope.Project}},
			}}
			auth.grant = pd.PoolGrantSnapshot{GrantID: "grant-a", ClusterScope: "cluster-route-a", ProjectVersion: 1, PoolVersion: 1,
				ProviderVersion: authority.ProviderVersion, Fence: authority.Fence, ObservedAt: now, ExpiresAt: now.Add(time.Minute)}
			auth.change = tc.name
			if tc.name == "grant expiry clips response" {
				auth.grant.ExpiresAt = now.Add(2 * time.Second)
			}
			switch tc.name {
			case "anonymous":
				auth.principal = WorkloadPrincipal{}
			case "wrong project":
				auth.principal.ProjectIDs = []string{"other"}
			case "pool grant denied":
				auth.deny = true
			case "session revoked":
				auth.revoke = true
			}
			resolves, reads := 0, 0
			h, err := NewComputePoolReadHandler(ComputePoolReadDependencies{
				Authenticator: auth, Authorizer: auth, Binding: binding, MaxWindow: 30 * time.Second,
				Resolve: func(_ context.Context, grant pd.PoolGrantSnapshot) (pd.InventoryPoolHostAuthority, error) {
					if grant.Fence != authority.Fence || grant.Subject != auth.principal.Subject || grant.GrantID != auth.grant.GrantID {
						t.Fatal("unexpected initial grant")
					}
					resolves++
					a := authority
					if resolves == 2 {
						a.ObservedAt = now.Add(time.Millisecond)
					}
					sequence := int64(1)
					if resolves == 2 && tc.name == "changed host receipt" {
						sequence++
					}
					snapshot := pd.InventoryPoolHostAuthority{
						Authority: a,
						Hosts:     []pd.PoolHostObservation{poolHTTPHost(t, binding, now, a.ObservedAt, sequence)},
					}
					if tc.name == "uncovered" {
						snapshot.Hosts = nil
					}
					switch tc.name {
					case "wrong authority revision":
						snapshot.Authority.Fence.PoolRevision++
					case "wrong provider version":
						snapshot.Authority.ProviderVersion++
					case "wrong host cluster scope":
						snapshot.Hosts[0].Route.Host.ClusterScope = "foreign"
					}
					if resolves == 2 {
						switch tc.name {
						case "authority revoked":
							snapshot.Authority.Registered = false
						case "host removed":
							snapshot.Hosts = nil
						case "foreign host route":
							snapshot.Hosts[0].Route.Pool.Scope.Project = "foreign"
						case "raw coverage injection":
							snapshot.Authority.Hosts = []pd.HostCoverage{{NodeUID: "node-a"}}
						}
					}
					return snapshot, nil
				},
				ReadEvidence: func(_ context.Context, f pd.InventoryRevisionFence) (pd.InventoryPoolEvidence, error) {
					if f != authority.Fence {
						t.Fatal("unexpected revision fence")
					}
					reads++
					e := evidence
					if tc.name == "invalid signature" {
						e.InventorySignature = nil
					}
					return e, nil
				},
				Now: func() time.Time {
					if tc.name == "expired before response" {
						return now.Add(10 * time.Second)
					}
					return now.Add(time.Millisecond)
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != tc.want || reads != tc.reads || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status=%d reads=%d body=%s", w.Code, reads, w.Body.String())
			}
			if tc.reads == 0 && tc.want != 502 && resolves != 0 {
				t.Fatal("unauthorized request resolved pool authority")
			}
			body := w.Body.String()
			for _, forbidden := range []string{"physical-a", "tenant-a", "project-a", "provider-a", "inventory_digest", "signature"} {
				if strings.Contains(body, forbidden) {
					t.Fatalf("private source data exposed: %s", body)
				}
			}
			if tc.want == http.StatusOK {
				if tc.name == "grant expiry clips response" && !strings.Contains(body, `"expires_at":"`+auth.grant.ExpiresAt.Format(time.RFC3339Nano)+`"`) {
					t.Fatalf("response exceeds grant validity: %s", body)
				}
				covered, uncovered := `"declared_free_on_covered_hosts":1`, `"declared_free_without_coverage":0`
				if tc.name == "uncovered" {
					covered, uncovered = `"declared_free_on_covered_hosts":0`, `"declared_free_without_coverage":1`
				}
				for _, expected := range []string{`"kind":"SIGNED_INVENTORY_DECLARATION_COVERAGE"`, `"declared_devices":1`, covered, uncovered, `"physical_capacity_verified":false`} {
					if !strings.Contains(body, expected) {
						t.Fatalf("missing advisory view: %s", body)
					}
				}
			} else if strings.Contains(body, "declared_devices") {
				t.Fatalf("failed read exposed counts: %s", body)
			}
		})
	}
}
