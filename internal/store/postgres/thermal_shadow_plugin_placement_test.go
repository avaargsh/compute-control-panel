package postgres

import (
	"context"
	"crypto/ed25519"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

const thermalPluginResource = "vendor.example/gpu"

type thermalPluginKubelet struct{}

func (thermalPluginKubelet) List(context.Context) (*gpuobservation.PodResourcesResponse, error) {
	return nil, errors.New("synthetic collector must not call kubelet")
}

func pluginThermalFixture(t *testing.T, s AllocationGPUReadScope, host hostidentity.ObservationScope) (pd.InventoryPoolBinding, thermalPluginAuthority, pd.PluginOnlyInventoryClaim, []byte, []ThermalShadowPluginSource) {
	t.Helper()
	now := time.Now().UTC()
	scope := pd.Scope{Tenant: s.TenantID, Project: s.ProjectID, Pool: s.PoolID, Model: "model", GPU: "gpu", Shape: "shape", Fabric: "fabric"}
	b := pd.InventoryPoolBinding{Scope: scope, ProviderID: s.ProviderID, ClusterUID: "physical-cluster"}
	f := pd.InventoryRevisionFence{Scope: scope, ProviderID: s.ProviderID, ClusterUID: b.ClusterUID, PoolRevision: 7, TopologyRevision: 9}
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	meta := pd.SourceMeta{Scope: scope, ProviderID: s.ProviderID, ClusterUID: b.ClusterUID, KeyID: "plugin-key", AdapterID: "plugin-only", PoolRevision: 7, TopologyRevision: 9, ObservedAtMillis: now.Add(-time.Second).UnixMilli()}
	policy := pd.SourcePolicy{Scope: scope, ProviderID: s.ProviderID, ClusterUID: b.ClusterUID, KeyID: meta.KeyID, AdapterID: meta.AdapterID, PublicKey: pub, ValidFrom: now.Add(-time.Minute), ValidUntil: now.Add(time.Minute), MaxAge: 30 * time.Second}
	claim := pd.PluginOnlyInventoryClaim{Source: meta, Complete: true, Devices: []pd.PluginOnlyDevice{{PhysicalUID: "physical-a", NodeUID: host.NodeUID, ResourceName: thermalPluginResource, PluginDeviceID: "opaque", State: "FREE", WholeDevice: true}}}
	payload, err := pd.PluginOnlyInventorySigningBytes(claim)
	if err != nil {
		t.Fatal(err)
	}
	bind := hostidentity.Binding{HostID: host.HostID, ProviderID: host.ProviderID, ClusterScope: host.ClusterScope, NodeUID: host.NodeUID, Subject: "spiffe://fixture/host"}
	src := ThermalShadowPluginSource{Binding: bind, NodeName: "node-a", Kubelet: thermalPluginKubelet{}}
	grant := pd.PoolGrantSnapshot{GrantID: "grant", ClusterScope: host.ClusterScope, Subject: "spiffe://fixture/pool-reader", Service: "pool-reader", ProjectVersion: 1, PoolVersion: 2, ProviderVersion: 3, Fence: f, ObservedAt: now, ExpiresAt: now.Add(30 * time.Second)}
	return b, thermalPluginAuthority{Grant: grant, Policy: policy, Routes: []poolHostBinding{{Binding: bind, NodeName: src.NodeName}}}, claim, ed25519.Sign(key, payload), []ThermalShadowPluginSource{src}
}

// Exercise real signature verification and per-Pod projection. The actual
// full scoped Job reader was tested independently in provider; here external
// API/kubelet/authority facts are synthetic, exercising the repository bracket.
func pluginThermalJob(ctx context.Context, q provider.KubernetesJobQuery, inv pd.VerifiedPluginOnlyInventory, fence pd.InventoryRevisionFence, src []provider.JobPluginNodeSource, unknown bool) (provider.JobPluginPlacement, error) {
	now := time.Now().UTC()
	job := provider.JobPluginPlacement{Roster: provider.JobPluginRoster{Job: provider.KubernetesResourceRef{Namespace: q.Namespace, Name: q.JobName, UID: q.ExpectedJobUID, ResourceVersion: "job-rv"}, PodListResourceVersion: "list-rv", ResourceName: thermalPluginResource},
		PoolFence: fence, InventoryDigest: inv.ContentDigest(), ObservedFrom: now, ValidUntil: now.Add(5 * time.Second)}
	if len(src) != 1 {
		return provider.JobPluginPlacement{}, errors.New("unexpected route")
	}
	node := src[0]
	observed := gpuobservation.CorrelatedObservation{Namespace: q.Namespace, NodeUID: node.NodeUID, NodeResourceVersion: "node-rv", Snapshot: gpuobservation.PodResourceSnapshot{StartedAt: now, FinishedAt: now}}
	for _, id := range []string{"pod-a", "pod-b"} {
		p := gpuobservation.PodIdentity{Namespace: q.Namespace, Name: id, UID: id + "-uid", ResourceVersion: "pod-rv", NodeName: node.NodeName}
		job.Roster.Members = append(job.Roster.Members, provider.JobPluginMember{Pod: provider.KubernetesResourceRef{Namespace: q.Namespace, Name: p.Name, UID: p.UID, ResourceVersion: p.ResourceVersion}, NodeName: node.NodeName, Demand: []provider.JobPluginContainerDemand{{Container: "worker", References: 1}}})
		observed.Pods = append(observed.Pods, p)
		device := "opaque"
		if unknown {
			device = "unmapped"
		}
		observed.Snapshot.PluginAssignments = append(observed.Snapshot.PluginAssignments, gpuobservation.PluginAssignment{Namespace: q.Namespace, Pod: p.Name, Container: "worker", ResourceName: thermalPluginResource, DeviceID: device})
	}
	for _, p := range observed.Pods {
		got, err := pd.ProjectPluginOnlyPodCandidates(time.Now().UTC(), inv, fence, node.NodeUID, q.Namespace, p, observed, 5*time.Second)
		if err != nil || ctx.Err() != nil {
			return provider.JobPluginPlacement{}, errors.New("projection denied")
		}
		job.ValidUntil = minTime(job.ValidUntil, got.ValidUntil)
		job.Members = append(job.Members, got)
	}
	for i := range job.Members {
		job.Members[i].ValidUntil = job.ValidUntil
	}
	job.ObservedThrough = time.Now().UTC()
	if unknown {
		job.UnmappedPluginReferences = 2
	} else {
		job.DistinctSignedDeviceCandidates = 1
		job.ConflictingPhysicalCandidates = []string{"physical-a"}
		job.DeclaredFreeConflictCandidates = []string{"physical-a"}
	}
	return job, nil
}

func syntheticPluginLive(ctx context.Context, host hostidentity.ObservationScope, recorded, deadline time.Time, sequence int64, leaseVersion string) (hostidentity.HostLiveness, error) {
	now := time.Now().UTC()
	hb := hostidentity.HeartbeatObservation{Scope: host, Epoch: 1, Sequence: sequence, ObservedAt: now, LastRecordedAt: recorded,
		Freshness: hostidentity.HeartbeatFreshness{State: hostidentity.HeartbeatFresh, ExpiresAt: deadline}}
	lease := hostidentity.NodeLeaseEvidence{Scope: host, ObservedAt: now, ExpiresAt: deadline, NodeResourceVersion: "node-rv", LeaseUID: "lease", LeaseResourceVersion: leaseVersion, Fresh: true}
	return hostidentity.ObserveHostLiveness(ctx, host, func(context.Context) (hostidentity.HeartbeatObservation, error) { return hb, nil }, func(context.Context) (hostidentity.NodeLeaseEvidence, error) { return lease, nil }, 10*time.Second)
}

func TestCollectThermalShadowPluginPlacement(t *testing.T) {
	for _, mode := range []string{"match", "unknown physical", "expired historical declaration", "undeclared", "foreign scope", "route subject mismatch", "route missing", "duplicate source", "grant expired", "bad signature", "wrong signer", "grant replaced", "pool revision drift", "policy rotated", "route revoked", "policy slice mutation", "hold denied", "hold drift", "hold slice mutation", "lineage drift", "wrong create", "wrong generation", "bare liveness", "foreign liveness", "heartbeat drift", "Lease drift", "collector denied", "wrong Job", "wrong digest", "wrong member version", "wrong member node", "partial roster", "host identity reuse", "node identity reuse", "extra source", "expired result", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s, host, h, _, input := thermalPlacementFixture()
			l := input.Lineage
			l.JobName = "job"
			l.WorkloadVersion = 1
			b, a, c, sig, sources := pluginThermalFixture(t, s, host)
			start := time.Now().UTC()
			deadline := start.Add(4 * time.Second)
			recorded := start.Add(-time.Second)
			switch mode {
			case "expired historical declaration":
				h.EvidenceExpired = true
			case "undeclared":
				h.HostCharges = h.HostCharges[3:]
			case "host identity reuse":
				h.HostCharges[0].Host.NodeUID = "previous-node"
			case "node identity reuse":
				h.HostCharges[0].Host.HostID = "previous-host"
			case "foreign scope":
				b.Scope.Project = "another"
			case "route subject mismatch":
				sources[0].Binding.Subject = "other"
			case "route missing":
				a.Routes = nil
			case "duplicate source":
				sources = append(sources, sources[0])
			case "grant expired":
				a.Grant.ExpiresAt = start.Add(-time.Millisecond)
			case "bad signature":
				sig[0] ^= 1
			case "wrong signer":
				a.Policy.PublicKey[0] ^= 1
			case "wrong create":
				l.Request.OperationID = "other"
			case "wrong generation":
				l.Request.DesiredGeneration++
			case "extra source":
				extra := sources[0]
				extra.Binding.HostID = "extra"
				extra.Binding.NodeUID = "extra-uid"
				extra.NodeName = "extra-node"
				sources = append(sources, extra)
				a.Routes = append(a.Routes, poolHostBinding{Binding: extra.Binding, NodeName: extra.NodeName})
			case "canceled":
				cancel()
			}
			authorities, holds, lineages, lives, collections := 0, 0, 0, 0, 0
			readAuthority := func(context.Context) (thermalPluginAuthority, error) {
				authorities++
				out := a
				out.Grant.ObservedAt = time.Now().UTC()
				if authorities == 2 {
					switch mode {
					case "grant replaced":
						out.Grant.GrantID = "other"
					case "pool revision drift":
						out.Grant.Fence.PoolRevision++
					case "policy rotated":
						out.Policy.KeyID = "other"
					case "route revoked":
						out.Routes = nil
					case "policy slice mutation":
						out.Policy.PublicKey[0] ^= 1
					}
				}
				return out, nil
			}
			readHold := func(context.Context) (ThermalShadowHoldStatus, error) {
				holds++
				v := h
				if mode == "hold denied" {
					return v, errors.New("denied")
				}
				if holds == 2 {
					switch mode {
					case "hold drift":
						v.DemandSHA256 = "other"
					case "hold slice mutation":
						v.HostCharges[0].Watts++
					}
				}
				return v, nil
			}
			readLineage := func(context.Context) (AllocationGPUCreateLineage, error) {
				lineages++
				v := l
				if lineages == 2 && mode == "lineage drift" {
					v.AllocationVersion++
				}
				return v, nil
			}
			live := func(ctx context.Context, src ThermalShadowPluginSource) (hostidentity.HostLiveness, error) {
				lives++
				scope := pluginSourceHost(s, src)
				seq := int64(1)
				lease := "lease-rv"
				switch mode {
				case "bare liveness":
					return hostidentity.HostLiveness{Corroborated: true, ExpiresAt: deadline}, nil
				case "foreign liveness":
					scope.ClusterScope = "foreign"
				case "heartbeat drift":
					if lives > 1 {
						seq++
					}
				case "Lease drift":
					if lives > 1 {
						lease = "other"
					}
				}
				return syntheticPluginLive(ctx, scope, recorded, deadline, seq, lease)
			}
			collect := func(ctx context.Context, q provider.KubernetesJobQuery, inv pd.VerifiedPluginOnlyInventory, f pd.InventoryRevisionFence, src []provider.JobPluginNodeSource) (provider.JobPluginPlacement, error) {
				collections++
				if q != jobRosterQuery(l) {
					t.Fatal("wrong query from durable lineage")
				}
				if mode == "collector denied" {
					return provider.JobPluginPlacement{}, errors.New("denied")
				}
				if mode == "extra source" {
					src = src[:1] // simulate a collector omitting an authorized route
				}
				v, err := pluginThermalJob(ctx, q, inv, f, src, mode == "unknown physical")
				switch mode {
				case "wrong Job":
					v.Roster.Job.UID = "other"
				case "wrong digest":
					v.InventoryDigest = "other"
				case "wrong member version":
					v.Members[0].PodResourceVersion = "other"
				case "wrong member node":
					v.Members[0].NodeUID = "other"
				case "partial roster":
					v.Members = v.Members[:1]
				case "expired result":
					v.ValidUntil = time.Now().UTC()
				}
				return v, err
			}
			got, err := collectThermalShadowPluginPlacement(ctx, s, h.FacilityID, thermalPluginResource, b, sources, 10*time.Second, readAuthority,
				func(context.Context, pd.InventoryRevisionFence) (pd.PluginOnlyInventoryClaim, []byte, error) {
					return c, sig, nil
				}, readHold, readLineage, live, collect)
			switch mode {
			case "match", "unknown physical", "expired historical declaration":
				if err != nil || len(got.Hosts) != 1 || got.Hosts[0].Host != host || len(got.Hosts[0].PodUIDs) != 2 || got.Hosts[0].Result != ThermalDeclaredHostMatch || len(got.Hosts[0].DeclaredHostCharges) != 3 ||
					len(got.DeclaredHostsWithoutObservation) != 1 || len(got.UndeclaredHosts) != 0 || got.DeclarationExpired != h.EvidenceExpired ||
					got.Lineage != l || got.DemandSHA256 != h.DemandSHA256 || !got.ValidUntil.Equal(deadline) || !got.Placement.ValidUntil.Equal(deadline) ||
					authorities != 2 || holds != 2 || lineages != 2 || lives != 2 || collections != 1 {
					t.Fatalf("match %+v %v counts %d/%d/%d/%d/%d", got, err, authorities, holds, lineages, lives, collections)
				}
				if mode == "unknown physical" && (got.Placement.UnmappedPluginReferences != 2 || got.Placement.DistinctSignedDeviceCandidates != 0) {
					t.Fatal("unknown counted as physical")
				}
				got.Hosts[0].DeclaredHostCharges[0].Watts = 1
				if h.HostCharges[0].Watts != 4000 {
					t.Fatal("historical charge mutated")
				}
			case "undeclared":
				if err != nil || len(got.Hosts) != 1 || got.Hosts[0].Result != ThermalUndeclaredHost || len(got.Hosts[0].DeclaredHostCharges) != 0 || len(got.UndeclaredHosts) != 1 || len(got.DeclaredHostsWithoutObservation) != 1 {
					t.Fatalf("undeclared %+v %v", got, err)
				}
			default:
				if !errors.Is(err, ErrThermalShadowPlacementUnproven) || !reflect.DeepEqual(got, ThermalShadowPluginPlacement{}) {
					t.Fatalf("unsafe result %+v %v", got, err)
				}
				switch mode {
				case "foreign scope", "route subject mismatch", "route missing", "duplicate source", "grant expired", "bad signature", "wrong signer", "hold denied", "wrong create", "wrong generation", "bare liveness", "foreign liveness", "canceled":
					if collections != 0 {
						t.Fatal("invalid inputs reached Job collection")
					}
				}
			}
		})
	}
}

// Multi-Host aggregation is independent of the provider's signed projection.
// Use a synthetic already-collected roster here to isolate historical accounting.
func TestCompareThermalShadowPluginPlacementMultipleHosts(t *testing.T) {
	s, host, h, _, input := thermalPlacementFixture()
	l := input.Lineage
	l.JobName = "job"
	b, a, claim, sig, sources := pluginThermalFixture(t, s, host)
	inv, err := pd.VerifyPluginOnlyInventory(time.Now().UTC(), claim, sig, a.Policy)
	if err != nil || !inv.ValidFor(time.Now().UTC(), a.Grant.Fence) || !a.Grant.ValidFor(b) {
		t.Fatalf("fixture authority: %v", err)
	}
	src := sources[0]
	job, err := pluginThermalJob(t.Context(), jobRosterQuery(l), inv, a.Grant.Fence, []provider.JobPluginNodeSource{{NodeName: src.NodeName, NodeUID: src.Binding.NodeUID, Kubelet: src.Kubelet}}, true)
	if err != nil {
		t.Fatal(err)
	}
	other := h.HostCharges[3].Host
	src.Binding.HostID, src.Binding.NodeUID, src.NodeName = other.HostID, other.NodeUID, "node-b"
	sources = append(sources, src)
	job.Roster.Members[1].NodeName = src.NodeName
	job.Members[1].NodeUID = other.NodeUID
	got, err := compareThermalShadowPluginPlacement(s, h, l, job, sources)
	if err != nil || len(got.Hosts) != 2 || got.Hosts[0].Host != host || got.Hosts[1].Host != other ||
		len(got.Hosts[0].PodUIDs) != 1 || len(got.Hosts[1].PodUIDs) != 1 ||
		len(got.Hosts[0].DeclaredHostCharges) != 3 || len(got.Hosts[1].DeclaredHostCharges) != 1 ||
		got.Hosts[0].Result != ThermalDeclaredHostMatch || got.Hosts[1].Result != ThermalDeclaredHostMatch ||
		len(got.DeclaredHostsWithoutObservation) != 0 || len(got.UndeclaredHosts) != 0 {
		t.Fatalf("multi-Host comparison: %+v %v", got, err)
	}
}

// The existing real PostgreSQL candidate fixture supplies durable current
// CREATE pin and historical hold. Authority, host and external Job data are
// synthetic; the signed plugin candidate projection is real.
func checkThermalShadowPluginPlacementPostgres(t *testing.T, ctx context.Context, s AllocationGPUReadScope, host hostidentity.ObservationScope,
	readHold func(context.Context) (ThermalShadowHoldStatus, error), readLineage func(context.Context) (AllocationGPUCreateLineage, error), current bool) {
	t.Helper()
	h, err := readHold(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, a, c, sig, sources := pluginThermalFixture(t, s, host)
	start := time.Now().UTC()
	auth := func(context.Context) (thermalPluginAuthority, error) {
		v := a
		v.Grant.ObservedAt = time.Now().UTC()
		return v, nil
	}
	readEvidence := func(context.Context, pd.InventoryRevisionFence) (pd.PluginOnlyInventoryClaim, []byte, error) {
		return c, sig, nil
	}
	live := func(ctx context.Context, src ThermalShadowPluginSource) (hostidentity.HostLiveness, error) {
		return syntheticPluginLive(ctx, pluginSourceHost(s, src), start.Add(-time.Second), start.Add(time.Minute), 1, "lease-rv")
	}
	got, err := collectThermalShadowPluginPlacement(ctx, s, h.FacilityID, thermalPluginResource, b, sources, 10*time.Second, auth, readEvidence, readHold, readLineage, live,
		func(ctx context.Context, q provider.KubernetesJobQuery, inv pd.VerifiedPluginOnlyInventory, f pd.InventoryRevisionFence, src []provider.JobPluginNodeSource) (provider.JobPluginPlacement, error) {
			return pluginThermalJob(ctx, q, inv, f, src, false)
		})
	if current {
		if err != nil || len(got.Hosts) != 1 || len(got.Hosts[0].PodUIDs) != 2 || len(got.Hosts[0].DeclaredHostCharges) != 3 || got.Hosts[0].Result != ThermalDeclaredHostMatch ||
			len(got.DeclaredHostsWithoutObservation) != 1 || got.Placement.DistinctSignedDeviceCandidates != 1 || len(got.Placement.ConflictingPhysicalCandidates) != 1 {
			t.Fatalf("plugin DB comparison %+v %v", got, err)
		}
	} else if !errors.Is(err, ErrThermalShadowPlacementUnproven) || !reflect.DeepEqual(got, ThermalShadowPluginPlacement{}) {
		t.Fatalf("non-current plugin DB comparison accepted %+v %v", got, err)
	}
	if after, err := readHold(ctx); err != nil || !reflect.DeepEqual(h, after) {
		t.Fatalf("plugin comparison changed hold %+v %v", after, err)
	}
	if !current {
		t.Log("thermal_shadow_plugin_placement=PASS postgres=real signatures=real pool_authority=synthetic external_observations=synthetic pods=2 hosts=1 historical_charges_once=true hold=unchanged releasing=denied physical_use=false")
	}
}
