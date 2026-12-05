package postgres

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

func thermalPlacementFixture() (AllocationGPUReadScope, hostidentity.ObservationScope, ThermalShadowHoldStatus, provider.DRAMultiSliceQuery, AllocationScheduledPluginInputs) {
	s := AllocationGPUReadScope{TenantID: "tenant", ProjectID: "project", WorkloadID: "workload", AllocationID: "allocation", ProviderID: "provider", PoolID: "pool", Namespace: "namespace"}
	host := hostidentity.ObservationScope{TenantID: s.TenantID, ProviderID: s.ProviderID, HostID: "host-a", ClusterScope: "cluster", NodeUID: "node-uid"}
	other := host
	other.HostID, other.NodeUID = "host-b", "node-b"
	h := ThermalShadowHoldStatus{Held: true, FacilityID: "facility", TopologyRevision: "historical-topology", DemandSHA256: "historical-digest",
		Generation: 1, CreateOperationID: "create", HostCharges: []observation.ThermalHostCharge{
			{Host: host, RackID: "rack-a", Watts: 4000, Scope: observation.ThermalConstraintScope{Kind: observation.ThermalConstraintFacility}},
			{Host: host, RackID: "rack-a", Watts: 4000, Scope: observation.ThermalConstraintScope{Kind: observation.ThermalConstraintDomain, DomainID: "domain"}},
			{Host: host, RackID: "rack-a", Watts: 4000, Scope: observation.ThermalConstraintScope{Kind: observation.ThermalConstraintCDU, SourceID: "source", CDUID: "cdu"}},
			{Host: other, RackID: "rack-b", Watts: 4000, Scope: observation.ThermalConstraintScope{Kind: observation.ThermalConstraintFacility}},
		}}
	q := provider.DRAMultiSliceQuery{ExpectedNodeUID: host.NodeUID, Devices: provider.DRADeviceSetQuery{Pod: provider.DRAPodClaimQuery{
		ExpectedJobUID: "job-uid", ExpectedNodeName: "node-a",
		Claim: provider.DRAClaimQuery{Namespace: s.Namespace, PodName: "pod-a", ExpectedPodUID: "pod-uid", ClaimName: "claim-a", ExpectedClaimUID: "claim-uid"}}}}
	now := time.Now().UTC()
	d := pd.ScheduledDevice{Device: "opaque-driver-device", PodUID: "pod-uid", PodResourceVersion: "pod-rv", ClaimUID: "claim-uid", ClaimResourceVersion: "claim-rv", NodeUID: host.NodeUID}
	input := AllocationScheduledPluginInputs{Lineage: AllocationGPUCreateLineage{Scope: s, JobUID: "job-uid", CreateVersion: 3, AllocationVersion: 2,
		Request: provider.Request{OperationID: h.CreateOperationID, DesiredGeneration: uint64(h.Generation)}},
		Inputs: provider.ScheduledPluginInputs{Scheduled: []pd.ScheduledDevice{d}, ScheduledObservedAt: now,
			Observed: gpuobservation.CorrelatedObservation{NodeUID: host.NodeUID, Namespace: s.Namespace,
				Pods: []gpuobservation.PodIdentity{{Namespace: s.Namespace, Name: "pod-a", UID: d.PodUID, ResourceVersion: d.PodResourceVersion, NodeName: "node-a"}},
				Snapshot: gpuobservation.PodResourceSnapshot{StartedAt: now, FinishedAt: now,
					ClaimReferences: []gpuobservation.ClaimAssignment{{Namespace: s.Namespace, Pod: "pod-a", Container: "container", ClaimNamespace: s.Namespace, ClaimName: "claim-a"}}}}}}
	return s, host, h, q, input
}

func TestCompareThermalShadowPlacement(t *testing.T) {
	for _, name := range []string{"match", "expired declaration", "undeclared", "host replacement", "duplicate node identity", "different create", "different generation", "different allocation", "different job", "different node", "no devices", "mixed claim", "mixed node", "mixed version", "missing pod", "pod replacement", "pod revision", "deleting pod", "missing claim reference", "foreign claim reference", "different claim name", "invalid observation time"} {
		t.Run(name, func(t *testing.T) {
			s, host, h, q, input := thermalPlacementFixture()
			in := &input.Inputs
			switch name {
			case "expired declaration":
				h.EvidenceExpired = true
			case "undeclared":
				h.HostCharges = h.HostCharges[3:]
			case "host replacement":
				h.HostCharges[0].Host.NodeUID = "previous-node"
			case "duplicate node identity":
				h.HostCharges[0].Host.HostID = "another-host"
			case "different create":
				h.CreateOperationID = "old-create"
			case "different generation":
				h.Generation++
			case "different allocation":
				input.Lineage.Scope.AllocationID = "foreign"
			case "different job":
				input.Lineage.JobUID = "successor"
			case "different node":
				in.Observed.NodeUID = "another-node"
			case "no devices":
				in.Scheduled = nil
			case "mixed claim", "mixed node", "mixed version":
				d := in.Scheduled[0]
				switch name {
				case "mixed claim":
					d.ClaimUID = "other"
				case "mixed node":
					d.NodeUID = "other"
				case "mixed version":
					d.ClaimResourceVersion = "other"
				}
				in.Scheduled = append(in.Scheduled, d)
			case "missing pod":
				in.Observed.Pods = nil
			case "pod replacement":
				in.Observed.Pods[0].UID = "successor"
			case "pod revision":
				in.Observed.Pods[0].ResourceVersion = "other"
			case "deleting pod":
				in.Observed.Pods[0].Deleting = true
			case "missing claim reference":
				in.Observed.Snapshot.ClaimReferences = nil
			case "foreign claim reference":
				in.Observed.Snapshot.ClaimReferences[0].ClaimNamespace = "foreign"
			case "different claim name":
				in.Observed.Snapshot.ClaimReferences[0].ClaimName = "different"
			case "invalid observation time":
				in.Observed.Snapshot.FinishedAt = time.Time{}
			}
			got, err := compareThermalShadowPlacement(s, host, h, q, input)
			switch name {
			case "match", "expired declaration":
				if err != nil || got.Result != ThermalDeclaredHostMatch || len(got.DeclaredHostCharges) != 3 ||
					got.DeclarationExpired != h.EvidenceExpired || got.ScheduledDeviceCount != 1 || got.ClaimUID != "claim-uid" {
					t.Fatalf("match %+v %v", got, err)
				}
				got.DeclaredHostCharges[0].Watts = 1
				if h.HostCharges[0].Watts != 4000 {
					t.Fatal("comparison changed historical charge")
				}
			case "undeclared":
				if err != nil || got.Result != ThermalUndeclaredHost || len(got.DeclaredHostCharges) != 0 {
					t.Fatalf("undeclared %+v %v", got, err)
				}
			default:
				if !errors.Is(err, ErrThermalShadowPlacementUnproven) || !reflect.DeepEqual(got, ThermalShadowPlacementObservation{}) {
					t.Fatalf("accepted unproven observation %+v %v", got, err)
				}
			}
		})
	}
}

func TestThermalShadowPlacementRetainsScopedReferences(t *testing.T) {
	s, host, h, q, input := thermalPlacementFixture()
	c := q.Devices.Pod.Claim
	input.Inputs.Observed.Snapshot.PluginAssignments = []gpuobservation.PluginAssignment{
		{Namespace: s.Namespace, Pod: c.PodName, Container: "model", ResourceName: "vendor.example/gpu", DeviceID: "opaque-plugin-id"},
		{Namespace: s.Namespace, Pod: "unrelated", Container: "model", ResourceName: "vendor.example/gpu", DeviceID: "other"},
	}
	got, err := compareThermalShadowPlacement(s, host, h, q, input)
	if err != nil || got.PodPluginReferenceCount != 1 || !reflect.DeepEqual(got.ScheduledDevices, input.Inputs.Scheduled) {
		t.Fatalf("scoped references %+v %v", got, err)
	}
	got.ScheduledDevices[0].Device = "changed"
	if input.Inputs.Scheduled[0].Device == "changed" {
		t.Fatal("mutated source device list")
	}
}

func TestCollectThermalShadowPlacementFence(t *testing.T) {
	for _, name := range []string{"stable", "undeclared", "invalid window", "wrong tenant", "wrong provider", "wrong node", "hold denied", "hold drift", "hold expiry transition", "bare liveness", "foreign liveness", "changed heartbeat", "lease revision drift", "stale post liveness", "collection denied", "lineage drift", "cancelled"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s, host, h, q, input := thermalPlacementFixture()
			start := time.Now().UTC()
			window := 5 * time.Second
			switch name {
			case "undeclared":
				h.HostCharges = h.HostCharges[3:]
			case "invalid window":
				window = time.Minute
			case "wrong tenant":
				host.TenantID = "foreign"
			case "wrong provider":
				host.ProviderID = "foreign"
			case "wrong node":
				q.ExpectedNodeUID = "foreign"
			}
			holds, lives, collects, lineages := 0, 0, 0, 0
			hold := func(context.Context) (ThermalShadowHoldStatus, error) {
				holds++
				out := h
				if name == "hold denied" {
					return out, errors.New("denied")
				}
				if holds == 2 {
					if name == "hold drift" {
						out.DemandSHA256 = "changed"
					}
					if name == "hold expiry transition" {
						out.EvidenceExpired = true
					}
				}
				return out, nil
			}
			liveness := func(ctx context.Context) (hostidentity.HostLiveness, error) {
				lives++
				if name == "bare liveness" {
					return hostidentity.HostLiveness{Corroborated: true, ExpiresAt: start.Add(time.Minute)}, nil
				}
				scope := host
				if name == "foreign liveness" {
					scope.ClusterScope = "foreign"
				}
				now := time.Now().UTC()
				if name == "stale post liveness" && lives == 2 {
					now = start.Add(-time.Millisecond)
				}
				hb := hostidentity.HeartbeatObservation{Scope: scope, Epoch: 1, Sequence: 1, ObservedAt: now, LastRecordedAt: start.Add(-time.Second),
					Freshness: hostidentity.HeartbeatFreshness{State: hostidentity.HeartbeatFresh, ExpiresAt: start.Add(time.Minute)}}
				lease := hostidentity.NodeLeaseEvidence{Scope: scope, ObservedAt: now, ExpiresAt: start.Add(time.Minute),
					NodeResourceVersion: "node-rv", LeaseUID: "lease", LeaseResourceVersion: "lease-rv", Fresh: true}
				if lives == 2 && name == "changed heartbeat" {
					hb.Sequence++
				}
				if lives == 2 && name == "lease revision drift" {
					lease.LeaseResourceVersion = "changed"
				}
				return hostidentity.ObserveHostLiveness(ctx, scope, func(context.Context) (hostidentity.HeartbeatObservation, error) {
					return hb, nil
				}, func(context.Context) (hostidentity.NodeLeaseEvidence, error) { return lease, nil }, window)
			}
			collect := func(context.Context) (AllocationScheduledPluginInputs, error) {
				collects++
				now := time.Now().UTC()
				input.Inputs.ScheduledObservedAt = now
				input.Inputs.Observed.Snapshot.StartedAt = now
				input.Inputs.Observed.Snapshot.FinishedAt = now
				if name == "collection denied" {
					return input, errors.New("denied")
				}
				return input, nil
			}
			lineage := func(context.Context) (AllocationGPUCreateLineage, error) {
				lineages++
				out := input.Lineage
				if name == "lineage drift" {
					out.CreateVersion++
				}
				if name == "cancelled" {
					cancel()
				}
				return out, nil
			}
			got, err := collectThermalShadowPlacement(ctx, s, host, h.FacilityID, q, window, hold, liveness, collect, lineage)
			if name == "stable" || name == "undeclared" {
				want := ThermalDeclaredHostMatch
				if name == "undeclared" {
					want = ThermalUndeclaredHost
				}
				if err != nil || got.Result != want || holds != 2 || lives != 2 || collects != 1 || lineages != 1 ||
					!got.ValidUntil.After(got.ObservedAt) || got.ValidUntil.After(start.Add(window+time.Second)) {
					t.Fatalf("comparison %+v %v reads=%d/%d/%d/%d", got, err, holds, lives, collects, lineages)
				}
				return
			}
			if !errors.Is(err, ErrThermalShadowPlacementUnproven) || !reflect.DeepEqual(got, ThermalShadowPlacementObservation{}) {
				t.Fatalf("accepted unproven observation %+v %v", got, err)
			}
			if (name == "invalid window" || name == "wrong tenant" || name == "wrong provider" || name == "wrong node" || name == "hold denied" || name == "bare liveness" || name == "foreign liveness") && collects != 0 {
				t.Fatal("collection began before scope and liveness validation")
			}
		})
	}
}

// Real reservation, CREATE and pin readbacks; synthetic Kubernetes/kubelet
// and host freshness snapshots. No live device preparation is asserted.
func checkThermalShadowPlacementPostgres(t *testing.T, ctx context.Context, db *sql.DB, r *Repository,
	b observation.ThermalAllocationBinding, facility string, host hostidentity.ObservationScope) {
	t.Helper()
	sc := b.Scope
	s := AllocationGPUReadScope{TenantID: sc.TenantID, ProjectID: sc.ProjectID, WorkloadID: sc.WorkloadID, AllocationID: sc.AllocationID, ProviderID: sc.ProviderID, PoolID: sc.PoolID, Namespace: "gpu-" + randomSuffix(t)}
	job, uid := "job-"+randomSuffix(t), "uid-"+randomSuffix(t)
	execOne := func(query string, args ...any) {
		t.Helper()
		result, err := db.ExecContext(ctx, query, args...)
		if err != nil {
			t.Fatal(err)
		}
		n, err := result.RowsAffected()
		if err != nil || n != 1 {
			t.Fatalf("fixture rows=%d err=%v", n, err)
		}
	}
	execOne("UPDATE public.compute_operations SET status='SUCCEEDED',provider_resource_id=$3,provider_resource_uid=$4,version=version+1 WHERE tenant_id=$1 AND compute_operation_id=$2", s.TenantID, b.CreateOperationID, s.Namespace+"/"+job, uid)
	execOne("UPDATE public.compute_allocations SET phase='BOUND',version=version+1 WHERE tenant_id=$1 AND allocation_id=$2", s.TenantID, s.AllocationID)
	create, err := r.GetOperation(ctx, s.TenantID, b.CreateOperationID)
	if err != nil {
		t.Fatal(err)
	}
	pins, err := provider.NewPostgresKueueJobBindingStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := pins.PutCreatePin(s.Namespace, thermalOperationRequest(create), job, uid); err != nil {
		t.Fatal(err)
	}
	readHold := func(ctx context.Context) (ThermalShadowHoldStatus, error) {
		return r.InspectThermalShadowHold(ctx, sc, facility)
	}
	readLineage := func(ctx context.Context) (AllocationGPUCreateLineage, error) {
		return r.ReadAllocationGPUCreateLineage(ctx, s, pins)
	}
	_, _, _, q, fixture := thermalPlacementFixture()
	q.ExpectedNodeUID = host.NodeUID
	q.Devices.Pod.ExpectedJobUID = uid
	q.Devices.Pod.Claim.Namespace = s.Namespace
	fixture.Inputs.Scheduled[0].NodeUID = host.NodeUID
	fixture.Inputs.Observed.NodeUID = host.NodeUID
	fixture.Inputs.Observed.Namespace = s.Namespace
	fixture.Inputs.Observed.Pods[0].Namespace = s.Namespace
	fixture.Inputs.Observed.Snapshot.ClaimReferences[0].Namespace = s.Namespace
	fixture.Inputs.Observed.Snapshot.ClaimReferences[0].ClaimNamespace = s.Namespace
	start := time.Now().UTC()
	live := func(ctx context.Context) (hostidentity.HostLiveness, error) {
		now := time.Now().UTC()
		hb := hostidentity.HeartbeatObservation{Scope: host, Epoch: 1, Sequence: 1, ObservedAt: now, LastRecordedAt: start.Add(-time.Second), Freshness: hostidentity.HeartbeatFreshness{State: hostidentity.HeartbeatFresh, ExpiresAt: start.Add(time.Minute)}}
		lease := hostidentity.NodeLeaseEvidence{Scope: host, ObservedAt: now, ExpiresAt: start.Add(time.Minute), NodeResourceVersion: "rv", LeaseUID: "lease", LeaseResourceVersion: "rv", Fresh: true}
		return hostidentity.ObserveHostLiveness(ctx, host, func(context.Context) (hostidentity.HeartbeatObservation, error) { return hb, nil }, func(context.Context) (hostidentity.NodeLeaseEvidence, error) { return lease, nil }, 10*time.Second)
	}
	collect := func(ctx context.Context) (AllocationScheduledPluginInputs, error) {
		return collectAllocationScheduledPluginInputs(ctx, s, q, 10*time.Second, readLineage, func(context.Context) (provider.ScheduledPluginInputs, error) {
			now := time.Now().UTC()
			in := fixture.Inputs
			in.ScheduledObservedAt, in.Observed.Snapshot.StartedAt, in.Observed.Snapshot.FinishedAt = now, now, now
			return in, nil
		})
	}
	before, err := readHold(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, err := collectThermalShadowPlacement(ctx, s, host, facility, q, 10*time.Second, readHold, live, collect, readLineage)
	if err != nil || got.Result != ThermalDeclaredHostMatch || len(got.DeclaredHostCharges) != 3 || got.Lineage.Request.OperationID != b.CreateOperationID {
		t.Fatalf("persisted hold/lineage comparison %+v %v", got, err)
	}
	if after, err := readHold(ctx); err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("observation mutated hold %+v %v", after, err)
	}
	checkThermalShadowJobPlacementPostgres(t, ctx, s, readHold, readLineage)
	checkThermalShadowHybridPlacementPostgres(t, ctx, s, host, readHold, readLineage)
	checkThermalShadowPluginPlacementPostgres(t, ctx, s, host, readHold, readLineage, true)
	execOne("UPDATE public.compute_allocations SET phase='RELEASING',version=version+1 WHERE tenant_id=$1 AND allocation_id=$2", s.TenantID, s.AllocationID)
	if got, err := collectThermalShadowPlacement(ctx, s, host, facility, q, 10*time.Second, readHold, live, collect, readLineage); !errors.Is(err, ErrThermalShadowPlacementUnproven) || !reflect.DeepEqual(got, ThermalShadowPlacementObservation{}) {
		t.Fatalf("non-current allocation accepted %+v %v", got, err)
	}
	checkThermalShadowPluginPlacementPostgres(t, ctx, s, host, readHold, readLineage, false)
	t.Log("thermal_shadow_observed_placement=PASS postgres=real external_observations=synthetic create_pin=exact hold=unchanged releasing=denied physical_use=false")
}
