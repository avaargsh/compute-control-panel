package pd

import "time"

// PoolGrantSnapshot is an independently authorized database grant, not
// signed GPU evidence or an allocation permit. Only trusted readers create it.
type PoolGrantSnapshot struct {
	GrantID, ClusterScope                        string
	Subject, Service                             string
	ProjectVersion, PoolVersion, ProviderVersion int64
	Fence                                        InventoryRevisionFence
	ObservedAt, ExpiresAt                        time.Time
}

func (g PoolGrantSnapshot) ValidFor(b InventoryPoolBinding) bool {
	return b.Valid() && validID(g.GrantID) && validID(g.ClusterScope) &&
		validID(g.Subject) && validID(g.Service) && g.ProjectVersion > 0 &&
		g.PoolVersion > 0 && g.ProviderVersion > 0 &&
		g.Fence.Scope == b.Scope && g.Fence.ProviderID == b.ProviderID &&
		g.Fence.ClusterUID == b.ClusterUID && g.Fence.PoolRevision > 0 &&
		g.Fence.TopologyRevision > 0 && !g.ObservedAt.IsZero() &&
		g.ObservedAt.Before(g.ExpiresAt)
}

// SameGrant rejects replacement and lifetime changes rather than allowing
// an in-flight read to switch to a newer authorization. Observations may
// advance, but not go backwards or outlive the initial grant.
func (g PoolGrantSnapshot) SameGrant(next PoolGrantSnapshot) bool {
	return g.GrantID == next.GrantID && g.ClusterScope == next.ClusterScope &&
		g.Subject == next.Subject && g.Service == next.Service &&
		g.ProjectVersion == next.ProjectVersion && g.PoolVersion == next.PoolVersion &&
		g.ProviderVersion == next.ProviderVersion && g.Fence == next.Fence &&
		g.ExpiresAt.Equal(next.ExpiresAt) && !next.ObservedAt.Before(g.ObservedAt) &&
		next.ObservedAt.Before(g.ExpiresAt)
}
