package pd

import (
	"crypto/ed25519"
	"testing"
	"time"
)

func TestProjectInventoryPoolView(t *testing.T) {
	now, d, _, _, _, _ := fixture(t)
	e, p, inventoryKey, aliasKey := topologyFixture(t, now, d.Scope)
	healthPub, healthKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	occupancyPub, occupancyKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	healthPolicy := p.Inventory
	healthPolicy.KeyID, healthPolicy.AdapterID, healthPolicy.PublicKey = "health-key", "gpu-health/v1", healthPub
	healthPolicy.MaxAge = 5 * time.Second
	occupancyPolicy := p.Inventory
	occupancyPolicy.KeyID, occupancyPolicy.AdapterID, occupancyPolicy.PublicKey = "occupancy-key", "gpu-occupancy/v1", occupancyPub
	hm, om := e.Inventory.Source, e.Inventory.Source
	hm.KeyID, hm.AdapterID = healthPolicy.KeyID, healthPolicy.AdapterID
	om.KeyID, om.AdapterID = occupancyPolicy.KeyID, occupancyPolicy.AdapterID
	var artifacts []DeviceStateArtifacts
	for idx, g := range e.Inventory.Devices {
		h := DeviceHealthArtifact{Source: hm, Device: deviceArtifactIdentity(g), Healthy: g.Healthy}
		o := DeviceOccupancyArtifact{Source: om, Device: deviceArtifactIdentity(g), State: g.State}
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
	signTopology(t, &e, inventoryKey, aliasKey)
	inventory, err := VerifyInventory(now, e.Inventory, e.InventorySignature, p.Inventory)
	if err != nil {
		t.Fatal(err)
	}
	state, err := VerifyDeviceStateArtifacts(now, inventory, artifacts, healthPolicy, occupancyPolicy)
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
	view, err := ProjectInventoryPoolView(now, inventory, aliases, state, fence, hosts)
	if err != nil || view.DeclaredDevices != 4 || view.Coverage.DeclaredFreeOnCoveredHosts != 2 ||
		view.Coverage.DeclaredFreeWithoutCoverage != 1 || view.Coverage.DeclaredNonFree != 1 ||
		view.Coverage.PhysicalCapacityVerified || view.InventoryDigest != inventory.ContentDigest() ||
		view.AliasDigest != aliases.ContentDigest() || view.DeviceStateDigest != state.ContentDigest() ||
		!view.Coverage.ExpiresAt.Equal(state.ValidUntil()) {
		t.Fatalf("invalid pool projection: %+v err=%v", view, err)
	}
	// The query entry must reproduce the exact existing verified projection.
	query := InventoryPoolEvidence{
		Inventory: e.Inventory, InventorySignature: e.InventorySignature,
		Aliases: claim, AliasSignature: ed25519.Sign(aliasKey, payload), DeviceStates: artifacts,
	}
	policies := InventoryPoolPolicies{Inventory: p.Inventory, Aliases: policy, Health: healthPolicy, Occupancy: occupancyPolicy}
	if got, err := VerifyInventoryPoolView(now, query, policies, fence, hosts); err != nil || got != view {
		t.Fatalf("query projection differs: %+v err=%v", got, err)
	}
	t.Run("query rejects stale authority and tampered evidence", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(*InventoryPoolEvidence, *InventoryPoolPolicies, *InventoryRevisionFence, *[]HostCoverage)
		}{
			{"wrong project", func(_ *InventoryPoolEvidence, _ *InventoryPoolPolicies, f *InventoryRevisionFence, _ *[]HostCoverage) {
				f.Scope.Project = "other-project"
			}},
			{"pool revision changed", func(_ *InventoryPoolEvidence, _ *InventoryPoolPolicies, f *InventoryRevisionFence, _ *[]HostCoverage) {
				f.PoolRevision++
			}},
			{"topology revision changed", func(_ *InventoryPoolEvidence, _ *InventoryPoolPolicies, f *InventoryRevisionFence, _ *[]HostCoverage) {
				f.TopologyRevision++
			}},
			{"inventory signature missing", func(q *InventoryPoolEvidence, _ *InventoryPoolPolicies, _ *InventoryRevisionFence, _ *[]HostCoverage) {
				q.InventorySignature = nil
			}},
			{"alias signature missing", func(q *InventoryPoolEvidence, _ *InventoryPoolPolicies, _ *InventoryRevisionFence, _ *[]HostCoverage) {
				q.AliasSignature = nil
			}},
			{"device state missing", func(q *InventoryPoolEvidence, _ *InventoryPoolPolicies, _ *InventoryRevisionFence, _ *[]HostCoverage) {
				q.DeviceStates = nil
			}},
			{"health signer expired", func(_ *InventoryPoolEvidence, p *InventoryPoolPolicies, _ *InventoryRevisionFence, _ *[]HostCoverage) {
				p.Health.ValidUntil = now
			}},
			{"foreign occupancy policy", func(_ *InventoryPoolEvidence, p *InventoryPoolPolicies, _ *InventoryRevisionFence, _ *[]HostCoverage) {
				p.Occupancy.Scope.Project = "other-project"
			}},
			{"foreign host coverage", func(_ *InventoryPoolEvidence, _ *InventoryPoolPolicies, _ *InventoryRevisionFence, h *[]HostCoverage) {
				copyHosts := append([]HostCoverage(nil), (*h)...)
				copyHosts[0].Project = "other-project"
				*h = copyHosts
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				q, p, f, h := query, policies, fence, hosts
				tc.mutate(&q, &p, &f, &h)
				if got, err := VerifyInventoryPoolView(now, q, p, f, h); err == nil || got != (InventoryPoolView{}) {
					t.Fatalf("unproven query accepted: %+v err=%v", got, err)
				}
			})
		}
	})
	if got, err := VerifyInventoryPoolView(aliases.ValidUntil(), query, policies, fence, hosts); err == nil || got != (InventoryPoolView{}) {
		t.Fatalf("expired query accepted: %+v err=%v", got, err)
	}
	if got, err := ProjectInventoryPoolView(now, inventory, VerifiedDeviceAliases{}, state, fence, hosts); err == nil || got != (InventoryPoolView{}) {
		t.Fatalf("missing alias receipt accepted: %+v err=%v", got, err)
	}
	if got, err := ProjectInventoryPoolView(aliases.ValidUntil(), inventory, aliases, state, fence, hosts); err == nil || got != (InventoryPoolView{}) {
		t.Fatalf("expired alias receipt accepted: %+v err=%v", got, err)
	}
	for _, tc := range []struct {
		name string
		at   time.Time
		s    VerifiedDeviceStateArtifacts
	}{
		{"missing state", now, VerifiedDeviceStateArtifacts{}},
		{"state expires before aliases", state.ValidUntil(), state},
		{"different inventory digest", now, func() VerifiedDeviceStateArtifacts {
			v := state
			v.inventoryDigest = "different"
			return v
		}()},
		{"different inventory signer", now, func() VerifiedDeviceStateArtifacts {
			v := state
			v.inventorySignerHash = "different"
			return v
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := ProjectInventoryPoolView(tc.at, inventory, aliases, tc.s, fence, hosts); err == nil || got != (InventoryPoolView{}) {
				t.Fatalf("unproven device state accepted: %+v err=%v", got, err)
			}
		})
	}
	// Same device count, same revision, different signed declaration.
	e.Inventory.Devices[0].State = "ACTIVE"
	signTopology(t, &e, inventoryKey, aliasKey)
	changed, err := VerifyInventory(now, e.Inventory, e.InventorySignature, p.Inventory)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ProjectInventoryPoolView(now, changed, aliases, state, fence, hosts); err == nil || got != (InventoryPoolView{}) {
		t.Fatalf("different inventory receipt accepted: %+v err=%v", got, err)
	}
}
