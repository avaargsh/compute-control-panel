package pd

import (
	"reflect"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

func TestProjectClaimDeviceOverlap(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	scope := Scope{Tenant: "t", Project: "p", Pool: "pool", Model: "model", GPU: "gpu", Shape: "shape", Fabric: "fabric"}
	source := SourceMeta{Scope: scope, ProviderID: "provider", ClusterUID: "cluster", PoolRevision: 7, TopologyRevision: 9, ObservedAtMillis: now.Add(-4 * time.Second).UnixMilli()}
	inv := VerifiedInventory{source: source, digest: "inv", signerHash: "signer", validUntil: now.Add(time.Minute), devices: []PhysicalGPU{
		{PhysicalUID: "gpu-1", Driver: "driver", Pool: "pool", Device: "d1", NodeUID: "node", SliceUID: "slice", SliceResourceVersion: "7", State: "RESERVED"},
		{PhysicalUID: "gpu-2", Driver: "driver", Pool: "pool", Device: "d2", NodeUID: "node", SliceUID: "slice", SliceResourceVersion: "7", State: "ACTIVE"},
	}}
	aliases := VerifiedDeviceAliases{digest: "alias", inventoryDigest: inv.digest, inventorySignerHash: inv.signerHash, observedAt: now.Add(-3 * time.Second), validUntil: now.Add(time.Minute), aliases: []DeviceAlias{
		{PhysicalUID: "gpu-1", NodeUID: "node", ResourceName: "example/gpu", PluginDeviceID: "opaque-a"},
		{PhysicalUID: "gpu-2", NodeUID: "node", ResourceName: "example/gpu", PluginDeviceID: "opaque-b"},
	}}
	f := InventoryRevisionFence{Scope: scope, ProviderID: "provider", ClusterUID: "cluster", PoolRevision: 7, TopologyRevision: 9}
	for _, name := range []string{"same device once", "two containers once", "plugin outside DRA set", "unknown target alias", "unrelated plugin ignored", "foreign owner conflict", "outside DRA owner conflict", "claim only unknown", "missing target", "wrong target version", "multi claim", "inventory drift", "expired alias", "wrong node", "duplicate scheduled"} {
		t.Run(name, func(t *testing.T) {
			pod := gpuobservation.PodIdentity{Namespace: "ns", Name: "p", UID: "pod-uid", ResourceVersion: "42", NodeName: "node-name"}
			other := gpuobservation.PodIdentity{Namespace: "ns", Name: "other", UID: "other-uid", ResourceVersion: "43", NodeName: "node-name"}
			ref := gpuobservation.PluginAssignment{Namespace: "ns", Pod: pod.Name, Container: "worker", ResourceName: "example/gpu", DeviceID: "opaque-a"}
			obs := gpuobservation.CorrelatedObservation{Namespace: "ns", NodeUID: "node", Pods: []gpuobservation.PodIdentity{pod},
				Snapshot: gpuobservation.PodResourceSnapshot{StartedAt: now.Add(-2 * time.Second), FinishedAt: now.Add(-time.Second),
					PluginAssignments: []gpuobservation.PluginAssignment{ref}, ClaimReferences: []gpuobservation.ClaimAssignment{{Namespace: "ns", Pod: pod.Name, Container: "worker", ClaimNamespace: "ns", ClaimName: "claim"}}}}
			claims := []ScheduledDevice{{Driver: "driver", Pool: "pool", Device: "d1", NodeUID: "node", SliceUID: "slice", SliceResourceVersion: "7", PodUID: pod.UID, PodResourceVersion: pod.ResourceVersion, ClaimUID: "claim-uid", ClaimResourceVersion: "3"}}
			fence, a := f, aliases
			add := func(p, name, id string) {
				v := ref
				v.Pod, v.Container, v.DeviceID = p, name, id
				obs.Snapshot.PluginAssignments = append(obs.Snapshot.PluginAssignments, v)
			}
			switch name {
			case "two containers once":
				add(pod.Name, "sidecar", "opaque-a")
			case "plugin outside DRA set":
				add(pod.Name, "worker", "opaque-b")
			case "unknown target alias":
				add(pod.Name, "worker", "unmapped")
			case "unrelated plugin ignored":
				obs.Pods = append(obs.Pods, other)
				add(other.Name, "worker", "opaque-b")
			case "foreign owner conflict":
				obs.Pods = append(obs.Pods, other)
				add(other.Name, "worker", "opaque-a")
			case "outside DRA owner conflict":
				obs.Pods = append(obs.Pods, other)
				add(pod.Name, "worker", "opaque-b")
				add(other.Name, "worker", "opaque-b")
			case "claim only unknown":
				obs.Snapshot.PluginAssignments = nil
			case "missing target":
				obs.Pods[0].UID = "successor"
			case "wrong target version":
				obs.Pods[0].ResourceVersion = "successor"
			case "multi claim":
				c := claims[0]
				c.Device = "d2"
				c.ClaimUID = "other-claim"
				claims = append(claims, c)
			case "inventory drift":
				fence.PoolRevision++
			case "expired alias":
				a.validUntil = now
			case "wrong node":
				obs.NodeUID = "foreign"
			case "duplicate scheduled":
				claims = append(claims, claims[0])
			}
			got, err := ProjectClaimDeviceOverlap(now, inv, a, fence, "node", "ns", obs, claims, now.Add(-2*time.Second), 5*time.Second)
			switch name {
			case "same device once", "two containers once", "plugin outside DRA set", "unknown target alias", "unrelated plugin ignored", "foreign owner conflict", "outside DRA owner conflict", "claim only unknown":
				if err != nil || len(got.Devices) == 0 || got.Devices[0].PhysicalUID != "gpu-1" || !got.Devices[0].Scheduled || got.PodUID != pod.UID {
					t.Fatalf("got %+v %v", got, err)
				}
				n, refs, unmapped, result := 1, 1, 0, "MATCHED_CANDIDATE"
				switch name {
				case "two containers once":
					refs = 2
				case "plugin outside DRA set", "outside DRA owner conflict":
					n = 2
				case "unknown target alias":
					unmapped = 1
				case "foreign owner conflict":
					result = "OWNER_CONFLICT"
				case "claim only unknown":
					refs = 0
					result = "NOT_OBSERVED"
				}
				if len(got.Devices) != n || got.Devices[0].PluginReferences != refs || got.Devices[0].Result != result || got.UnmappedPluginReferences != unmapped {
					t.Fatalf("bad overlap %+v", got)
				}
				if n == 2 {
					want := "PLUGIN_OUTSIDE_DRA_SET"
					if name == "outside DRA owner conflict" {
						want = "OWNER_CONFLICT"
					}
					if got.Devices[1].Scheduled || got.Devices[1].Result != want || got.Devices[1].PluginReferences != 1 {
						t.Fatalf("bad outside set %+v", got)
					}
				}
			default:
				if err == nil || !reflect.DeepEqual(got, ClaimDeviceOverlap{}) {
					t.Fatalf("unsafe overlap %+v %v", got, err)
				}
			}
		})
	}
}
