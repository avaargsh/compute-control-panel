package pd

import (
	"slices"
	"time"
)

// DeviceAlias is a declared mapping, not proof of a device-plugin allocation.
// This narrow v1 contract covers whole GPUs exposed by BOTH sources. It does
// not establish an alias by parsing the resource name or native device ID.
type DeviceAlias struct {
	PhysicalUID, NodeUID         string
	Driver, Pool, Device         string
	ResourceName, PluginDeviceID string
}

type DeviceAliasClaim struct {
	Source          SourceMeta
	InventorySHA256 string
	Complete        bool
	Aliases         []DeviceAlias
}

// VerifiedDeviceAliases records an authenticated one-to-one identity join.
// It carries no capacity quantity, health or allocation authority.
type VerifiedDeviceAliases struct {
	aliases             []DeviceAlias
	digest              string
	inventoryDigest     string
	inventorySignerHash string
	observedAt          time.Time
	validUntil          time.Time
}

func (v VerifiedDeviceAliases) Aliases() []DeviceAlias { return slices.Clone(v.aliases) }
func (v VerifiedDeviceAliases) ContentDigest() string  { return v.digest }
func (v VerifiedDeviceAliases) ValidUntil() time.Time  { return v.validUntil }

func DeviceAliasSigningBytes(claim DeviceAliasClaim) ([]byte, error) {
	return signedPayload("ccp/gpu-device-aliases/v1\x00", claim)
}

// VerifyDeviceAliases requires a separately configured signer, exact inventory
// content and revision, and complete sorted one-to-one coverage. Unknown or
// mixed DRA-only/plugin-only inventory must not use this narrow contract.
// Native artifact collection and authority over the aliases remain external.
func VerifyDeviceAliases(now time.Time, inventory VerifiedInventory, claim DeviceAliasClaim, signature []byte, policy SourcePolicy) (VerifiedDeviceAliases, error) {
	fail := func() (VerifiedDeviceAliases, error) { return VerifiedDeviceAliases{}, ErrUnproven }
	i, s := inventory.source, claim.Source
	if now.IsZero() || inventory.digest == "" || inventory.signerHash == "" ||
		now.Before(time.UnixMilli(i.ObservedAtMillis)) || !now.Before(inventory.validUntil) ||
		!claim.Complete || len(claim.Aliases) == 0 || len(claim.Aliases) != len(inventory.devices) ||
		claim.InventorySHA256 != inventory.digest ||
		s.Scope != i.Scope || s.ProviderID != i.ProviderID || s.ClusterUID != i.ClusterUID ||
		s.PoolRevision != i.PoolRevision || s.TopologyRevision != i.TopologyRevision ||
		s.ObservedAtMillis < i.ObservedAtMillis || s.KeyID == i.KeyID || s.AdapterID == i.AdapterID ||
		hashBytes(policy.PublicKey) == inventory.signerHash {
		return fail()
	}
	claim.Aliases = slices.Clone(claim.Aliases)
	payload, err := DeviceAliasSigningBytes(claim)
	if err != nil || !validSource(now, s, policy, payload, signature) {
		return fail()
	}
	expires := earlier(inventory.validUntil, policy.ValidUntil)
	expires = earlier(expires, time.UnixMilli(s.ObservedAtMillis).Add(policy.MaxAge))
	if !now.Before(expires) {
		return fail()
	}
	seen := make(map[[2]string]bool, len(claim.Aliases))
	for idx, a := range claim.Aliases {
		g := inventory.devices[idx]
		for _, id := range []string{a.PhysicalUID, a.NodeUID, a.Driver, a.Pool, a.Device, a.ResourceName, a.PluginDeviceID} {
			if !validID(id) {
				return fail()
			}
		}
		// Do not permit one native device ID on a Node to be counted once
		// for each resource class. Ambiguity fails closed.
		key := [2]string{a.NodeUID, a.PluginDeviceID}
		if seen[key] || a.PhysicalUID != g.PhysicalUID || a.NodeUID != g.NodeUID ||
			a.Driver != g.Driver || a.Pool != g.Pool || a.Device != g.Device {
			return fail()
		}
		seen[key] = true
	}
	return VerifiedDeviceAliases{
		aliases: claim.Aliases, digest: hashBytes(payload),
		inventoryDigest: inventory.digest, inventorySignerHash: inventory.signerHash,
		observedAt: time.UnixMilli(s.ObservedAtMillis), validUntil: expires,
	}, nil
}
