package pd

import (
	"crypto/ed25519"
	"testing"
	"time"
)

func TestVerifyDeviceStateArtifacts(t *testing.T) {
	now, d, _, _, _, _ := fixture(t)
	for _, name := range []string{"valid", "missing device", "changed health", "changed occupancy", "wrong node", "shared key", "expired source", "invalid signature"} {
		t.Run(name, func(t *testing.T) {
			e, p, inventoryKey, healthKey := topologyFixture(t, now, d.Scope)
			occupancyPub, occupancyKey, err := ed25519.GenerateKey(nil)
			if err != nil {
				t.Fatal(err)
			}
			healthPolicy := p.Fabric
			healthPolicy.AdapterID = "gpu-health/v1"
			occupancyPolicy := healthPolicy
			occupancyPolicy.KeyID, occupancyPolicy.AdapterID, occupancyPolicy.PublicKey = "occupancy-key", "gpu-occupancy/v1", occupancyPub
			healthMeta := e.Inventory.Source
			healthMeta.KeyID, healthMeta.AdapterID = healthPolicy.KeyID, healthPolicy.AdapterID
			occupancyMeta := healthMeta
			occupancyMeta.KeyID, occupancyMeta.AdapterID = occupancyPolicy.KeyID, occupancyPolicy.AdapterID
			var artifacts []DeviceStateArtifacts
			for idx, g := range e.Inventory.Devices {
				id := deviceArtifactIdentity(g)
				h := DeviceHealthArtifact{Source: healthMeta, Device: id, Healthy: g.Healthy}
				o := DeviceOccupancyArtifact{Source: occupancyMeta, Device: id, State: g.State}
				hb, err := DeviceHealthSigningBytes(h)
				if err != nil {
					t.Fatal(err)
				}
				ob, err := DeviceOccupancySigningBytes(o)
				if err != nil {
					t.Fatal(err)
				}
				e.Inventory.Devices[idx].HealthSHA256 = hashBytes(hb)
				e.Inventory.Devices[idx].OccupancySHA256 = hashBytes(ob)
				artifacts = append(artifacts, DeviceStateArtifacts{
					Health: h, Occupancy: o, HealthSignature: ed25519.Sign(healthKey, hb),
					OccupancySignature: ed25519.Sign(occupancyKey, ob),
				})
			}
			ib, err := InventorySigningBytes(e.Inventory)
			if err != nil {
				t.Fatal(err)
			}
			inventory, err := VerifyInventory(now, e.Inventory, ed25519.Sign(inventoryKey, ib), p.Inventory)
			if err != nil {
				t.Fatal(err)
			}
			switch name {
			case "missing device":
				artifacts = artifacts[:3]
			case "changed health":
				artifacts[0].Health.Healthy = false
				b, _ := DeviceHealthSigningBytes(artifacts[0].Health)
				artifacts[0].HealthSignature = ed25519.Sign(healthKey, b)
			case "changed occupancy":
				artifacts[0].Occupancy.State = "ACTIVE"
				b, _ := DeviceOccupancySigningBytes(artifacts[0].Occupancy)
				artifacts[0].OccupancySignature = ed25519.Sign(occupancyKey, b)
			case "wrong node":
				artifacts[0].Health.Device.NodeUID = "successor"
			case "shared key":
				occupancyPolicy.PublicKey = healthPolicy.PublicKey
			case "expired source":
				healthPolicy.MaxAge = 4 * time.Second
			case "invalid signature":
				artifacts[0].HealthSignature[0] ^= 1
			}
			got, err := VerifyDeviceStateArtifacts(now, inventory, artifacts, healthPolicy, occupancyPolicy)
			if name != "valid" {
				if err == nil || got.ContentDigest() != "" {
					t.Fatalf("unproven device evidence accepted: %+v err=%v", got, err)
				}
				return
			}
			if err != nil || got.ContentDigest() == "" || !got.ValidUntil().Equal(inventory.ValidUntil()) {
				t.Fatalf("invalid state artifact receipt: %+v err=%v", got, err)
			}
		})
	}
}
