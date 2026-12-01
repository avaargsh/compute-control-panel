package postgres

import (
	"context"
	"crypto/ed25519"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
)

// ReadPoolSourceAuthority resolves current grant and four independently
// provisioned signer policies in one restricted database statement. This
// returns no host coverage: a separate trusted Host resolver is required.
// It is an advisory read, never an allocation or release authorization.
func (r *PoolGrantReader) ReadPoolSourceAuthority(ctx context.Context, grant pd.PoolGrantSnapshot) (pd.InventoryPoolAuthority, error) {
	deny := func() (pd.InventoryPoolAuthority, error) { return pd.InventoryPoolAuthority{}, ErrPoolGrantDenied }
	b := pd.InventoryPoolBinding{Scope: grant.Fence.Scope, ProviderID: grant.Fence.ProviderID, ClusterUID: grant.Fence.ClusterUID}
	if r == nil || r.db == nil || ctx == nil || ctx.Err() != nil || !grant.ValidFor(b) {
		return deny()
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT grant_id,project_version,pool_version,provider_version,pool_revision,topology_revision,
		       cluster_scope,observed_at,expires_at,service_name,
		       source_role,key_id,adapter_id,public_key,valid_from,valid_until,maximum_age_seconds
		FROM public.compute_pool_source_authority($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
	`, grant.Subject, b.Scope.Tenant, b.Scope.Project, b.Scope.Pool, b.ProviderID, b.ClusterUID,
		b.Scope.Model, b.Scope.GPU, b.Scope.Shape, b.Scope.Fabric, grant.GrantID)
	if err != nil {
		return deny()
	}
	defer rows.Close()
	var result pd.InventoryPoolAuthority
	slots := map[string]*pd.SourcePolicy{
		"INVENTORY": &result.Policies.Inventory,
		"ALIASES":   &result.Policies.Aliases,
		"HEALTH":    &result.Policies.Health,
		"OCCUPANCY": &result.Policies.Occupancy,
	}
	seen := make(map[string]bool, 4)
	adapters := make(map[string]bool, 4)
	keys := make(map[string]bool, 4)
	for rows.Next() {
		current := pd.PoolGrantSnapshot{Subject: grant.Subject}
		var poolRevision, topologyRevision int64
		var role string
		var age int
		var policy pd.SourcePolicy
		if err := rows.Scan(&current.GrantID, &current.ProjectVersion, &current.PoolVersion, &current.ProviderVersion,
			&poolRevision, &topologyRevision, &current.ClusterScope, &current.ObservedAt, &current.ExpiresAt, &current.Service,
			&role, &policy.KeyID, &policy.AdapterID, &policy.PublicKey, &policy.ValidFrom, &policy.ValidUntil, &age); err != nil {
			return deny()
		}
		if poolRevision <= 0 || topologyRevision <= 0 {
			return deny()
		}
		current.Fence = pd.InventoryRevisionFence{Scope: b.Scope, ProviderID: b.ProviderID, ClusterUID: b.ClusterUID,
			PoolRevision: uint64(poolRevision), TopologyRevision: uint64(topologyRevision)}
		if !current.ValidFor(b) || !grant.SameGrant(current) ||
			(!result.ObservedAt.IsZero() && !result.ObservedAt.Equal(current.ObservedAt)) {
			return deny()
		}
		slot, ok := slots[role]
		if !ok || seen[role] || adapters[policy.AdapterID] || keys[policy.KeyID] ||
			!providerRegistryLabel(policy.KeyID) || !providerRegistryLabel(policy.AdapterID) ||
			len(policy.PublicKey) != ed25519.PublicKeySize || age < 1 || age > 3600 ||
			current.ObservedAt.Before(policy.ValidFrom) || !current.ObservedAt.Before(policy.ValidUntil) {
			return deny()
		}
		policy.Scope, policy.ProviderID, policy.ClusterUID = b.Scope, b.ProviderID, b.ClusterUID
		policy.MaxAge = time.Duration(age) * time.Second
		policy.PublicKey = append(ed25519.PublicKey(nil), policy.PublicKey...)
		*slot = policy
		seen[role], adapters[policy.AdapterID], keys[policy.KeyID] = true, true, true
		result.ObservedAt = current.ObservedAt.UTC()
	}
	if rows.Err() != nil || ctx.Err() != nil || len(seen) != len(slots) {
		return deny()
	}
	result.Fence, result.Revision, result.ProviderVersion, result.Registered = grant.Fence, grant.GrantID, grant.ProviderVersion, true
	return result, nil
}
