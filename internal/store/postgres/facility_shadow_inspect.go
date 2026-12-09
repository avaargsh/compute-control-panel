package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/operation"
)

var ErrFacilityShadowInspectUnproven = errors.New("joint shadow hold lacks consistent historical evidence")

type FacilityPowerHeldCharge struct {
	Scope observation.PowerConstraintScope
	Watts int64
}

type FacilityCoolingHeldCharge struct {
	Scope observation.ThermalConstraintScope
	Watts int64
}

// FacilityShadowHoldStatus exposes only a verified historical consistency
// projection for an independently authorized Allocation. Charges remain held
// on expiry or authoritative lifecycle advancement. No current signer trust,
// physical occupancy, admission, available capacity, or refund is implied.
// LifecycleChanged describes persisted state/version drift, not a lease or
// pristine CREATE authorization.
type FacilityShadowHoldStatus struct {
	Cooling                                                                     ThermalShadowHoldStatus
	HistoricalBinding                                                           observation.ThermalAllocationBinding
	Digests                                                                     observation.FacilityEvidenceDigests
	PowerBudgetRevision                                                         string
	RecordedAt, ObservedAt                                                      time.Time
	PowerHostCharges                                                            []observation.PowerHostCharge
	PowerCharges                                                                []FacilityPowerHeldCharge
	CoolingCharges                                                              []FacilityCoolingHeldCharge
	CurrentWorkloadGeneration, CurrentWorkloadVersion, CurrentAllocationVersion int64
	CurrentCreateVersion                                                        uint64
	StillLatestAllocation                                                       bool
	WorkloadDesiredState                                                        string
	LifecycleChanged                                                            bool
}

// InspectFacilityShadowHold reads one exact joint-mode hold with a single
// database statement snapshot. It is unmounted and read-only. Callers must
// independently authorize the tenant/project/provider; this is not a facility
// administration API or a cross-tenant balance query.
func (r *Repository) InspectFacilityShadowHold(ctx context.Context, s observation.ThermalAllocationScope, facility string) (FacilityShadowHoldStatus, error) {
	if r == nil || r.db == nil {
		return FacilityShadowHoldStatus{}, ErrFacilityShadowInspectUnproven
	}
	return inspectFacilityShadowHold(ctx, r.db, s, facility)
}

type facilityShadowQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func inspectFacilityShadowHold(ctx context.Context, q facilityShadowQuery, s observation.ThermalAllocationScope, facility string) (FacilityShadowHoldStatus, error) {
	fail := func() (FacilityShadowHoldStatus, error) {
		return FacilityShadowHoldStatus{}, ErrFacilityShadowInspectUnproven
	}
	if ctx == nil || q == nil || ctx.Err() != nil || !s.Valid() || facility == "" {
		return fail()
	}
	var out FacilityShadowHoldStatus
	var h observation.HistoricalFacilityPlacement
	var powerHosts, powerCharges, thermalHosts, thermalCharges []byte
	c, b, e := &out.Cooling, &out.HistoricalBinding, &h.PowerEvidence
	b.Scope, b.CreateVersion = s, 1 // v1 reserve path only accepts pristine CREATE v1.
	// Join both exact pin identities, the persisted pair and the authoritative
	// CREATE/Allocation generation. No current topology or expiry refresh.
	err := q.QueryRowContext(ctx, `SELECT h.facility_id,h.topology_revision,h.budget_revision,h.budget_sha256,h.demand_sha256,
		h.create_operation_id,h.generation,h.workload_version,h.allocation_version,w.request_digest,c.provider_request_digest,
		h.recorded_at,pg_catalog.statement_timestamp(),h.evidence_expires_at,h.evidence_expires_at <= pg_catalog.statement_timestamp(),
		w.observed_phase,a.phase,c.status,w.desired_generation,w.version,a.version,c.version,
		COALESCE(w.latest_allocation_id=h.allocation_id,false),w.desired_state,
		(SELECT count(*) FROM ccp_thermal_shadow_candidate.release_preflights p WHERE p.allocation_id=h.allocation_id),
		f.expires_at,f.power_expires_at,j.topology_sha256,j.power_budget_revision,j.power_budget_sha256,j.power_demand_sha256,
		h.demand_payload,h.demand_signature,h.host_charges,j.power_budget_payload,j.power_budget_signature,j.power_demand_payload,j.power_demand_signature,j.power_host_charges,
		(SELECT COALESCE(jsonb_agg(jsonb_build_object('Scope',jsonb_build_object('Kind',g.scope_kind,'DomainID',g.domain_id,'SourceID',g.source_id,'CDUID',g.cdu_id),'DemandWatts',g.watts) ORDER BY g.scope_kind,g.domain_id,g.source_id,g.cdu_id),'[]'::jsonb)
		 FROM ccp_thermal_shadow_candidate.charges g WHERE g.allocation_id=h.allocation_id AND g.facility_id=h.facility_id),
		(SELECT COALESCE(jsonb_agg(jsonb_build_object('Scope',jsonb_build_object('Kind',g.scope_kind,'ID',g.scope_id),'DemandWatts',g.watts) ORDER BY g.scope_kind,g.scope_id),'[]'::jsonb)
		 FROM ccp_thermal_shadow_candidate.power_charges g WHERE g.allocation_id=h.allocation_id AND g.facility_id=h.facility_id)
		FROM ccp_thermal_shadow_candidate.reservations h
		JOIN ccp_thermal_shadow_candidate.joint_evidence j ON j.allocation_id=h.allocation_id AND j.facility_id=h.facility_id
		JOIN ccp_thermal_shadow_candidate.facility_budgets f ON f.facility_id=h.facility_id AND f.topology_revision=h.topology_revision
		 AND f.budget_revision=h.budget_revision AND f.budget_sha256=h.budget_sha256 AND f.joint_topology_sha256=j.topology_sha256
		 AND f.power_budget_revision=j.power_budget_revision AND f.power_budget_sha256=j.power_budget_sha256
		JOIN public.compute_workloads w ON w.tenant_id=h.tenant_id AND w.workload_id=h.workload_id
		JOIN public.compute_allocations a ON a.allocation_id=h.allocation_id AND a.tenant_id=h.tenant_id AND a.workload_id=h.workload_id AND a.provider_id=h.provider_id AND a.desired_generation=h.generation
		JOIN public.compute_operations c ON c.compute_operation_id=h.create_operation_id AND c.tenant_id=h.tenant_id AND c.workload_id=h.workload_id AND c.provider_id=h.provider_id AND c.desired_generation=h.generation
		 AND c.allocation_id=h.allocation_id AND c.operation_kind='CREATE'
		WHERE h.tenant_id=$1 AND h.workload_id=$2 AND h.allocation_id=$3 AND h.provider_id=$4 AND w.project_id=$5 AND a.pool_id=$6 AND h.facility_id=$7`,
		s.TenantID, s.WorkloadID, s.AllocationID, s.ProviderID, s.ProjectID, s.PoolID, facility).Scan(
		&c.FacilityID, &c.TopologyRevision, &c.BudgetRevision, &c.BudgetSHA256, &c.DemandSHA256,
		&b.CreateOperationID, &b.Generation, &b.WorkloadVersion, &b.AllocationVersion, &b.WorkloadRequestDigest, &b.CreateRequestDigest,
		&out.RecordedAt, &out.ObservedAt, &c.EvidenceExpiresAt, &c.EvidenceExpired,
		&c.WorkloadPhase, &c.AllocationPhase, &c.CreateStatus, &out.CurrentWorkloadGeneration, &out.CurrentWorkloadVersion, &out.CurrentAllocationVersion, &out.CurrentCreateVersion,
		&out.StillLatestAllocation, &out.WorkloadDesiredState, &c.ReleasePreflightCount,
		&h.CoolingPinExpiresAt, &h.PowerPinExpiresAt, &out.Digests.TopologySHA256, &out.PowerBudgetRevision, &out.Digests.PowerBudgetSHA256, &out.Digests.PowerDemandSHA256,
		&h.CoolingPayload, &h.CoolingSignature, &thermalHosts, &e.BudgetPayload, &e.BudgetSignature, &e.DemandPayload, &e.DemandSignature, &powerHosts, &thermalCharges, &powerCharges)
	if err != nil || ctx.Err() != nil || out.RecordedAt.After(out.ObservedAt) || out.CurrentWorkloadGeneration < b.Generation || out.CurrentWorkloadVersion < b.WorkloadVersion ||
		out.CurrentAllocationVersion < b.AllocationVersion || out.CurrentCreateVersion < b.CreateVersion {
		return fail()
	}
	c.CreateOperationID, c.Generation = b.CreateOperationID, b.Generation
	out.Digests.CoolingBudgetSHA256, out.Digests.CoolingDemandSHA256 = c.BudgetSHA256, c.DemandSHA256
	if json.Unmarshal(thermalHosts, &c.HostCharges) != nil || json.Unmarshal(powerHosts, &out.PowerHostCharges) != nil ||
		json.Unmarshal(thermalCharges, &h.CoolingCharges) != nil || json.Unmarshal(powerCharges, &h.PowerCharges) != nil {
		return fail()
	}
	h.Binding, h.FacilityID, h.TopologyRevision, h.PowerBudgetRevision, h.Digests = *b, c.FacilityID, c.TopologyRevision, out.PowerBudgetRevision, out.Digests
	h.RecordedAt, h.EvidenceExpiresAt = out.RecordedAt, c.EvidenceExpiresAt
	h.PowerHosts, h.CoolingHosts = out.PowerHostCharges, c.HostCharges
	if observation.CheckHistoricalFacilityPlacement(h) != nil {
		return fail()
	}
	for _, charge := range h.PowerCharges {
		out.PowerCharges = append(out.PowerCharges, FacilityPowerHeldCharge{Scope: charge.Scope, Watts: charge.DemandWatts})
	}
	for _, charge := range h.CoolingCharges {
		out.CoolingCharges = append(out.CoolingCharges, FacilityCoolingHeldCharge{Scope: charge.Scope, Watts: charge.DemandWatts})
	}
	c.Held = true
	out.LifecycleChanged = !out.StillLatestAllocation || out.WorkloadDesiredState != "ACTIVE" || c.WorkloadPhase != "ACCEPTED" ||
		c.AllocationPhase != "PENDING" || c.CreateStatus != operation.Pending || out.CurrentWorkloadGeneration != b.Generation ||
		out.CurrentWorkloadVersion != b.WorkloadVersion || out.CurrentAllocationVersion != b.AllocationVersion || out.CurrentCreateVersion != b.CreateVersion
	return out, nil
}
