package pd

import (
	"slices"
	"sort"
	"time"
)

// VerifiedInventory is a read-only receipt of a signed, complete whole-device
// inventory declaration. Its zero value is invalid. It is not proof of raw
// health/occupancy artifacts, physical availability, admission or release.
type VerifiedInventory struct {
	source     SourceMeta
	devices    []PhysicalGPU
	digest     string
	signerHash string
	validUntil time.Time
	topology   Topology
}

func (v VerifiedInventory) Source() SourceMeta     { return v.source }
func (v VerifiedInventory) Devices() []PhysicalGPU { return slices.Clone(v.devices) }
func (v VerifiedInventory) ContentDigest() string  { return v.digest }
func (v VerifiedInventory) ValidUntil() time.Time  { return v.validUntil }

// VerifyInventory uses the existing PD inventory signing format and shared
// source policy, without requiring a fabric measurement. A caller must obtain
// policy and current source revisions from independent trusted configuration.
// The signed source's completeness/health claims are not hardware evidence.
func VerifyInventory(now time.Time, i InventoryClaim, signature []byte, policy SourcePolicy) (VerifiedInventory, error) {
	fail := func() (VerifiedInventory, error) { return VerifiedInventory{}, ErrUnproven }
	if now.IsZero() || !i.Complete || len(i.Devices) == 0 || len(i.Devices) > 65536 {
		return fail()
	}
	i.Devices = slices.Clone(i.Devices)
	payload, err := InventorySigningBytes(i)
	if err != nil || !validSource(now, i.Source, policy, payload, signature) {
		return fail()
	}
	expires := earlier(policy.ValidUntil, time.UnixMilli(i.Source.ObservedAtMillis).Add(policy.MaxAge))
	if !now.Before(expires) {
		return fail()
	}
	t := Topology{Scope: i.Source.Scope, PoolRevision: i.Source.PoolRevision, TopologyRevision: i.Source.TopologyRevision, ObservedAtMillis: i.Source.ObservedAtMillis}
	physical := map[string]bool{}
	addresses := map[[3]string]bool{}
	islands := map[string]int{}
	nodes := map[string]string{}
	slicesSeen := map[string][2]string{}
	last := ""
	for _, g := range i.Devices {
		for _, id := range []string{g.PhysicalUID, g.Driver, g.Pool, g.Device, g.SliceUID, g.SliceResourceVersion, g.NodeUID, g.IslandID} {
			if !validID(id) {
				return fail()
			}
		}
		address := [3]string{g.Driver, g.Pool, g.Device}
		sliceIdentity := [2]string{g.SliceResourceVersion, g.NodeUID}
		if g.PhysicalUID <= last || physical[g.PhysicalUID] || addresses[address] || !g.WholeDevice || !digest(g.OccupancySHA256) || !digest(g.HealthSHA256) || !digest(g.ConnectivitySHA256) {
			return fail()
		}
		last = g.PhysicalUID
		physical[g.PhysicalUID], addresses[address] = true, true
		if old, ok := nodes[g.IslandID]; ok && old != g.NodeUID {
			return fail()
		}
		if old, ok := slicesSeen[g.SliceUID]; ok && old != sliceIdentity {
			return fail()
		}
		nodes[g.IslandID], slicesSeen[g.SliceUID] = g.NodeUID, sliceIdentity
		if _, ok := islands[g.IslandID]; !ok {
			islands[g.IslandID] = 0
		}
		switch g.State {
		case "FREE":
			if !g.Healthy {
				return fail()
			}
			islands[g.IslandID]++
			t.FreeGPUs++
		case "RESERVED", "ACTIVE", "DRAINING", "UNKNOWN", "UNHEALTHY":
			// No capacity from an uncertain or unavailable device.
		default:
			return fail()
		}
	}
	if len(islands) > 1024 {
		return fail()
	}
	var ids []string
	for id := range islands {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		t.Islands = append(t.Islands, Island{ID: id, FreeGPUs: islands[id]})
		t.MaxGPUsPerReplica = max(t.MaxGPUsPerReplica, islands[id])
	}
	return VerifiedInventory{source: i.Source, devices: i.Devices, digest: hashBytes(payload), signerHash: hashBytes(policy.PublicKey), validUntil: expires, topology: t}, nil
}
