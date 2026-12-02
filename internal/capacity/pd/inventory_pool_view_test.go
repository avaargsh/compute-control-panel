package pd

import (
	"context"
	"crypto/ed25519"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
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
	t.Run("read brackets trusted authority", func(t *testing.T) {
		binding := InventoryPoolBinding{Scope: fence.Scope, ProviderID: fence.ProviderID, ClusterUID: fence.ClusterUID}
		authority := InventoryPoolAuthority{
			Fence: fence, Policies: policies, Hosts: hosts, Revision: "grant-revision-1",
			ProviderVersion: 1, Registered: true, ObservedAt: now,
		}
		for _, tc := range []struct {
			name   string
			change func(*InventoryPoolAuthority)
			fail   bool
		}{
			{"unchanged authority", func(_ *InventoryPoolAuthority) {}, false},
			{"grant revision changed", func(a *InventoryPoolAuthority) { a.Revision = "grant-revision-2" }, true},
			{"provider draining", func(a *InventoryPoolAuthority) { a.Registered = false }, true},
			{"provider version changed", func(a *InventoryPoolAuthority) { a.ProviderVersion++ }, true},
			{"pool revision changed", func(a *InventoryPoolAuthority) { a.Fence.PoolRevision++ }, true},
			{"signer policy changed", func(a *InventoryPoolAuthority) { a.Policies.Health.KeyID = "new-health-key" }, true},
			{"host coverage changed", func(a *InventoryPoolAuthority) { a.Hosts = nil }, true},
			{"clock rollback", func(a *InventoryPoolAuthority) { a.ObservedAt = now.Add(-time.Second) }, true},
			{"evidence expired during read", func(a *InventoryPoolAuthority) { a.ObservedAt = view.Coverage.ExpiresAt }, true},
			{"authority window expired", func(a *InventoryPoolAuthority) { a.ObservedAt = now.Add(30 * time.Second) }, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resolves, reads := 0, 0
				got, err := ReadInventoryPoolView(context.Background(), binding,
					func(_ context.Context, b InventoryPoolBinding) (InventoryPoolAuthority, error) {
						if b != binding {
							t.Fatal("authority binding changed")
						}
						resolves++
						a := authority
						if resolves == 2 {
							tc.change(&a)
						}
						return a, nil
					},
					func(_ context.Context, f InventoryRevisionFence) (InventoryPoolEvidence, error) {
						if f != fence {
							t.Fatal("evidence fence changed")
						}
						reads++
						return query, nil
					}, 30*time.Second)
				if resolves != 2 || reads != 1 {
					t.Fatalf("unexpected call sequence: resolves=%d reads=%d", resolves, reads)
				}
				if tc.fail {
					if err == nil || got != (InventoryPoolView{}) {
						t.Fatalf("changed authority published: %+v err=%v", got, err)
					}
				} else if err != nil || got != view {
					t.Fatalf("valid query differs: %+v err=%v", got, err)
				}
			})
		}
		for _, revokeFirst := range []bool{true, false} {
			resolves, reads := 0, 0
			got, err := ReadInventoryPoolView(context.Background(), binding,
				func(_ context.Context, _ InventoryPoolBinding) (InventoryPoolAuthority, error) {
					resolves++
					if revokeFirst || resolves == 2 {
						return InventoryPoolAuthority{}, ErrUnproven
					}
					return authority, nil
				},
				func(_ context.Context, _ InventoryRevisionFence) (InventoryPoolEvidence, error) {
					reads++
					return query, nil
				}, 30*time.Second)
			if err == nil || got != (InventoryPoolView{}) || (revokeFirst && reads != 0) || (!revokeFirst && reads != 1) {
				t.Fatalf("revoked authority not rejected: first=%v reads=%d got=%+v err=%v", revokeFirst, reads, got, err)
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if got, err := ReadInventoryPoolView(ctx, binding,
			func(_ context.Context, _ InventoryPoolBinding) (InventoryPoolAuthority, error) {
				t.Fatal("cancelled read resolved authority")
				return authority, nil
			},
			func(_ context.Context, _ InventoryRevisionFence) (InventoryPoolEvidence, error) {
				t.Fatal("cancelled read fetched evidence")
				return query, nil
			}, 30*time.Second); err == nil || got != (InventoryPoolView{}) {
			t.Fatalf("cancelled read accepted: %+v err=%v", got, err)
		}
	})
	t.Run("query rechecks scoped host receipts", func(t *testing.T) {
		binding := InventoryPoolBinding{Scope: fence.Scope, ProviderID: fence.ProviderID, ClusterUID: fence.ClusterUID}
		scope := hostidentity.ObservationScope{TenantID: fence.Scope.Tenant, HostID: "host-a", ProviderID: fence.ProviderID, ClusterScope: "trusted-cluster-route", NodeUID: "node-a"}
		observe := func(at time.Time, seq int64) hostidentity.HostLivenessReceipt {
			t.Helper()
			h := hostidentity.HeartbeatObservation{
				Scope: scope, Epoch: 1, Sequence: seq, ObservedAt: at.Add(-2 * time.Millisecond),
				LastRecordedAt: now.Add(-time.Second),
				Freshness:      hostidentity.HeartbeatFreshness{State: hostidentity.HeartbeatFresh, ExpiresAt: now.Add(5 * time.Second)},
			}
			lease := hostidentity.NodeLeaseEvidence{
				Scope: scope, ObservedAt: at.Add(-time.Millisecond), ExpiresAt: now.Add(5 * time.Second),
				NodeResourceVersion: "1", LeaseUID: "lease-a", LeaseResourceVersion: "2", Fresh: true,
			}
			n := 0
			got, err := hostidentity.ObserveHostLiveness(context.Background(), scope, func(context.Context) (hostidentity.HeartbeatObservation, error) {
				n++
				if n == 2 {
					h.ObservedAt = at
				}
				return h, nil
			}, func(context.Context) (hostidentity.NodeLeaseEvidence, error) { return lease, nil }, 10*time.Second)
			receipt, ok := got.Receipt()
			if err != nil || !ok {
				t.Fatalf("receipt missing: %+v err=%v", got, err)
			}
			return receipt
		}
		first := PoolHostObservation{Route: PoolHostRoute{Pool: binding, Host: scope}, Receipt: observe(now, 1)}
		second := first
		second.Receipt = observe(now.Add(time.Millisecond), 1)
		for _, tc := range []struct {
			name   string
			change func(*InventoryPoolHostAuthority)
			fail   bool
		}{
			{"same receipt source with fresh timestamp", func(*InventoryPoolHostAuthority) {}, false},
			{"changed heartbeat", func(a *InventoryPoolHostAuthority) { a.Hosts[0].Receipt = observe(now.Add(time.Millisecond), 2) }, true},
			{"host removed", func(a *InventoryPoolHostAuthority) { a.Hosts = nil }, true},
			{"duplicate host", func(a *InventoryPoolHostAuthority) { a.Hosts = append(a.Hosts, a.Hosts[0]) }, true},
			{"foreign project route", func(a *InventoryPoolHostAuthority) { a.Hosts[0].Route.Pool.Scope.Project = "foreign" }, true},
			{"foreign physical cluster", func(a *InventoryPoolHostAuthority) { a.Hosts[0].Route.Pool.ClusterUID = "foreign" }, true},
			{"different cluster route", func(a *InventoryPoolHostAuthority) { a.Hosts[0].Route.Host.ClusterScope = "foreign" }, true},
			{"raw coverage injection", func(a *InventoryPoolHostAuthority) { a.Authority.Hosts = hosts }, true},
			{"provider draining", func(a *InventoryPoolHostAuthority) { a.Authority.Registered = false }, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				calls := 0
				got, err := ReadInventoryPoolViewWithHosts(context.Background(), binding,
					func(context.Context, InventoryPoolBinding) (InventoryPoolHostAuthority, error) {
						calls++
						a := InventoryPoolHostAuthority{
							Authority: InventoryPoolAuthority{Fence: fence, Policies: policies, Revision: "grant-1", ProviderVersion: 1, Registered: true, ObservedAt: now},
							Hosts:     []PoolHostObservation{first},
						}
						if calls == 2 {
							a.Authority.ObservedAt = now.Add(time.Millisecond)
							a.Hosts[0] = second
							tc.change(&a)
						}
						return a, nil
					}, func(context.Context, InventoryRevisionFence) (InventoryPoolEvidence, error) { return query, nil }, 30*time.Second)
				if calls != 2 {
					t.Fatalf("authority calls=%d", calls)
				}
				if tc.fail {
					if err == nil || got != (InventoryPoolView{}) {
						t.Fatalf("unsafe query: %+v err=%v", got, err)
					}
				} else if err != nil || got != view {
					t.Fatalf("expected original projection: %+v err=%v", got, err)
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
