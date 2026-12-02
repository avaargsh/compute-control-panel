package pd

import (
	"testing"
	"time"
)

func TestProjectInventoryHostCoverage(t *testing.T) {
	now, d, _, _, _, _ := fixture(t)
	e, p, _, _ := topologyFixture(t, now, d.Scope)
	v, err := VerifyInventory(now, e.Inventory, e.InventorySignature, p.Inventory)
	if err != nil {
		t.Fatal(err)
	}
	fence := InventoryRevisionFence{
		Scope: d.Scope, ProviderID: e.Inventory.Source.ProviderID, ClusterUID: e.Inventory.Source.ClusterUID,
		PoolRevision: 7, TopologyRevision: 9,
	}
	a := HostCoverage{
		Tenant: d.Scope.Tenant, Project: d.Scope.Project, ProviderID: fence.ProviderID, ClusterUID: fence.ClusterUID,
		NodeUID: "node-a", ObservedAt: now.Add(-time.Second), ExpiresAt: now.Add(5 * time.Second),
	}
	b := a
	b.NodeUID, b.ExpiresAt = "node-b", now.Add(3*time.Second)
	for _, tc := range []struct {
		name     string
		change   func(*InventoryRevisionFence, *[]HostCoverage, *time.Time)
		covered  int
		excluded int
		fail     bool
	}{
		{name: "both hosts current", covered: 3},
		{name: "missing host", covered: 2, excluded: 1, change: func(_ *InventoryRevisionFence, hosts *[]HostCoverage, _ *time.Time) {
			*hosts = (*hosts)[:1]
		}},
		{name: "expired host at boundary", covered: 2, excluded: 1, change: func(_ *InventoryRevisionFence, hosts *[]HostCoverage, n *time.Time) {
			(*hosts)[1].ExpiresAt = *n
		}},
		{name: "future host observation", covered: 2, excluded: 1, change: func(_ *InventoryRevisionFence, hosts *[]HostCoverage, n *time.Time) {
			(*hosts)[1].ObservedAt = n.Add(time.Nanosecond)
		}},
		{name: "foreign provider", fail: true, change: func(_ *InventoryRevisionFence, hosts *[]HostCoverage, _ *time.Time) {
			(*hosts)[1].ProviderID = "foreign"
		}},
		{name: "foreign cluster", fail: true, change: func(_ *InventoryRevisionFence, hosts *[]HostCoverage, _ *time.Time) {
			(*hosts)[1].ClusterUID = "foreign"
		}},
		{name: "foreign tenant", fail: true, change: func(_ *InventoryRevisionFence, hosts *[]HostCoverage, _ *time.Time) {
			(*hosts)[1].Tenant = "foreign"
		}},
		{name: "duplicate node", fail: true, change: func(_ *InventoryRevisionFence, hosts *[]HostCoverage, _ *time.Time) {
			*hosts = append(*hosts, (*hosts)[0])
		}},
		{name: "successor node UID", covered: 2, excluded: 1, change: func(_ *InventoryRevisionFence, hosts *[]HostCoverage, _ *time.Time) {
			(*hosts)[1].NodeUID = "successor"
		}},
		{name: "pool revision changed", fail: true, change: func(f *InventoryRevisionFence, _ *[]HostCoverage, _ *time.Time) {
			f.PoolRevision++
		}},
		{name: "inventory expiry", fail: true, change: func(_ *InventoryRevisionFence, _ *[]HostCoverage, n *time.Time) {
			*n = v.ValidUntil()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, hosts, n := fence, []HostCoverage{a, b}, now
			if tc.change != nil {
				tc.change(&f, &hosts, &n)
			}
			got, err := ProjectInventoryHostCoverage(n, v, f, hosts)
			if tc.fail {
				if err == nil || got != (InventoryHostCoverage{}) {
					t.Fatalf("unproven scope/revision accepted: %+v err=%v", got, err)
				}
				return
			}
			if err != nil || got.DeclaredFreeOnCoveredHosts != tc.covered ||
				got.DeclaredFreeWithoutCoverage != tc.excluded || got.DeclaredNonFree != 1 ||
				got.PhysicalCapacityVerified {
				t.Fatalf("unexpected advisory projection: %+v err=%v", got, err)
			}
			if tc.name == "both hosts current" && !got.ExpiresAt.Equal(b.ExpiresAt) {
				t.Fatalf("projection outlived host evidence: %+v", got)
			}
		})
	}
}
