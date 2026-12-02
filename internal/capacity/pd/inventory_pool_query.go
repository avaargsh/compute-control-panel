package pd

import "time"

// InventoryPoolEvidence is untrusted signed content. It is not a receipt or
// an authority for the current Provider, scope, signing keys or revisions.
type InventoryPoolEvidence struct {
	Inventory          InventoryClaim
	InventorySignature []byte
	Aliases            DeviceAliasClaim
	AliasSignature     []byte
	DeviceStates       []DeviceStateArtifacts
}

// InventoryPoolPolicies must be resolved from independently trusted current
// source configuration, never decoded from the evidence request.
type InventoryPoolPolicies struct {
	Inventory, Aliases, Health, Occupancy SourcePolicy
}

// VerifyInventoryPoolView composes the existing verifiers without caching
// receipts across queries. The caller must independently resolve the current
// revision fence, signer authorization and scoped host coverage, and recheck
// revocation/current authority before publishing a result. This is advisory
// signed-declaration coverage, not physical capacity or allocation authority.
func VerifyInventoryPoolView(now time.Time, evidence InventoryPoolEvidence, policies InventoryPoolPolicies, fence InventoryRevisionFence, hosts []HostCoverage) (InventoryPoolView, error) {
	fail := func() (InventoryPoolView, error) { return InventoryPoolView{}, ErrUnproven }
	if now.IsZero() || !validScope(fence.Scope) || !validID(fence.ProviderID) || !validID(fence.ClusterUID) ||
		fence.PoolRevision == 0 || fence.TopologyRevision == 0 {
		return fail()
	}
	// Reject a cross-scope or stale revision before expensive signature work.
	matches := func(s SourceMeta) bool {
		return s.Scope == fence.Scope && s.ProviderID == fence.ProviderID && s.ClusterUID == fence.ClusterUID &&
			s.PoolRevision == fence.PoolRevision && s.TopologyRevision == fence.TopologyRevision
	}
	if !matches(evidence.Inventory.Source) || !matches(evidence.Aliases.Source) {
		return fail()
	}
	for _, policy := range []SourcePolicy{policies.Inventory, policies.Aliases, policies.Health, policies.Occupancy} {
		if policy.Scope != fence.Scope || policy.ProviderID != fence.ProviderID || policy.ClusterUID != fence.ClusterUID {
			return fail()
		}
	}
	inventory, err := VerifyInventory(now, evidence.Inventory, evidence.InventorySignature, policies.Inventory)
	if err != nil {
		return fail()
	}
	aliases, err := VerifyDeviceAliases(now, inventory, evidence.Aliases, evidence.AliasSignature, policies.Aliases)
	if err != nil {
		return fail()
	}
	state, err := VerifyDeviceStateArtifacts(now, inventory, evidence.DeviceStates, policies.Health, policies.Occupancy)
	if err != nil {
		return fail()
	}
	return ProjectInventoryPoolView(now, inventory, aliases, state, fence, hosts)
}
