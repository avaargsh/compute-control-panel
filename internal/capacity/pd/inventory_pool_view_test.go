package pd

import (
	"crypto/ed25519"
	"testing"
	"time"
)

func TestProjectInventoryPoolView(t *testing.T) {
	now, d, _, _, _, _ := fixture(t)
	e, p, inventoryKey, aliasKey := topologyFixture(t, now, d.Scope)
	inventory, err := VerifyInventory(now, e.Inventory, e.InventorySignature, p.Inventory)
	if err != nil {
		t.Fatal(err)
	}
	meta := e.Fabric.Source
	meta.AdapterID = "plugin-inventory/v1"
	policy := p.Fabric
	policy.AdapterID = meta.AdapterID
	policy.MaxAge = 2 * time.Second
	claim := DeviceAliasClaim{Source: meta, InventorySHA256: inventory.ContentDigest(), Complete: true}
	for _, g := range inventory.Devices() {
		claim.Aliases = append(claim.Aliases, DeviceAlias{
			PhysicalUID: g.PhysicalUID, NodeUID: g.NodeUID, Driver: g.Driver, Pool: g.Pool, Device: g.Device,
			ResourceName: "nvidia.com/gpu", PluginDeviceID: g.PhysicalUID,
		})
	}
	payload, err := DeviceAliasSigningBytes(claim)
	if err != nil {
		t.Fatal(err)
	}
	aliases, err := VerifyDeviceAliases(now, inventory, claim, ed25519.Sign(aliasKey, payload), policy)
	if err != nil {
		t.Fatal(err)
	}
	fence := InventoryRevisionFence{
		Scope: d.Scope, ProviderID: meta.ProviderID, ClusterUID: meta.ClusterUID,
		PoolRevision: meta.PoolRevision, TopologyRevision: meta.TopologyRevision,
	}
	hosts := []HostCoverage{{
		Tenant: d.Scope.Tenant, Project: d.Scope.Project, ProviderID: meta.ProviderID, ClusterUID: meta.ClusterUID,
		NodeUID: "node-a", ObservedAt: now.Add(-time.Second), ExpiresAt: now.Add(5 * time.Second),
	}}
	view, err := ProjectInventoryPoolView(now, inventory, aliases, fence, hosts)
	if err != nil || view.DeclaredDevices != 4 || view.Coverage.DeclaredFreeOnCoveredHosts != 2 ||
		view.Coverage.DeclaredFreeWithoutCoverage != 1 || view.Coverage.DeclaredNonFree != 1 ||
		view.Coverage.PhysicalCapacityVerified || view.InventoryDigest != inventory.ContentDigest() ||
		view.AliasDigest != aliases.ContentDigest() || !view.Coverage.ExpiresAt.Equal(aliases.ValidUntil()) {
		t.Fatalf("invalid pool projection: %+v err=%v", view, err)
	}
	if got, err := ProjectInventoryPoolView(now, inventory, VerifiedDeviceAliases{}, fence, hosts); err == nil || got != (InventoryPoolView{}) {
		t.Fatalf("missing alias receipt accepted: %+v err=%v", got, err)
	}
	if got, err := ProjectInventoryPoolView(aliases.ValidUntil(), inventory, aliases, fence, hosts); err == nil || got != (InventoryPoolView{}) {
		t.Fatalf("expired alias receipt accepted: %+v err=%v", got, err)
	}
	// Same device count, same revision, different signed declaration.
	e.Inventory.Devices[0].State = "ACTIVE"
	signTopology(t, &e, inventoryKey, aliasKey)
	changed, err := VerifyInventory(now, e.Inventory, e.InventorySignature, p.Inventory)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ProjectInventoryPoolView(now, changed, aliases, fence, hosts); err == nil || got != (InventoryPoolView{}) {
		t.Fatalf("different inventory receipt accepted: %+v err=%v", got, err)
	}
}
