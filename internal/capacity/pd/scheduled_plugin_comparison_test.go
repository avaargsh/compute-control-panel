package pd

import (
	"reflect"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

func TestCompareScheduledPluginOccupancy(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	scope := Scope{Tenant: "t", Project: "p", Pool: "pool", Model: "model", GPU: "gpu", Shape: "shape", Fabric: "fabric"}
	source := SourceMeta{Scope: scope, ProviderID: "provider", ClusterUID: "cluster", PoolRevision: 7, TopologyRevision: 9, ObservedAtMillis: now.Add(-4 * time.Second).UnixMilli()}
	inventory := VerifiedInventory{source: source, digest: "inventory", signerHash: "signer", validUntil: now.Add(time.Minute), devices: []PhysicalGPU{{PhysicalUID: "gpu-1", Driver: "driver", Pool: "pool", Device: "device-1", NodeUID: "node-a", SliceUID: "slice-a", SliceResourceVersion: "7", State: "RESERVED"}, {PhysicalUID: "gpu-2", Driver: "driver", Pool: "pool", Device: "device-2", NodeUID: "node-a", SliceUID: "slice-a", SliceResourceVersion: "7", State: "ACTIVE"}}}
	aliases := VerifiedDeviceAliases{digest: "aliases", inventoryDigest: inventory.digest, inventorySignerHash: inventory.signerHash, observedAt: now.Add(-3 * time.Second), validUntil: now.Add(time.Minute), aliases: []DeviceAlias{{PhysicalUID: "gpu-1", NodeUID: "node-a", ResourceName: "example/gpu", PluginDeviceID: "opaque-a"}, {PhysicalUID: "gpu-2", NodeUID: "node-a", ResourceName: "example/gpu", PluginDeviceID: "opaque-b"}}}
	fence := InventoryRevisionFence{Scope: scope, ProviderID: source.ProviderID, ClusterUID: source.ClusterUID, PoolRevision: source.PoolRevision, TopologyRevision: source.TopologyRevision}
	inputs := func() ([]ScheduledDevice, gpuobservation.CorrelatedObservation) {
		claims := []ScheduledDevice{{Driver: "driver", Pool: "pool", Device: "device-1", ClaimUID: "claim-uid", ClaimResourceVersion: "3", PodUID: "pod-uid", PodResourceVersion: "42", NodeUID: "node-a", SliceUID: "slice-a", SliceResourceVersion: "7"}}
		obs := gpuobservation.CorrelatedObservation{Namespace: "ns", NodeUID: "node-a", Snapshot: gpuobservation.PodResourceSnapshot{StartedAt: now.Add(-2 * time.Second), FinishedAt: now.Add(-time.Second), PluginAssignments: []gpuobservation.PluginAssignment{{Namespace: "ns", Pod: "p", Container: "worker", ResourceName: "example/gpu", DeviceID: "opaque-a"}}}, Pods: []gpuobservation.PodIdentity{{Namespace: "ns", Name: "p", UID: "pod-uid", ResourceVersion: "42", NodeName: "node"}}}
		return claims, obs
	}
	for _, tc := range []struct{ name, want string }{{"match", "MATCHED_CANDIDATE"}, {"different UID", "OWNER_CONFLICT"}, {"same UID different RV", "REVISION_MISMATCH"}, {"no allocation", "NOT_OBSERVED"}, {"claim reference only", "NOT_OBSERVED"}, {"different device", "NOT_OBSERVED"}, {"multiple containers", "MATCHED_CANDIDATE"}, {"mixed owners", "OWNER_CONFLICT"}} {
		t.Run(tc.name, func(t *testing.T) {
			claims, obs := inputs()
			switch tc.name {
			case "different UID":
				obs.Pods[0].UID = "successor"
			case "same UID different RV":
				obs.Pods[0].ResourceVersion = "43"
			case "no allocation":
				obs.Snapshot.PluginAssignments, obs.Pods = nil, nil
			case "claim reference only":
				obs.Snapshot.PluginAssignments = nil
				obs.Snapshot.ClaimReferences = []gpuobservation.ClaimAssignment{{Namespace: "ns", Pod: "p", Container: "worker", ClaimNamespace: "ns", ClaimName: "claim"}}
			case "different device":
				obs.Snapshot.PluginAssignments[0].DeviceID = "opaque-b"
			case "multiple containers":
				a := obs.Snapshot.PluginAssignments[0]
				a.Container = "sidecar"
				obs.Snapshot.PluginAssignments = append(obs.Snapshot.PluginAssignments, a)
			case "mixed owners":
				a := obs.Snapshot.PluginAssignments[0]
				a.Pod = "other"
				obs.Snapshot.PluginAssignments = append(obs.Snapshot.PluginAssignments, a)
				obs.Pods = append(obs.Pods, gpuobservation.PodIdentity{Namespace: "ns", Name: "other", UID: "other-uid", ResourceVersion: "43", NodeName: "node"})
			}
			got, err := CompareScheduledPluginOccupancy(now, inventory, aliases, fence, "node-a", "ns", obs, claims, now.Add(-2*time.Second), 5*time.Second)
			if err != nil || len(got.Expected) != 1 || got.Expected[0].Result != tc.want || got.Expected[0].PhysicalUID != "gpu-1" || got.Expected[0].ClaimUID != "claim-uid" || got.Observed.InventoryDigest != inventory.digest {
				t.Fatalf("got=%+v err=%v want=%s", got, err, tc.want)
			}
		})
	}
	for _, name := range []string{"foreign node", "slice drift", "missing claim UID", "wrong tuple", "duplicate device", "claim owner drift", "claim revision drift", "Pod revision drift", "empty claims", "future schedule", "expired schedule", "before aliases", "revision fence", "bad scope"} {
		t.Run(name, func(t *testing.T) {
			claims, obs := inputs()
			at, f := now.Add(-2*time.Second), fence
			switch name {
			case "foreign node":
				claims[0].NodeUID = "other"
			case "slice drift":
				claims[0].SliceResourceVersion = "8"
			case "missing claim UID":
				claims[0].ClaimUID = ""
			case "wrong tuple":
				claims[0].Device = "unknown"
			case "duplicate device":
				claims = append(claims, claims[0])
			case "claim owner drift", "claim revision drift", "Pod revision drift":
				c := claims[0]
				c.Device = "device-2"
				if name == "claim owner drift" {
					c.PodUID = "other"
				} else if name == "claim revision drift" {
					c.ClaimResourceVersion = "4"
				} else {
					c.ClaimUID = "claim-2"
					c.PodResourceVersion = "43"
				}
				claims = append(claims, c)
			case "empty claims":
				claims = nil
			case "future schedule":
				at = now.Add(time.Second)
			case "expired schedule":
				at = now.Add(-5 * time.Second)
			case "before aliases":
				at = now.Add(-4 * time.Second)
			case "revision fence":
				f.PoolRevision++
			case "bad scope":
				obs.Namespace = "other"
			}
			got, err := CompareScheduledPluginOccupancy(now, inventory, aliases, f, "node-a", "ns", obs, claims, at, 5*time.Second)
			if err == nil || !reflect.DeepEqual(got, ScheduledPluginComparison{}) {
				t.Fatalf("accepted invalid input: %+v err=%v", got, err)
			}
		})
	}
}
