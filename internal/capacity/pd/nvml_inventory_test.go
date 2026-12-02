package pd

import (
	"crypto/ed25519"
	"reflect"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

func TestCompareNativeUUIDInventory(t *testing.T) {
	now, d, _, _, _, _ := fixture(t)
	e, p, key, _ := topologyFixture(t, now, d.Scope)
	const a = "GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"
	const b = "GPU-bbbbbbbb-0000-1111-2222-cccccccccccc"
	const c = "GPU-cccccccc-0000-1111-2222-dddddddddddd"
	const other = "GPU-dddddddd-0000-1111-2222-eeeeeeeeeeee"
	for i, id := range []string{a, b, c, other} {
		e.Inventory.Devices[i].PhysicalUID = id
	}
	verify := func() VerifiedInventory {
		t.Helper()
		raw, err := InventorySigningBytes(e.Inventory)
		if err != nil {
			t.Fatal(err)
		}
		v, err := VerifyInventory(now, e.Inventory, ed25519.Sign(key, raw), p.Inventory)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	inv := verify()
	s := e.Inventory.Source
	fence := InventoryRevisionFence{Scope: s.Scope, ProviderID: s.ProviderID, ClusterUID: s.ClusterUID, PoolRevision: s.PoolRevision, TopologyRevision: s.TopologyRevision}
	obs := gpuobservation.NVMLSnapshot{StartedAt: now.Add(-2 * time.Second), FinishedAt: now.Add(-time.Second), Devices: []gpuobservation.NVMLDeviceObservation{{UUID: a, TotalBytes: 1}, {UUID: c, TotalBytes: 1}}}
	got, err := CompareNativeUUIDInventory(now, inv, fence, "node-a", obs, 5*time.Second)
	want := NVMLInventoryComparison{InventoryDigest: inv.ContentDigest(), NodeUID: "node-a", UUIDs: gpuobservation.NVMLUUIDComparison{Matched: []string{a}, Missing: []string{b}, Unexpected: []string{c}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
	}
	for _, name := range []string{"revision drift", "wrong node", "old observation", "expired inventory", "zero receipt", "opaque inventory ID"} {
		t.Run(name, func(t *testing.T) {
			f, n, o, v, at := fence, "node-a", obs, inv, now
			switch name {
			case "revision drift":
				f.PoolRevision++
			case "wrong node":
				n = "unknown-node"
			case "old observation":
				o.StartedAt = now.Add(-5 * time.Second)
				o.FinishedAt = now.Add(-4500 * time.Millisecond)
			case "expired inventory":
				at = inv.ValidUntil()
			case "zero receipt":
				v = VerifiedInventory{}
			case "opaque inventory ID":
				e.Inventory.Devices[0].PhysicalUID = "GPU-0-opaque"
				v = verify()
				e.Inventory.Devices[0].PhysicalUID = a
			}
			got, err := CompareNativeUUIDInventory(at, v, f, n, o, 5*time.Second)
			if err == nil || !reflect.DeepEqual(got, NVMLInventoryComparison{}) {
				t.Fatalf("accepted invalid comparison: %+v %v", got, err)
			}
		})
	}
}
