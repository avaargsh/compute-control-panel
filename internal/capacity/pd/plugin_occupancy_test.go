package pd

import (
	"reflect"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

func TestProjectPluginOccupancy(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	scope := Scope{Tenant: "t", Project: "p", Pool: "pool", Model: "model", GPU: "gpu", Shape: "shape", Fabric: "fabric"}
	source := SourceMeta{Scope: scope, ProviderID: "provider", ClusterUID: "cluster", PoolRevision: 7, TopologyRevision: 9, ObservedAtMillis: now.Add(-4 * time.Second).UnixMilli()}
	inventory := VerifiedInventory{source: source, digest: "inventory", signerHash: "signer", validUntil: now.Add(time.Minute), devices: []PhysicalGPU{{PhysicalUID: "gpu-1", NodeUID: "node-a", State: "FREE"}, {PhysicalUID: "gpu-2", NodeUID: "node-a", State: "ACTIVE"}, {PhysicalUID: "gpu-3", NodeUID: "node-b", State: "FREE"}}}
	aliases := VerifiedDeviceAliases{digest: "aliases", inventoryDigest: inventory.digest, inventorySignerHash: inventory.signerHash, observedAt: now.Add(-3 * time.Second), validUntil: now.Add(time.Minute), aliases: []DeviceAlias{{PhysicalUID: "gpu-1", NodeUID: "node-a", ResourceName: "example/gpu", PluginDeviceID: "opaque-a"}, {PhysicalUID: "gpu-2", NodeUID: "node-a", ResourceName: "example/gpu", PluginDeviceID: "opaque-b"}, {PhysicalUID: "gpu-3", NodeUID: "node-b", ResourceName: "example/gpu", PluginDeviceID: "opaque-c"}}}
	fence := InventoryRevisionFence{Scope: scope, ProviderID: source.ProviderID, ClusterUID: source.ClusterUID, PoolRevision: source.PoolRevision, TopologyRevision: source.TopologyRevision}
	observation := func() gpuobservation.CorrelatedObservation {
		return gpuobservation.CorrelatedObservation{Namespace: "ns", NodeUID: "node-a", Snapshot: gpuobservation.PodResourceSnapshot{StartedAt: now.Add(-2 * time.Second), FinishedAt: now.Add(-time.Second), PluginAssignments: []gpuobservation.PluginAssignment{{Namespace: "ns", Pod: "p", Container: "b", ResourceName: "example/gpu", DeviceID: "opaque-a"}, {Namespace: "ns", Pod: "p", Container: "a", ResourceName: "example/gpu", DeviceID: "opaque-a"}, {Namespace: "ns", Pod: "p", Container: "a", ResourceName: "other/gpu", DeviceID: "opaque-b"}, {Namespace: "ns", Pod: "p", Container: "a", ResourceName: "example/gpu", DeviceID: "opaque-c"}}, ClaimReferences: []gpuobservation.ClaimAssignment{{Namespace: "ns", Pod: "p", Container: "a", ClaimNamespace: "ns", ClaimName: "claim"}}}, Pods: []gpuobservation.PodIdentity{{Namespace: "ns", Name: "p", UID: "pod-uid", ResourceVersion: "42", NodeName: "node"}}}
	}
	t.Run("positive only and no guesses", func(t *testing.T) {
		got, err := ProjectPluginOccupancy(now, inventory, aliases, fence, "node-a", "ns", observation(), 5*time.Second)
		if err != nil || got.InventoryDigest != inventory.digest || got.AliasDigest != aliases.digest || got.NodeUID != "node-a" || got.Namespace != "ns" || len(got.Devices) != 1 || got.UnmappedPluginAssignments != 2 || got.UnresolvedClaimReferences != 1 {
			t.Fatalf("got=%+v err=%v", got, err)
		}
		want := ObservedPluginDevice{PhysicalUID: "gpu-1", DeclaredState: "FREE", ConflictsWithDeclaredFree: true, Owners: []ObservedPluginOwner{{Pod: "p", PodUID: "pod-uid", PodResourceVersion: "42", Container: "a"}, {Pod: "p", PodUID: "pod-uid", PodResourceVersion: "42", Container: "b"}}}
		if !reflect.DeepEqual(got.Devices[0], want) {
			t.Fatalf("got=%+v want=%+v", got.Devices[0], want)
		}
	})
	t.Run("empty remains unknown", func(t *testing.T) {
		o := observation()
		o.Pods = nil
		o.Snapshot.PluginAssignments = nil
		o.Snapshot.ClaimReferences = nil
		got, err := ProjectPluginOccupancy(now, inventory, aliases, fence, "node-a", "ns", o, 5*time.Second)
		if err != nil || len(got.Devices) != 0 || got.UnmappedPluginAssignments != 0 || got.UnresolvedClaimReferences != 0 {
			t.Fatalf("got=%+v err=%v", got, err)
		}
	})
	t.Run("active is not free conflict", func(t *testing.T) {
		o := observation()
		o.Snapshot.PluginAssignments = o.Snapshot.PluginAssignments[:1]
		o.Snapshot.PluginAssignments[0].DeviceID = "opaque-b"
		got, err := ProjectPluginOccupancy(now, inventory, aliases, fence, "node-a", "ns", o, 5*time.Second)
		if err != nil || len(got.Devices) != 1 || got.Devices[0].PhysicalUID != "gpu-2" || got.Devices[0].ConflictsWithDeclaredFree {
			t.Fatalf("got=%+v err=%v", got, err)
		}
	})
	for _, name := range []string{"revision", "digest", "signer", "expired alias", "alias newer", "wrong node", "wrong namespace", "future", "expired observation", "zero time", "reverse time", "missing owner", "duplicate assignment", "duplicate pod", "duplicate uid", "deleting", "foreign owner", "foreign claim", "duplicate claim", "unused pod", "bad container", "oversized", "invalid age"} {
		t.Run(name, func(t *testing.T) {
			o, a, f, age := observation(), aliases, fence, 5*time.Second
			switch name {
			case "revision":
				f.PoolRevision++
			case "digest":
				a.inventoryDigest = "other"
			case "signer":
				a.inventorySignerHash = "other"
			case "expired alias":
				a.validUntil = now
			case "alias newer":
				a.observedAt = now.Add(-time.Second)
			case "wrong node":
				o.NodeUID = "other"
			case "wrong namespace":
				o.Namespace = "other"
			case "future":
				o.Snapshot.FinishedAt = now.Add(time.Second)
			case "expired observation":
				o.Snapshot.StartedAt = now.Add(-5 * time.Second)
			case "zero time":
				o.Snapshot.StartedAt = time.Time{}
			case "reverse time":
				o.Snapshot.FinishedAt = o.Snapshot.StartedAt.Add(-time.Second)
			case "missing owner":
				o.Pods = nil
			case "duplicate assignment":
				o.Snapshot.PluginAssignments = append(o.Snapshot.PluginAssignments, o.Snapshot.PluginAssignments[0])
			case "duplicate pod":
				o.Pods = append(o.Pods, o.Pods[0])
			case "duplicate uid":
				q := o.Pods[0]
				q.Name = "another"
				o.Pods = append(o.Pods, q)
			case "deleting":
				o.Pods[0].Deleting = true
			case "foreign owner":
				o.Snapshot.PluginAssignments[0].Namespace = "other"
			case "foreign claim":
				o.Snapshot.ClaimReferences[0].ClaimNamespace = "other"
			case "duplicate claim":
				o.Snapshot.ClaimReferences = append(o.Snapshot.ClaimReferences, o.Snapshot.ClaimReferences[0])
			case "unused pod":
				q := o.Pods[0]
				q.Name = "another"
				q.UID = "other-uid"
				o.Pods = append(o.Pods, q)
			case "bad container":
				o.Snapshot.PluginAssignments[0].Container = "a\n"
			case "oversized":
				o.Snapshot.PluginAssignments = make([]gpuobservation.PluginAssignment, 65537)
			case "invalid age":
				age = time.Minute
			}
			got, err := ProjectPluginOccupancy(now, inventory, a, f, "node-a", "ns", o, age)
			if err == nil || !reflect.DeepEqual(got, PluginOccupancyComparison{}) {
				t.Fatalf("accepted invalid input: %+v err=%v", got, err)
			}
		})
	}
}
