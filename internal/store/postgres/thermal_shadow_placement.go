package postgres

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/pd"
	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

var ErrThermalShadowPlacementUnproven = errors.New("unproven thermal shadow placement observation")

type ThermalShadowPlacementResult string

const (
	ThermalDeclaredHostMatch ThermalShadowPlacementResult = "DECLARED_HOST_MATCH"
	ThermalUndeclaredHost    ThermalShadowPlacementResult = "UNDECLARED_HOST"
)

// ThermalShadowPlacementObservation is a read-only comparison for ONE current
// Pod/Claim, not whole-allocation coverage. Kubelet supplies a Claim NAME
// reference, not a historical Claim UID or a physical device identity. The
// device count is scheduler-side only. A match is not admission, readiness,
// physical use, actual rack location, release, or a budget refund.
type ThermalShadowPlacementObservation struct {
	Result                                                     ThermalShadowPlacementResult
	Host                                                       hostidentity.ObservationScope
	Lineage                                                    AllocationGPUCreateLineage
	FacilityID, TopologyRevision, DemandSHA256                 string
	DeclarationExpired                                         bool
	DeclaredHostCharges                                        []observation.ThermalHostCharge
	PodUID, ClaimUID, PodResourceVersion, ClaimResourceVersion string
	ScheduledDeviceCount, PodPluginReferenceCount              int
	ScheduledDevices                                           []pd.ScheduledDevice
	DeviceOverlap                                              *pd.ClaimDeviceOverlap
	ObservedAt, ValidUntil                                     time.Time
}

// CollectThermalShadowPlacementObservation is an unmounted experiment. The
// operator must independently authorize Project/Provider access and bind the
// immutable host subject, cluster API, Lease reader and local kubelet endpoint
// to the same actual cluster and Node. The observer connection needs only the
// existing restricted Host Observer role; no raw-table fallback. All reads
// are bounded by one context and never span a database write transaction.
func (r *Repository) CollectThermalShadowPlacementObservation(ctx context.Context, s AllocationGPUReadScope,
	facility string, binding hostidentity.Binding, observer *sql.DB, leaseReader boundNodeLeaseReader,
	pins AllocationGPUCreatePinReader, reader *provider.KubernetesObservationReader, q provider.DRAMultiSliceQuery,
	kubelet gpuobservation.PodResourcesReader, heartbeatAge, leaseAge, maxWindow time.Duration,
) (ThermalShadowPlacementObservation, error) {
	return r.collectThermalShadowPlacementObservation(ctx, s, facility, binding, observer, leaseReader, pins, reader, q, kubelet, heartbeatAge, leaseAge, maxWindow, nil)
}

type thermalDeviceProjector func(AllocationScheduledPluginInputs) (pd.ClaimDeviceOverlap, error)

func (r *Repository) collectThermalShadowPlacementObservation(ctx context.Context, s AllocationGPUReadScope,
	facility string, binding hostidentity.Binding, observer *sql.DB, leaseReader boundNodeLeaseReader,
	pins AllocationGPUCreatePinReader, reader *provider.KubernetesObservationReader, q provider.DRAMultiSliceQuery,
	kubelet gpuobservation.PodResourcesReader, heartbeatAge, leaseAge, maxWindow time.Duration, project thermalDeviceProjector,
) (ThermalShadowPlacementObservation, error) {
	if r == nil || r.db == nil || observer == nil || leaseReader == nil || pins == nil || reader == nil || kubelet == nil ||
		!validHostSessionBinding(binding) || heartbeatAge <= 0 || leaseAge <= 0 {
		return ThermalShadowPlacementObservation{}, ErrThermalShadowPlacementUnproven
	}
	host := hostidentity.ObservationScope{TenantID: s.TenantID, HostID: binding.HostID, ProviderID: binding.ProviderID, ClusterScope: binding.ClusterScope, NodeUID: binding.NodeUID}
	scope := observation.ThermalAllocationScope{TenantID: s.TenantID, ProjectID: s.ProjectID, WorkloadID: s.WorkloadID, AllocationID: s.AllocationID, ProviderID: s.ProviderID, PoolID: s.PoolID}
	var overlap *pd.ClaimDeviceOverlap
	out, err := collectThermalShadowPlacement(ctx, s, host, facility, q, maxWindow,
		func(ctx context.Context) (ThermalShadowHoldStatus, error) {
			return r.InspectThermalShadowHold(ctx, scope, facility)
		},
		func(ctx context.Context) (hostidentity.HostLiveness, error) {
			return observeRestrictedHostLiveness(ctx, observer, s.TenantID, binding, s.ProjectID, q.Devices.Pod.ExpectedNodeName, leaseReader, heartbeatAge, leaseAge, maxWindow)
		},
		func(ctx context.Context) (AllocationScheduledPluginInputs, error) {
			input, err := r.CollectAllocationScheduledPluginInputs(ctx, s, pins, reader, q, kubelet, maxWindow)
			if err != nil || project == nil {
				return input, err
			}
			p, err := project(input)
			if err != nil {
				return AllocationScheduledPluginInputs{}, err
			}
			overlap = &p
			return input, nil
		},
		func(ctx context.Context) (AllocationGPUCreateLineage, error) {
			return r.ReadAllocationGPUCreateLineage(ctx, s, pins)
		},
	)
	if err != nil {
		return ThermalShadowPlacementObservation{}, err
	}
	out.DeviceOverlap = overlap
	return out, nil
}

func collectThermalShadowPlacement(ctx context.Context, s AllocationGPUReadScope, host hostidentity.ObservationScope, facility string,
	q provider.DRAMultiSliceQuery, maxWindow time.Duration,
	hold func(context.Context) (ThermalShadowHoldStatus, error),
	liveness func(context.Context) (hostidentity.HostLiveness, error),
	collect func(context.Context) (AllocationScheduledPluginInputs, error),
	lineage func(context.Context) (AllocationGPUCreateLineage, error),
) (ThermalShadowPlacementObservation, error) {
	fail := func() (ThermalShadowPlacementObservation, error) {
		return ThermalShadowPlacementObservation{}, ErrThermalShadowPlacementUnproven
	}
	if ctx == nil || ctx.Err() != nil || !host.Valid() || host.TenantID != s.TenantID || host.ProviderID != s.ProviderID ||
		facility == "" || q.ExpectedNodeUID != host.NodeUID || q.Devices.Pod.Claim.Namespace != s.Namespace ||
		maxWindow <= 0 || maxWindow > 30*time.Second {
		return fail()
	}
	ctx, cancel := context.WithTimeout(ctx, maxWindow)
	defer cancel()
	before, err := hold(ctx)
	if err != nil || ctx.Err() != nil || !before.Held || before.FacilityID != facility || len(before.HostCharges) == 0 {
		return fail()
	}
	first, err := liveness(ctx)
	fr, ok := first.Receipt()
	start, _, valid := fr.Window(host, time.Now().UTC())
	if err != nil || ctx.Err() != nil || !ok || !valid {
		return fail()
	}
	input, err := collect(ctx)
	if err != nil || ctx.Err() != nil {
		return fail()
	}
	out, err := compareThermalShadowPlacement(s, host, before, q, input)
	if err != nil || out.ObservedAt.Before(start) || input.Inputs.ScheduledObservedAt.Before(start) {
		return fail()
	}
	second, err := liveness(ctx)
	sr, ok := second.Receipt()
	now := time.Now().UTC()
	end, _, valid := sr.Window(host, now)
	if err != nil || ctx.Err() != nil || !ok || !valid || end.Before(out.ObservedAt) {
		return fail()
	}
	after, err := hold(ctx)
	if err != nil || ctx.Err() != nil || !reflect.DeepEqual(before, after) {
		return fail()
	}
	current, err := lineage(ctx)
	now = time.Now().UTC()
	if err != nil || ctx.Err() != nil || current != input.Lineage {
		return fail()
	}
	receipt, ok := hostidentity.RecheckHostLivenessReceipt(host, fr, sr, now)
	if !ok {
		return fail()
	}
	_, expiry, ok := receipt.Window(host, now)
	if !ok {
		return fail()
	}
	if bound := input.Inputs.ScheduledObservedAt.Add(maxWindow); bound.Before(expiry) {
		expiry = bound
	}
	if !now.Before(expiry) {
		return fail()
	}
	out.ValidUntil = expiry
	return out, nil
}

// compareThermalShadowPlacement only consumes results of the bracketed
// collectors. The host scope must already be independently established.
func compareThermalShadowPlacement(s AllocationGPUReadScope, host hostidentity.ObservationScope, h ThermalShadowHoldStatus,
	q provider.DRAMultiSliceQuery, input AllocationScheduledPluginInputs,
) (ThermalShadowPlacementObservation, error) {
	fail := func() (ThermalShadowPlacementObservation, error) {
		return ThermalShadowPlacementObservation{}, ErrThermalShadowPlacementUnproven
	}
	l, in := input.Lineage, input.Inputs
	claim := q.Devices.Pod.Claim
	if !h.Held || h.Generation <= 0 || h.CreateOperationID == "" || l.Scope != s || l.Request.OperationID != h.CreateOperationID ||
		l.Request.DesiredGeneration != uint64(h.Generation) || l.JobUID != q.Devices.Pod.ExpectedJobUID ||
		host.NodeUID != q.ExpectedNodeUID || in.Observed.NodeUID != host.NodeUID || in.Observed.Namespace != s.Namespace ||
		len(in.Scheduled) == 0 || in.ScheduledObservedAt.IsZero() || in.Observed.Snapshot.StartedAt.Before(in.ScheduledObservedAt) ||
		in.Observed.Snapshot.FinishedAt.Before(in.Observed.Snapshot.StartedAt) {
		return fail()
	}
	d := in.Scheduled[0]
	for _, device := range in.Scheduled {
		if device.PodUID != claim.ExpectedPodUID || device.ClaimUID != claim.ExpectedClaimUID || device.NodeUID != host.NodeUID ||
			device.PodResourceVersion == "" || device.ClaimResourceVersion == "" ||
			device.PodResourceVersion != d.PodResourceVersion || device.ClaimResourceVersion != d.ClaimResourceVersion {
			return fail()
		}
	}
	// A DRA scheduler-side assignment alone is not a positive kubelet
	// reference. Require the exact correlated Pod and referenced Claim name.
	podFound, claimFound := false, false
	for _, p := range in.Observed.Pods {
		if p.Name == claim.PodName && p.UID == d.PodUID && p.Namespace == s.Namespace &&
			p.ResourceVersion == d.PodResourceVersion && p.NodeName == q.Devices.Pod.ExpectedNodeName && !p.Deleting {
			podFound = true
		}
	}
	for _, ref := range in.Observed.Snapshot.ClaimReferences {
		if ref.Namespace == s.Namespace && ref.Pod == claim.PodName && ref.ClaimNamespace == s.Namespace && ref.ClaimName == claim.ClaimName {
			claimFound = true
		}
	}
	if !podFound || !claimFound {
		return fail()
	}
	out := ThermalShadowPlacementObservation{Result: ThermalUndeclaredHost, Host: host, Lineage: l,
		FacilityID: h.FacilityID, TopologyRevision: h.TopologyRevision, DemandSHA256: h.DemandSHA256, DeclarationExpired: h.EvidenceExpired,
		PodUID: d.PodUID, ClaimUID: d.ClaimUID, PodResourceVersion: d.PodResourceVersion, ClaimResourceVersion: d.ClaimResourceVersion,
		ScheduledDeviceCount: len(in.Scheduled), ObservedAt: in.Observed.Snapshot.FinishedAt}
	out.ScheduledDevices = append([]pd.ScheduledDevice(nil), in.Scheduled...)
	for _, ref := range in.Observed.Snapshot.PluginAssignments {
		if ref.Namespace == s.Namespace && ref.Pod == claim.PodName {
			out.PodPluginReferenceCount++
		}
	}
	for _, charge := range h.HostCharges {
		if charge.Host == host {
			out.Result = ThermalDeclaredHostMatch
			out.DeclaredHostCharges = append(out.DeclaredHostCharges, charge)
		} else if charge.Host.HostID == host.HostID ||
			(charge.Host.ClusterScope == host.ClusterScope && charge.Host.NodeUID == host.NodeUID) {
			// Conflicting identity is not proof of an undeclared host.
			return fail()
		}
	}
	return out, nil
}
