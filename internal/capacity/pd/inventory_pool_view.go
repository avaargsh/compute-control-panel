package pd

import "time"

// InventoryPoolView is a point-in-time read-only advisory projection for
// dual-exposed whole GPUs. DeclaredDevices counts physical identities once.
// The coverage projection does not prove physical availability or authorize
// admission, reservation, release or billing. Recheck source authority and
// current revisions before reuse; expiry alone is not a revocation fence.
type InventoryPoolView struct {
	DeclaredDevices   int
	InventoryDigest   string
	AliasDigest       string
	DeviceStateDigest string
	Coverage          InventoryHostCoverage
}

// ProjectInventoryPoolView requires the exact inventory receipt used to
// verify the aliases and device state, including its signing identity. It does not combine
// totals from independent sources or adopt a different inventory revision.
func ProjectInventoryPoolView(now time.Time, inventory VerifiedInventory, aliases VerifiedDeviceAliases, state VerifiedDeviceStateArtifacts, fence InventoryRevisionFence, hosts []HostCoverage) (InventoryPoolView, error) {
	if now.IsZero() || aliases.digest == "" || aliases.inventoryDigest != inventory.digest ||
		aliases.inventorySignerHash != inventory.signerHash ||
		len(aliases.aliases) != len(inventory.devices) ||
		aliases.observedAt.IsZero() || now.Before(aliases.observedAt) ||
		!now.Before(aliases.validUntil) || state.digest == "" ||
		state.inventoryDigest != inventory.digest || state.inventorySignerHash != inventory.signerHash ||
		!now.Before(state.validUntil) {
		return InventoryPoolView{}, ErrUnproven
	}
	coverage, err := ProjectInventoryHostCoverage(now, inventory, fence, hosts)
	if err != nil {
		return InventoryPoolView{}, err
	}
	coverage.ExpiresAt = earlier(coverage.ExpiresAt, earlier(aliases.validUntil, state.validUntil))
	return InventoryPoolView{
		DeclaredDevices: len(inventory.devices), InventoryDigest: inventory.digest,
		AliasDigest: aliases.digest, DeviceStateDigest: state.digest, Coverage: coverage,
	}, nil
}
