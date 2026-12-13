package pd

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

// The read callbacks represent independently authenticated, restricted
// deployment readers. Neither an enrolled Host nor a receipt grants a
// consumer project access on its own.
func TestReadPoolHostInventoryAuthorityBracket(t *testing.T) {
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	binding := InventoryPoolBinding{
		Scope:      Scope{Tenant: "tenant-a", Project: "project-a", Pool: "pool-a", Model: "model-a", GPU: "gpu-a", Shape: "shape-a", Fabric: "fabric-a"},
		ProviderID: "provider-a", ClusterUID: "cluster-uid-a",
	}
	fence := InventoryRevisionFence{Scope: binding.Scope, ProviderID: binding.ProviderID, ClusterUID: binding.ClusterUID, PoolRevision: 1, TopologyRevision: 1}
	grant := PoolGrantSnapshot{
		GrantID: "grant-a", ClusterScope: "cluster-a", Subject: "spiffe://fixture/reader", Service: "reader",
		ProjectVersion: 1, PoolVersion: 1, ProviderVersion: 1, Fence: fence,
		ObservedAt: now, ExpiresAt: now.Add(4 * time.Second),
	}
	scope := hostidentity.ObservationScope{TenantID: binding.Scope.Tenant, HostID: "host-a", ProviderID: binding.ProviderID, ClusterScope: grant.ClusterScope, NodeUID: "node-a"}
	receipt := func(at time.Time, seq int64) hostidentity.HostLivenessReceipt {
		t.Helper()
		h := hostidentity.HeartbeatObservation{
			Scope: scope, Epoch: 1, Sequence: seq, ObservedAt: at.Add(-2 * time.Millisecond),
			LastRecordedAt: now.Add(-time.Second),
			Freshness:      hostidentity.HeartbeatFreshness{State: hostidentity.HeartbeatFresh, ExpiresAt: now.Add(10 * time.Second)},
		}
		l := hostidentity.NodeLeaseEvidence{
			Scope: scope, ObservedAt: at.Add(-time.Millisecond), ExpiresAt: now.Add(10 * time.Second),
			NodeResourceVersion: "1", LeaseUID: "lease-a", LeaseResourceVersion: "2", Fresh: true,
		}
		reads := 0
		got, err := hostidentity.ObserveHostLiveness(context.Background(), scope, func(context.Context) (hostidentity.HeartbeatObservation, error) {
			reads++
			if reads == 2 {
				h.ObservedAt = at
			}
			return h, nil
		}, func(context.Context) (hostidentity.NodeLeaseEvidence, error) { return l, nil }, 10*time.Second)
		r, ok := got.Receipt()
		if err != nil || !ok {
			t.Fatalf("fixture receipt unavailable: %v", err)
		}
		return r
	}
	firstAt := now.Add(time.Second)
	secondAt := now.Add(2 * time.Second)
	first := receipt(firstAt, 1)
	second := receipt(secondAt, 1)
	for _, tc := range []struct {
		name                                     string
		changeGrant                              func(*PoolGrantSnapshot)
		changeAuthority                          func(*InventoryPoolHostAuthority)
		denyInitial, denyFinal, empty, cancelled bool
		fail                                     bool
	}{
		{name: "stable authorized route"},
		{name: "authorized empty routes", empty: true},
		{name: "initial grant denied", denyInitial: true, fail: true},
		{name: "grant revoked on final read", denyFinal: true, fail: true},
		{name: "grant replacement", changeGrant: func(g *PoolGrantSnapshot) { g.GrantID = "different" }, fail: true},
		{name: "grant expiry", changeGrant: func(g *PoolGrantSnapshot) { g.ObservedAt = g.ExpiresAt }, fail: true},
		{name: "grant revision changed", changeGrant: func(g *PoolGrantSnapshot) { g.ProjectVersion++ }, fail: true},
		{name: "provider draining", changeAuthority: func(a *InventoryPoolHostAuthority) { a.Authority.Registered = false }, fail: true},
		{name: "authority revision changed", changeAuthority: func(a *InventoryPoolHostAuthority) { a.Authority.Revision = "changed" }, fail: true},
		{name: "route removed", changeAuthority: func(a *InventoryPoolHostAuthority) { a.Hosts = nil }, fail: true},
		{name: "duplicate route", changeAuthority: func(a *InventoryPoolHostAuthority) { a.Hosts = append(a.Hosts, a.Hosts[0]) }, fail: true},
		{name: "foreign project", changeAuthority: func(a *InventoryPoolHostAuthority) { a.Hosts[0].Route.Pool.Scope.Project = "foreign" }, fail: true},
		{name: "foreign physical cluster", changeAuthority: func(a *InventoryPoolHostAuthority) { a.Hosts[0].Route.Pool.ClusterUID = "foreign" }, fail: true},
		{name: "foreign cluster scope", changeAuthority: func(a *InventoryPoolHostAuthority) { a.Hosts[0].Route.Host.ClusterScope = "foreign" }, fail: true},
		{name: "changed heartbeat", changeAuthority: func(a *InventoryPoolHostAuthority) { a.Hosts[0].Receipt = receipt(secondAt, 2) }, fail: true},
		{name: "raw coverage injection", changeAuthority: func(a *InventoryPoolHostAuthority) { a.Authority.Hosts = []HostCoverage{{NodeUID: "unverified"}} }, fail: true},
		{name: "cancelled before reading", cancelled: true, fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			calls := ""
			grantReads, authorityReads := 0, 0
			readGrant := func(_ context.Context, target InventoryPoolBinding) (PoolGrantSnapshot, error) {
				calls += "G"
				grantReads++
				if target != binding {
					t.Fatal("foreign binding passed to grant reader")
				}
				if (grantReads == 1 && tc.denyInitial) || (grantReads == 2 && tc.denyFinal) {
					return PoolGrantSnapshot{}, errors.New("restricted grant denied")
				}
				g := grant
				if grantReads == 2 {
					g.ObservedAt = now.Add(3 * time.Second)
					if tc.changeGrant != nil {
						tc.changeGrant(&g)
					}
				}
				return g, nil
			}
			resolve := func(_ context.Context, g PoolGrantSnapshot) (InventoryPoolHostAuthority, error) {
				calls += "A"
				authorityReads++
				if !grant.SameGrant(g) {
					t.Fatal("unexpected grant passed to host resolver")
				}
				a := InventoryPoolHostAuthority{
					Authority: InventoryPoolAuthority{Fence: fence, Revision: "authority-a", ProviderVersion: 1, Registered: true, ObservedAt: firstAt},
				}
				if !tc.empty {
					a.Hosts = []PoolHostObservation{{Route: PoolHostRoute{Pool: binding, Host: scope}, Receipt: first}}
				}
				if authorityReads == 2 {
					a.Authority.ObservedAt = secondAt
					if !tc.empty {
						a.Hosts[0].Receipt = second
					}
					if tc.changeAuthority != nil {
						tc.changeAuthority(&a)
					}
				}
				return a, nil
			}
			got, err := ReadPoolHostInventory(ctx, binding, readGrant, resolve, 10*time.Second)
			if tc.fail {
				if err == nil || got != nil {
					t.Fatal("unproven inventory read returned evidence")
				}
				if tc.denyInitial && calls != "G" {
					t.Fatalf("denied grant read host sources: %q", calls)
				}
				if tc.cancelled && calls != "" {
					t.Fatalf("cancelled read invoked sources: %q", calls)
				}
				return
			}
			if err != nil || calls != "GAAG" || got == nil {
				t.Fatalf("authorized bracket failed: calls=%q err=%v", calls, err)
			}
			if tc.empty {
				if len(got) != 0 {
					t.Fatal("empty authorized routes invented host evidence")
				}
				return
			}
			if len(got) != 1 || got[0].HostID != scope.HostID || got[0].NodeUID != scope.NodeUID ||
				!got[0].ObservedAt.Equal(firstAt) || !got[0].ExpiresAt.Equal(grant.ExpiresAt) {
				t.Fatal("projection did not preserve initial observation or grant deadline")
			}
		})
	}
}
