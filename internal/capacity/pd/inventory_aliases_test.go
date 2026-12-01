package pd

import (
	"crypto/ed25519"
	"testing"
	"time"
)

func TestVerifyDeviceAliases(t *testing.T) {
	now, d, _, _, _, _ := fixture(t)
	for _, name := range []string{"valid", "duplicate alias", "duplicate UUID", "missing device", "foreign Node", "foreign DRA address", "wrong inventory digest", "revision drift", "shared signer", "expired alias", "incomplete"} {
		t.Run(name, func(t *testing.T) {
			e, p, inventoryKey, aliasKey := topologyFixture(t, now, d.Scope)
			v, err := VerifyInventory(now, e.Inventory, e.InventorySignature, p.Inventory)
			if err != nil {
				t.Fatal(err)
			}
			meta := e.Fabric.Source
			meta.AdapterID = "plugin-inventory/v1"
			policy := p.Fabric
			policy.AdapterID = meta.AdapterID
			claim := DeviceAliasClaim{Source: meta, InventorySHA256: v.ContentDigest(), Complete: true}
			for _, g := range v.Devices() {
				claim.Aliases = append(claim.Aliases, DeviceAlias{
					PhysicalUID: g.PhysicalUID, NodeUID: g.NodeUID,
					Driver: g.Driver, Pool: g.Pool, Device: g.Device,
					ResourceName: "nvidia.com/gpu", PluginDeviceID: g.PhysicalUID,
				})
			}
			switch name {
			case "duplicate alias":
				claim.Aliases[1].PluginDeviceID = claim.Aliases[0].PluginDeviceID
			case "duplicate UUID":
				claim.Aliases[1].PhysicalUID = claim.Aliases[0].PhysicalUID
			case "missing device":
				claim.Aliases = claim.Aliases[:3]
			case "foreign Node":
				claim.Aliases[0].NodeUID = "successor"
			case "foreign DRA address":
				claim.Aliases[0].Device = "other"
			case "wrong inventory digest":
				claim.InventorySHA256 = "other"
			case "revision drift":
				claim.Source.PoolRevision++
			case "shared signer":
				aliasKey = inventoryKey
				policy.PublicKey = p.Inventory.PublicKey
			case "expired alias":
				claim.Source.ObservedAtMillis = now.Add(-policy.MaxAge).UnixMilli()
			case "incomplete":
				claim.Complete = false
			}
			payload, err := DeviceAliasSigningBytes(claim)
			if err != nil {
				t.Fatal(err)
			}
			got, err := VerifyDeviceAliases(now, v, claim, ed25519.Sign(aliasKey, payload), policy)
			if name != "valid" {
				if err == nil || got.ContentDigest() != "" || len(got.Aliases()) != 0 {
					t.Fatalf("invalid join accepted: %+v err=%v", got, err)
				}
				return
			}
			if err != nil || len(got.Aliases()) != len(v.Devices()) || got.ContentDigest() == "" || !got.ValidUntil().Equal(v.ValidUntil()) {
				t.Fatalf("unexpected join receipt: %+v err=%v", got, err)
			}
			claim.Aliases[0].PhysicalUID = "changed"
			copy := got.Aliases()
			copy[0].PhysicalUID = "changed"
			if got.Aliases()[0].PhysicalUID != "gpu-1" {
				t.Fatal("alias receipt is mutable")
			}
		})
	}
}
