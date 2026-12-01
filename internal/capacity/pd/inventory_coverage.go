package pd

import "time"

// InventoryRevisionFence is resolved independently from current trusted
// Provider/pool authority, not copied from an incoming inventory claim.
type InventoryRevisionFence struct {
	Scope                          Scope
	ProviderID, ClusterUID         string
	PoolRevision, TopologyRevision uint64
}

// HostCoverage is an adapter contract for independently corroborated,
// authorized host observations, not a self-authenticating assertion.
// Only a trusted host-liveness adapter may construct it. It must resolve the
// Provider-to-cluster UID mapping independently; aliases and Node names are
// not identity. Missing, expired or uncertain host evidence is excluded.
type HostCoverage struct {
	Tenant, Project, ProviderID, ClusterUID, NodeUID string
	ObservedAt, ExpiresAt                            time.Time
}

// InventoryHostCoverage describes coverage of signed device declarations,
// not measured free capacity. It never grants admission or allocation,
// removes an existing reservation, or finalizes release/cost.
type InventoryHostCoverage struct {
	DeclaredFreeOnCoveredHosts  int
	DeclaredFreeWithoutCoverage int
	DeclaredNonFree             int
	ExpiresAt                   time.Time
	PhysicalCapacityVerified    bool
}

// ProjectInventoryHostCoverage requires a valid inventory receipt, the
// independently current revision fence and trusted scoped host evidence.
// No Fabric or GPU occupancy proof is inferred from host liveness.
func ProjectInventoryHostCoverage(now time.Time, inventory VerifiedInventory, fence InventoryRevisionFence, hosts []HostCoverage) (InventoryHostCoverage, error) {
	fail := func() (InventoryHostCoverage, error) {
		return InventoryHostCoverage{}, ErrUnproven
	}
	s := inventory.source
	if now.IsZero() || inventory.digest == "" || len(inventory.devices) == 0 ||
		now.Before(time.UnixMilli(s.ObservedAtMillis)) || !now.Before(inventory.validUntil) ||
		!validScope(fence.Scope) || !validID(fence.ProviderID) || !validID(fence.ClusterUID) ||
		fence.PoolRevision == 0 || fence.TopologyRevision == 0 ||
		s.Scope != fence.Scope || s.ProviderID != fence.ProviderID || s.ClusterUID != fence.ClusterUID ||
		s.PoolRevision != fence.PoolRevision || s.TopologyRevision != fence.TopologyRevision || len(hosts) > 65536 {
		return fail()
	}
	byNode := make(map[string]HostCoverage, len(hosts))
	for _, h := range hosts {
		if h.Tenant != fence.Scope.Tenant || h.Project != fence.Scope.Project ||
			h.ProviderID != fence.ProviderID || h.ClusterUID != fence.ClusterUID ||
			!validID(h.NodeUID) {
			return fail()
		}
		if _, exists := byNode[h.NodeUID]; exists {
			return fail()
		}
		byNode[h.NodeUID] = h
	}
	out := InventoryHostCoverage{ExpiresAt: inventory.validUntil}
	for _, gpu := range inventory.devices {
		if gpu.State != "FREE" {
			out.DeclaredNonFree++
			continue
		}
		h, found := byNode[gpu.NodeUID]
		if !found || h.ObservedAt.IsZero() || h.ObservedAt.After(now) ||
			!h.ObservedAt.Before(h.ExpiresAt) || !now.Before(h.ExpiresAt) {
			out.DeclaredFreeWithoutCoverage++
			continue
		}
		out.DeclaredFreeOnCoveredHosts++
		out.ExpiresAt = earlier(out.ExpiresAt, h.ExpiresAt)
	}
	return out, nil
}
