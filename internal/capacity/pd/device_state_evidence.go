package pd

import "time"

// DeviceArtifactIdentity binds a normalized source observation to the
// inventory's exact physical identity and current scheduler-side mapping.
type DeviceArtifactIdentity struct {
	PhysicalUID, NodeUID           string
	Driver, Pool, Device           string
	SliceUID, SliceResourceVersion string
}

func deviceArtifactIdentity(g PhysicalGPU) DeviceArtifactIdentity {
	return DeviceArtifactIdentity{
		PhysicalUID: g.PhysicalUID, NodeUID: g.NodeUID,
		Driver: g.Driver, Pool: g.Pool, Device: g.Device,
		SliceUID: g.SliceUID, SliceResourceVersion: g.SliceResourceVersion,
	}
}

type DeviceHealthArtifact struct {
	Source  SourceMeta
	Device  DeviceArtifactIdentity
	Healthy bool
}

type DeviceOccupancyArtifact struct {
	Source SourceMeta
	Device DeviceArtifactIdentity
	State  string
}

// DeviceStateArtifacts contains normalized signed source content, not raw
// NVML or PodResources measurements. Native collection and its trust
// boundary must be established separately.
type DeviceStateArtifacts struct {
	Health                              DeviceHealthArtifact
	Occupancy                           DeviceOccupancyArtifact
	HealthSignature, OccupancySignature []byte
}

type VerifiedDeviceStateArtifacts struct {
	digest              string
	inventoryDigest     string
	inventorySignerHash string
	validUntil          time.Time
}

func (v VerifiedDeviceStateArtifacts) ContentDigest() string { return v.digest }
func (v VerifiedDeviceStateArtifacts) ValidUntil() time.Time { return v.validUntil }

func DeviceHealthSigningBytes(a DeviceHealthArtifact) ([]byte, error) {
	return signedPayload("ccp/gpu-health/v1\x00", a)
}

func DeviceOccupancySigningBytes(a DeviceOccupancyArtifact) ([]byte, error) {
	return signedPayload("ccp/gpu-occupancy/v1\x00", a)
}

// VerifyDeviceStateArtifacts checks every referenced health and occupancy
// artifact against the exact signed inventory. The independently authorized
// sources must precede or coincide with the inventory's observation time.
// A matching receipt proves consistency of signed normalized declarations;
// it grants neither physical capacity nor allocation/release authority.
func VerifyDeviceStateArtifacts(now time.Time, inventory VerifiedInventory, artifacts []DeviceStateArtifacts, health, occupancy SourcePolicy) (VerifiedDeviceStateArtifacts, error) {
	fail := func() (VerifiedDeviceStateArtifacts, error) { return VerifiedDeviceStateArtifacts{}, ErrUnproven }
	i := inventory.source
	hk, ock := hashBytes(health.PublicKey), hashBytes(occupancy.PublicKey)
	if now.IsZero() || inventory.digest == "" || inventory.signerHash == "" ||
		now.Before(time.UnixMilli(i.ObservedAtMillis)) || !now.Before(inventory.validUntil) ||
		len(artifacts) == 0 || len(artifacts) != len(inventory.devices) ||
		hk == ock || hk == inventory.signerHash || ock == inventory.signerHash ||
		health.KeyID == occupancy.KeyID || health.AdapterID == occupancy.AdapterID ||
		health.KeyID == i.KeyID || occupancy.KeyID == i.KeyID ||
		health.AdapterID == i.AdapterID || occupancy.AdapterID == i.AdapterID {
		return fail()
	}
	expires := earlier(inventory.validUntil, earlier(health.ValidUntil, occupancy.ValidUntil))
	matchesInventory := func(s SourceMeta) bool {
		return s.Scope == i.Scope && s.ProviderID == i.ProviderID && s.ClusterUID == i.ClusterUID &&
			s.PoolRevision == i.PoolRevision && s.TopologyRevision == i.TopologyRevision &&
			s.ObservedAtMillis <= i.ObservedAtMillis
	}
	for idx, a := range artifacts {
		g := inventory.devices[idx]
		id := deviceArtifactIdentity(g)
		h, o := a.Health, a.Occupancy
		if h.Device != id || o.Device != id || h.Healthy != g.Healthy || o.State != g.State ||
			!matchesInventory(h.Source) || !matchesInventory(o.Source) {
			return fail()
		}
		hb, err := DeviceHealthSigningBytes(h)
		if err != nil || hashBytes(hb) != g.HealthSHA256 || !validSource(now, h.Source, health, hb, a.HealthSignature) {
			return fail()
		}
		ob, err := DeviceOccupancySigningBytes(o)
		if err != nil || hashBytes(ob) != g.OccupancySHA256 || !validSource(now, o.Source, occupancy, ob, a.OccupancySignature) {
			return fail()
		}
		expires = earlier(expires, time.UnixMilli(h.Source.ObservedAtMillis).Add(health.MaxAge))
		expires = earlier(expires, time.UnixMilli(o.Source.ObservedAtMillis).Add(occupancy.MaxAge))
	}
	if !now.Before(expires) {
		return fail()
	}
	payload, err := signedPayload("ccp/gpu-device-state-receipt/v1\x00", struct {
		Inventory, InventorySigner, HealthSigner, OccupancySigner string
	}{inventory.digest, inventory.signerHash, hk, ock})
	if err != nil {
		return fail()
	}
	return VerifiedDeviceStateArtifacts{
		digest: hashBytes(payload), inventoryDigest: inventory.digest,
		inventorySignerHash: inventory.signerHash, validUntil: expires,
	}, nil
}
