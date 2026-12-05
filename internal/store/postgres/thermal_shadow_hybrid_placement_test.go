package postgres

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/pdtest"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

func hybridPlacementFixture(t *testing.T, s AllocationGPUReadScope, host hostidentity.ObservationScope, l AllocationGPUCreateLineage) (pd.InventoryPoolBinding, thermalHybridAuthority, pd.InventoryPoolEvidence, provider.JobDRAClaimRoster, []ThermalShadowClaimSource) {
	t.Helper()
	b := pd.InventoryPoolBinding{Scope: pd.Scope{Tenant: s.TenantID, Project: s.ProjectID, Pool: s.PoolID, Model: "model", GPU: "gpu", Shape: "shape", Fabric: "fabric"}, ProviderID: s.ProviderID, ClusterUID: "physical-cluster-uid"}
	now := time.Now().UTC().Add(-time.Second)
	a, e := pdtest.SignedPool(t, now, b, host.NodeUID)
	roster, sources := jobPlacementFixture(s, l, []hostidentity.ObservationScope{host})
	g := pd.PoolGrantSnapshot{GrantID: a.Revision, ClusterScope: host.ClusterScope, Subject: "spiffe://fixture/pool-reader", Service: "pool-reader", ProjectVersion: 1, PoolVersion: 1, ProviderVersion: a.ProviderVersion, Fence: a.Fence, ObservedAt: now, ExpiresAt: now.Add(30 * time.Second)}
	return b, thermalHybridAuthority{Grant: g, Authority: a, Routes: []poolHostBinding{{Binding: sources[0].Binding, NodeName: sources[0].Query.Devices.Pod.ExpectedNodeName}}}, e, roster, sources
}

// Real signing and exact scoped comparison over synthetic external samples.
// If provided, the hold and CREATE/pin callbacks are real repository reads.
func hybridJobCollector(s AllocationGPUReadScope, facility string, roster provider.JobDRAClaimRoster, sources []ThermalShadowClaimSource, e pd.InventoryPoolEvidence,
	readHold func(context.Context) (ThermalShadowHoldStatus, error), readLineage func(context.Context) (AllocationGPUCreateLineage, error), unknown bool,
) func(context.Context, thermalDeviceProjector) (ThermalShadowJobPlacementObservation, error) {
	return func(ctx context.Context, project thermalDeviceProjector) (ThermalShadowJobPlacementObservation, error) {
		return collectThermalShadowJobPlacement(ctx, s, facility, sources, 10*time.Second, readHold, readLineage,
			func(context.Context, provider.KubernetesJobQuery) (provider.JobDRAClaimRoster, error) {
				return roster, nil
			},
			func(ctx context.Context, src ThermalShadowClaimSource) (ThermalShadowPlacementObservation, error) {
				l, err := readLineage(ctx)
				if err != nil {
					return ThermalShadowPlacementObservation{}, err
				}
				h, err := readHold(ctx)
				if err != nil {
					return ThermalShadowPlacementObservation{}, err
				}
				p := jobPlacementMember(s, l, h, roster, src)
				g, a := e.Inventory.Devices[0], e.Aliases.Aliases[0]
				p.ScheduledDevices[0].Driver, p.ScheduledDevices[0].Pool, p.ScheduledDevices[0].Device = g.Driver, g.Pool, g.Device
				p.ScheduledDevices[0].SliceUID, p.ScheduledDevices[0].SliceResourceVersion = g.SliceUID, g.SliceResourceVersion
				claim := src.Query.Devices.Pod.Claim
				now := time.Now().UTC()
				obs := gpuobservation.CorrelatedObservation{Namespace: s.Namespace, NodeUID: p.Host.NodeUID,
					Pods: []gpuobservation.PodIdentity{{Namespace: s.Namespace, Name: claim.PodName, UID: p.PodUID, ResourceVersion: p.PodResourceVersion, NodeName: src.Query.Devices.Pod.ExpectedNodeName}},
					Snapshot: gpuobservation.PodResourceSnapshot{StartedAt: now, FinishedAt: now,
						PluginAssignments: []gpuobservation.PluginAssignment{{Namespace: s.Namespace, Pod: claim.PodName, Container: "model", ResourceName: a.ResourceName, DeviceID: a.PluginDeviceID}},
						ClaimReferences:   []gpuobservation.ClaimAssignment{{Namespace: s.Namespace, Pod: claim.PodName, Container: "model", ClaimNamespace: s.Namespace, ClaimName: claim.ClaimName}}}}
				if unknown {
					v := obs.Snapshot.PluginAssignments[0]
					v.DeviceID = "unmapped"
					obs.Snapshot.PluginAssignments = append(obs.Snapshot.PluginAssignments, v)
				}
				p.PodPluginReferenceCount = len(obs.Snapshot.PluginAssignments)
				p.ObservedAt = now
				o, err := project(AllocationScheduledPluginInputs{Lineage: l, Inputs: provider.ScheduledPluginInputs{Observed: obs, Scheduled: p.ScheduledDevices, ScheduledObservedAt: now}})
				if err != nil {
					return ThermalShadowPlacementObservation{}, err
				}
				p.DeviceOverlap = &o
				return p, nil
			})
	}
}

func TestCollectThermalShadowHybridPlacement(t *testing.T) {
	for _, name := range []string{"exact", "unmapped diagnostic", "foreign project", "foreign pool", "cluster route mismatch", "host subject mismatch", "node name mismatch", "missing route", "grant expired", "grant replacement", "pool revision change", "signer rotation", "route change", "bad inventory signature", "bad alias signature", "authority read denied", "after denied", "cancelled", "missing projection", "short deadline"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s, host, h, _, input := thermalPlacementFixture()
			l := input.Lineage
			l.JobName = "job"
			b, authority, e, roster, sources := hybridPlacementFixture(t, s, host, l)
			switch name {
			case "foreign project":
				b.Scope.Project = "other"
			case "foreign pool":
				b.Scope.Pool = "other"
			case "cluster route mismatch":
				sources[0].Binding.ClusterScope = "foreign"
			case "host subject mismatch":
				sources[0].Binding.Subject = "foreign"
			case "node name mismatch":
				sources[0].Query.Devices.Pod.ExpectedNodeName = "foreign"
			case "missing route":
				authority.Routes = nil
			case "grant expired":
				authority.Grant.ExpiresAt = time.Now().Add(-time.Millisecond)
			case "bad inventory signature":
				e.InventorySignature[0] ^= 1
			case "bad alias signature":
				e.AliasSignature[0] ^= 1
			}
			reads, collects := 0, 0
			auth := func(context.Context) (thermalHybridAuthority, error) {
				reads++
				a := freezeThermalHybridAuthority(authority)
				now := time.Now().UTC()
				a.Authority.ObservedAt, a.Grant.ObservedAt = now, now
				if name == "authority read denied" || (reads == 2 && name == "after denied") {
					return a, errors.New("denied")
				}
				if reads == 2 {
					switch name {
					case "grant replacement":
						a.Grant.GrantID = "replacement"
						a.Authority.Revision = "replacement"
					case "pool revision change":
						a.Grant.Fence.PoolRevision++
						a.Authority.Fence.PoolRevision++
					case "signer rotation":
						a.Authority.Policies.Aliases.PublicKey[0] ^= 1
					case "route change":
						a.Routes[0].Binding.Subject = "foreign"
					case "cancelled":
						cancel()
					}
				}
				return a, nil
			}
			readHold := func(context.Context) (ThermalShadowHoldStatus, error) { return h, nil }
			readLineage := func(context.Context) (AllocationGPUCreateLineage, error) { return l, nil }
			collect := hybridJobCollector(s, h.FacilityID, roster, sources, e, readHold, readLineage, name == "unmapped diagnostic")
			got, err := collectThermalShadowHybridPlacement(ctx, s, b, sources, 10*time.Second, auth,
				func(context.Context, pd.InventoryRevisionFence) (pd.InventoryPoolEvidence, error) { return e, nil },
				func(ctx context.Context, project thermalDeviceProjector) (ThermalShadowJobPlacementObservation, error) {
					collects++
					o, err := collect(ctx, project)
					if err == nil {
						if name == "missing projection" {
							o.Members[0].DeviceOverlap = nil
						}
						if name == "short deadline" {
							o.ValidUntil = time.Now().Add(-time.Second)
						}
					}
					return o, err
				})
			if name == "exact" || name == "unmapped diagnostic" {
				want := 0
				if name == "unmapped diagnostic" {
					want = 1
				}
				if err != nil || reads != 2 || collects != 1 || got.DistinctSignedDeviceCandidates != 1 || got.UnmappedPluginReferences != want ||
					len(got.ConflictingPhysicalCandidates) != 0 || !reflect.DeepEqual(got.DeclaredFreeConflictCandidates, []string{"physical-a"}) || len(got.Job.Members) != 1 || got.Job.Members[0].DeviceOverlap.Devices[0].PluginReferences != 1 ||
					got.Job.Members[0].DeviceOverlap.Devices[0].Result != "MATCHED_CANDIDATE" || !got.ValidUntil.After(time.Now()) ||
					!got.Job.ValidUntil.Equal(got.ValidUntil) || got.Job.Members[0].ValidUntil.After(got.ValidUntil) {
					t.Fatalf("bad hybrid %+v %v", got, err)
				}
				return
			}
			if !errors.Is(err, ErrThermalShadowPlacementUnproven) || !reflect.DeepEqual(got, ThermalShadowHybridPlacement{}) {
				t.Fatalf("accepted candidate %+v %v", got, err)
			}
			switch name {
			case "foreign project", "foreign pool", "cluster route mismatch", "host subject mismatch", "node name mismatch", "missing route", "grant expired", "bad inventory signature", "bad alias signature", "authority read denied":
				if collects != 0 {
					t.Fatal("collection before authorization/signature validation")
				}
			}
		})
	}
}

func TestSummarizeThermalHybridPhysicalConflicts(t *testing.T) {
	s, host, h, _, input := thermalPlacementFixture()
	l := input.Lineage
	l.JobName = "job"
	roster, sources := jobPlacementFixture(s, l, []hostidentity.ObservationScope{host, host})
	for _, name := range []string{"duplicate across pods counted once", "missing overlap", "wrong digest", "wrong host", "wrong claim", "duplicate within pod", "wrong reference count", "unknown result"} {
		t.Run(name, func(t *testing.T) {
			job := ThermalShadowJobPlacementObservation{Lineage: l, Roster: roster, PodPluginReferenceCount: 2}
			for i, src := range sources {
				p := jobPlacementMember(s, l, h, roster, src)
				p.PodPluginReferenceCount = 1
				p.DeviceOverlap = &pd.ClaimDeviceOverlap{InventoryDigest: "inventory", AliasDigest: "alias", NodeUID: host.NodeUID, PodUID: p.PodUID, ClaimUID: p.ClaimUID}
				if i == 0 {
					p.DeviceOverlap.Devices = []pd.ClaimDeviceCandidate{{PhysicalUID: "gpu-a", Scheduled: true, PluginReferences: 1, Result: "MATCHED_CANDIDATE"}}
				} else {
					p.DeviceOverlap.Devices = []pd.ClaimDeviceCandidate{{PhysicalUID: "gpu-a", PluginReferences: 1, Result: "PLUGIN_OUTSIDE_DRA_SET"}, {PhysicalUID: "gpu-b", Scheduled: true, Result: "NOT_OBSERVED"}}
				}
				job.Members = append(job.Members, p)
			}
			p := &job.Members[1]
			switch name {
			case "missing overlap":
				p.DeviceOverlap = nil
			case "wrong digest":
				p.DeviceOverlap.AliasDigest = "other"
			case "wrong host":
				p.DeviceOverlap.NodeUID = "other"
			case "wrong claim":
				p.DeviceOverlap.ClaimUID = "other"
			case "duplicate within pod":
				p.DeviceOverlap.Devices = append(p.DeviceOverlap.Devices, p.DeviceOverlap.Devices[0])
			case "wrong reference count":
				p.PodPluginReferenceCount++
			case "unknown result":
				p.DeviceOverlap.Devices[1].Result = "READY"
			}
			got, err := summarizeThermalHybridPlacement(job, pd.InventoryRevisionFence{}, "inventory", "alias")
			if name == "duplicate across pods counted once" {
				if err != nil || got.DistinctSignedDeviceCandidates != 2 || !reflect.DeepEqual(got.ConflictingPhysicalCandidates, []string{"gpu-a"}) {
					t.Fatalf("unexpected summary %+v %v", got, err)
				}
			} else if err == nil || !reflect.DeepEqual(got, ThermalShadowHybridPlacement{}) {
				t.Fatalf("bad summary %+v %v", got, err)
			}
		})
	}
}

func checkThermalShadowHybridPlacementPostgres(t *testing.T, ctx context.Context, s AllocationGPUReadScope, host hostidentity.ObservationScope,
	readHold func(context.Context) (ThermalShadowHoldStatus, error), readLineage func(context.Context) (AllocationGPUCreateLineage, error)) {
	t.Helper()
	h, err := readHold(ctx)
	if err != nil {
		t.Fatal(err)
	}
	l, err := readLineage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, a, e, roster, sources := hybridPlacementFixture(t, s, host, l)
	auth := func(context.Context) (thermalHybridAuthority, error) {
		v := a
		now := time.Now().UTC()
		v.Grant.ObservedAt, v.Authority.ObservedAt = now, now
		return v, nil
	}
	got, err := collectThermalShadowHybridPlacement(ctx, s, b, sources, 10*time.Second, auth,
		func(context.Context, pd.InventoryRevisionFence) (pd.InventoryPoolEvidence, error) { return e, nil },
		hybridJobCollector(s, h.FacilityID, roster, sources, e, readHold, readLineage, false))
	if err != nil || got.DistinctSignedDeviceCandidates != 1 || got.Job.PodPluginReferenceCount != 1 || len(got.ConflictingPhysicalCandidates) != 0 || !reflect.DeepEqual(got.DeclaredFreeConflictCandidates, []string{"physical-a"}) ||
		len(got.Job.DeclaredHostsWithoutObservation) != 1 || got.Job.Members[0].DeviceOverlap.Devices[0].Result != "MATCHED_CANDIDATE" {
		t.Fatalf("hybrid DB comparison %+v %v", got, err)
	}
	if after, err := readHold(ctx); err != nil || !reflect.DeepEqual(h, after) {
		t.Fatalf("hybrid changed hold %+v %v", after, err)
	}
	t.Log("thermal_shadow_hybrid_placement=PASS postgres=real signatures=real pool_authority=synthetic external_observations=synthetic dual_refs=2 distinct_candidate=1 hold=unchanged physical_use=false")
}
