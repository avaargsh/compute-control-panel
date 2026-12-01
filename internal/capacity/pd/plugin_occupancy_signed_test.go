package pd

import (
	"crypto/ed25519"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

func TestProjectPluginOccupancyFromSignedReceipts(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	scope := Scope{Tenant: "t", Project: "p", Pool: "pool", Model: "model", GPU: "gpu", Shape: "shape", Fabric: "fabric"}
	e, p, _, aliasKey := topologyFixture(t, now, scope)
	inv, err := VerifyInventory(now, e.Inventory, e.InventorySignature, p.Inventory)
	if err != nil {
		t.Fatal(err)
	}
	meta, policy := e.Fabric.Source, p.Fabric
	meta.AdapterID = "plugin-inventory/v1"
	meta.ObservedAtMillis = now.Add(-3 * time.Second).UnixMilli()
	policy.AdapterID = meta.AdapterID
	claim := DeviceAliasClaim{Source: meta, InventorySHA256: inv.ContentDigest(), Complete: true}
	for _, g := range inv.Devices() {
		claim.Aliases = append(claim.Aliases, DeviceAlias{PhysicalUID: g.PhysicalUID, NodeUID: g.NodeUID, Driver: g.Driver, Pool: g.Pool, Device: g.Device, ResourceName: "example/gpu", PluginDeviceID: "plugin-" + g.PhysicalUID})
	}
	payload, err := DeviceAliasSigningBytes(claim)
	if err != nil {
		t.Fatal(err)
	}
	aliases, err := VerifyDeviceAliases(now, inv, claim, ed25519.Sign(aliasKey, payload), policy)
	if err != nil {
		t.Fatal(err)
	}
	s := inv.Source()
	fence := InventoryRevisionFence{Scope: s.Scope, ProviderID: s.ProviderID, ClusterUID: s.ClusterUID, PoolRevision: s.PoolRevision, TopologyRevision: s.TopologyRevision}
	obs := gpuobservation.CorrelatedObservation{Namespace: "ns", NodeUID: "node-a", Snapshot: gpuobservation.PodResourceSnapshot{StartedAt: now.Add(-2 * time.Second), FinishedAt: now.Add(-time.Second), PluginAssignments: []gpuobservation.PluginAssignment{{Namespace: "ns", Pod: "p", Container: "worker", ResourceName: "example/gpu", DeviceID: "plugin-gpu-1"}}}, Pods: []gpuobservation.PodIdentity{{Namespace: "ns", Name: "p", UID: "p-uid", ResourceVersion: "42", NodeName: "node"}}}
	got, err := ProjectPluginOccupancy(now, inv, aliases, fence, "node-a", "ns", obs, 5*time.Second)
	if err != nil || got.InventoryDigest != inv.ContentDigest() || got.AliasDigest != aliases.ContentDigest() || len(got.Devices) != 1 || got.Devices[0].PhysicalUID != "gpu-1" || !got.Devices[0].ConflictsWithDeclaredFree || len(got.Devices[0].Owners) != 1 || got.Devices[0].Owners[0].PodUID != "p-uid" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}
