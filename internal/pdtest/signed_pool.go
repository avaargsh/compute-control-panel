// Package pdtest contains signed synthetic inventory fixtures for tests only.
package pdtest

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
)

// SignedPool constructs synthetic device evidence using real signing functions.
// It does not grant access to a real provider or attest physical GPUs.
func SignedPool(t testing.TB, now time.Time, binding pd.InventoryPoolBinding, nodeUID string) (pd.InventoryPoolAuthority, pd.InventoryPoolEvidence) {
	t.Helper()
	return SignedPoolAtRevision(t, now, pd.InventoryRevisionFence{Scope: binding.Scope, ProviderID: binding.ProviderID, ClusterUID: binding.ClusterUID, PoolRevision: 1, TopologyRevision: 1}, nodeUID)
}

// SignedPoolAtRevision signs the same synthetic fixture at an explicit revision.
func SignedPoolAtRevision(t testing.TB, now time.Time, fence pd.InventoryRevisionFence, nodeUID string) (pd.InventoryPoolAuthority, pd.InventoryPoolEvidence) {
	t.Helper()
	binding := pd.InventoryPoolBinding{Scope: fence.Scope, ProviderID: fence.ProviderID, ClusterUID: fence.ClusterUID}
	if !binding.Valid() || nodeUID == "" || fence.PoolRevision == 0 || fence.TopologyRevision == 0 {
		t.Fatal("invalid signed pool fixture binding")
	}
	makeSource := func(name string) (pd.SourceMeta, pd.SourcePolicy, ed25519.PrivateKey) {
		pub, key, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		meta := pd.SourceMeta{
			Scope: binding.Scope, ProviderID: binding.ProviderID, ClusterUID: binding.ClusterUID,
			KeyID: name + "-key", AdapterID: name + "-adapter", PoolRevision: fence.PoolRevision, TopologyRevision: fence.TopologyRevision,
			ObservedAtMillis: now.UnixMilli(),
		}
		policy := pd.SourcePolicy{
			Scope: meta.Scope, ProviderID: meta.ProviderID, ClusterUID: meta.ClusterUID,
			KeyID: meta.KeyID, AdapterID: meta.AdapterID, PublicKey: pub,
			ValidFrom: now.Add(-time.Minute), ValidUntil: now.Add(time.Minute), MaxAge: time.Minute,
		}
		return meta, policy, key
	}
	im, ip, ik := makeSource("inventory")
	am, ap, ak := makeSource("alias")
	hm, hp, hk := makeSource("health")
	om, op, ok := makeSource("occupancy")
	device := pd.DeviceArtifactIdentity{
		PhysicalUID: "physical-a", NodeUID: nodeUID, Driver: "driver-a", Pool: "driver-pool-a",
		Device: "device-a", SliceUID: "slice-a", SliceResourceVersion: "42",
	}
	health := pd.DeviceHealthArtifact{Source: hm, Device: device, Healthy: true}
	occupancy := pd.DeviceOccupancyArtifact{Source: om, Device: device, State: "FREE"}
	hb, err := pd.DeviceHealthSigningBytes(health)
	if err != nil {
		t.Fatal(err)
	}
	ob, err := pd.DeviceOccupancySigningBytes(occupancy)
	if err != nil {
		t.Fatal(err)
	}
	digest := func(b []byte) string {
		h := sha256.Sum256(b)
		return hex.EncodeToString(h[:])
	}
	inventory := pd.InventoryClaim{Source: im, Complete: true, Devices: []pd.PhysicalGPU{{
		PhysicalUID: device.PhysicalUID, NodeUID: device.NodeUID, Driver: device.Driver, Pool: device.Pool,
		Device: device.Device, SliceUID: device.SliceUID, SliceResourceVersion: device.SliceResourceVersion,
		IslandID: "island-a", State: "FREE", WholeDevice: true, Healthy: true,
		HealthSHA256: digest(hb), OccupancySHA256: digest(ob), ConnectivitySHA256: strings.Repeat("a", 64),
	}}}
	ib, err := pd.InventorySigningBytes(inventory)
	if err != nil {
		t.Fatal(err)
	}
	aliases := pd.DeviceAliasClaim{Source: am, Complete: true, InventorySHA256: digest(ib), Aliases: []pd.DeviceAlias{{
		PhysicalUID: device.PhysicalUID, NodeUID: device.NodeUID, Driver: device.Driver, Pool: device.Pool,
		Device: device.Device, ResourceName: "nvidia.com/gpu", PluginDeviceID: "plugin-a",
	}}}
	ab, err := pd.DeviceAliasSigningBytes(aliases)
	if err != nil {
		t.Fatal(err)
	}
	authority := pd.InventoryPoolAuthority{
		Fence:    fence,
		Policies: pd.InventoryPoolPolicies{Inventory: ip, Aliases: ap, Health: hp, Occupancy: op},
		Revision: "grant-a", ProviderVersion: 1, Registered: true, ObservedAt: now,
	}
	evidence := pd.InventoryPoolEvidence{
		Inventory: inventory, InventorySignature: ed25519.Sign(ik, ib), Aliases: aliases, AliasSignature: ed25519.Sign(ak, ab),
		DeviceStates: []pd.DeviceStateArtifacts{{Health: health, Occupancy: occupancy, HealthSignature: ed25519.Sign(hk, hb), OccupancySignature: ed25519.Sign(ok, ob)}},
	}
	return authority, evidence
}
