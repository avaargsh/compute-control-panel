package pd

import (
	"crypto/ed25519"
	"testing"
	"time"
)

func TestVerifyInventory(t *testing.T) {
	now, d, _, _, _, _ := fixture(t)
	e, policy, _, _ := topologyFixture(t, now, d.Scope)
	v, err := VerifyInventory(now, e.Inventory, e.InventorySignature, policy.Inventory)
	if err != nil {
		t.Fatal(err)
	}
	if v.Source() != e.Inventory.Source || v.ContentDigest() != e.Fabric.InventorySHA256 ||
		!v.ValidUntil().Equal(time.UnixMilli(e.Inventory.Source.ObservedAtMillis).Add(policy.Inventory.MaxAge)) ||
		len(v.Devices()) != 4 {
		t.Fatalf("unexpected inventory receipt: %+v", v)
	}
	// Neither the caller's original slice nor a returned slice may mutate the receipt.
	e.Inventory.Devices[0].PhysicalUID = "mutated-input"
	copy := v.Devices()
	copy[0].PhysicalUID = "mutated-output"
	if v.Devices()[0].PhysicalUID != "gpu-1" {
		t.Fatal("verified inventory aliases mutable device input/output")
	}
}

func TestVerifyInventoryRejectsUnprovenSources(t *testing.T) {
	now, d, _, _, _, _ := fixture(t)
	for name, mutate := range map[string]func(*InventoryClaim, *SourcePolicy){
		"duplicate UUID": func(i *InventoryClaim, _ *SourcePolicy) {
			i.Devices[1].PhysicalUID = i.Devices[0].PhysicalUID
		},
		"duplicate DRA tuple": func(i *InventoryClaim, _ *SourcePolicy) {
			i.Devices[1].Device = i.Devices[0].Device
		},
		"incomplete": func(i *InventoryClaim, _ *SourcePolicy) {
			i.Complete = false
		},
		"unhealthy free": func(i *InventoryClaim, _ *SourcePolicy) {
			i.Devices[0].Healthy = false
		},
		"foreign provider": func(i *InventoryClaim, _ *SourcePolicy) {
			i.Source.ProviderID = "foreign"
		},
		"stale at exact expiry": func(i *InventoryClaim, p *SourcePolicy) {
			i.Source.ObservedAtMillis = now.Add(-p.MaxAge).UnixMilli()
		},
		"future observation": func(i *InventoryClaim, _ *SourcePolicy) {
			i.Source.ObservedAtMillis = now.Add(time.Second).UnixMilli()
		},
		"missing health digest": func(i *InventoryClaim, _ *SourcePolicy) {
			i.Devices[0].HealthSHA256 = ""
		},
		"key expired": func(_ *InventoryClaim, p *SourcePolicy) {
			p.ValidUntil = now
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, p, key, _ := topologyFixture(t, now, d.Scope)
			mutate(&e.Inventory, &p.Inventory)
			payload, err := InventorySigningBytes(e.Inventory)
			if err != nil {
				t.Fatal(err)
			}
			v, err := VerifyInventory(now, e.Inventory, ed25519.Sign(key, payload), p.Inventory)
			if err == nil || v.ContentDigest() != "" || len(v.Devices()) != 0 {
				t.Fatalf("accepted unproven inventory: %+v err=%v", v, err)
			}
		})
	}
	e, p, _, _ := topologyFixture(t, now, d.Scope)
	e.InventorySignature[0] ^= 1
	if v, err := VerifyInventory(now, e.Inventory, e.InventorySignature, p.Inventory); err == nil || v.ContentDigest() != "" {
		t.Fatal("accepted invalid signature")
	}
}
