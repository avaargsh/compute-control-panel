package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

var ErrThermalShadowReleaseUnproven = errors.New("thermal shadow release preflight lacks matching durable evidence")

// ThermalShadowHoldStatus is a tenant-scoped recovery projection. An expired
// declaration, an advanced operation, a terminal phase or even a recorded
// per-device preflight never means that the shadow charge can be returned.
type ThermalShadowHoldStatus struct {
	FacilityID, TopologyRevision, BudgetRevision, BudgetSHA256, DemandSHA256 string
	CreateOperationID                                                        string
	Generation                                                               int64
	EvidenceExpiresAt                                                        time.Time
	EvidenceExpired                                                          bool
	WorkloadPhase, AllocationPhase                                           string
	CreateStatus                                                             operation.Status
	ReleasePreflightCount                                                    int64
	HostCharges                                                              []observation.ThermalHostCharge
	Held                                                                     bool
}

// InspectThermalShadowHold reads one exact existing candidate. Caller must
// independently authorize Project and Provider access. This is an unmounted
// experiment, not a current release decision or a physical capacity query.
func (r *Repository) InspectThermalShadowHold(ctx context.Context, s observation.ThermalAllocationScope, facilityID string) (ThermalShadowHoldStatus, error) {
	if r == nil || r.db == nil || ctx == nil || ctx.Err() != nil || !s.Valid() || facilityID == "" {
		return ThermalShadowHoldStatus{}, ErrThermalShadowReleaseUnproven
	}
	var out ThermalShadowHoldStatus
	var payload, signature, hostJSON, aggregateJSON []byte
	// One SELECT snapshot includes the immutable host declaration and
	// aggregate charges. Do not consult live topology or refresh expiry.
	err := r.db.QueryRowContext(ctx, `SELECT h.facility_id,h.topology_revision,h.budget_revision,h.budget_sha256,h.demand_sha256,h.create_operation_id,h.generation,h.evidence_expires_at,
		h.evidence_expires_at <= pg_catalog.clock_timestamp(),w.observed_phase,a.phase,c.status,
		(SELECT count(*) FROM ccp_thermal_shadow_candidate.release_preflights p WHERE p.allocation_id=h.allocation_id),
		h.demand_payload,h.demand_signature,h.host_charges,
		(SELECT COALESCE(jsonb_agg(jsonb_build_object('Scope',jsonb_build_object('Kind',g.scope_kind,'DomainID',g.domain_id,
			'SourceID',g.source_id,'CDUID',g.cdu_id),'DemandWatts',g.watts)),'[]'::jsonb)
			FROM ccp_thermal_shadow_candidate.charges g WHERE g.allocation_id=h.allocation_id)
		FROM ccp_thermal_shadow_candidate.reservations h
		JOIN public.compute_workloads w ON w.tenant_id=h.tenant_id AND w.workload_id=h.workload_id
		JOIN public.compute_allocations a ON a.allocation_id=h.allocation_id AND a.tenant_id=h.tenant_id AND a.workload_id=h.workload_id AND a.provider_id=h.provider_id
		JOIN public.compute_operations c ON c.compute_operation_id=h.create_operation_id AND c.tenant_id=h.tenant_id AND c.workload_id=h.workload_id AND c.provider_id=h.provider_id
		WHERE h.tenant_id=$1 AND h.workload_id=$2 AND h.allocation_id=$3 AND h.provider_id=$4 AND w.project_id=$5 AND a.pool_id=$6 AND h.facility_id=$7`,
		s.TenantID, s.WorkloadID, s.AllocationID, s.ProviderID, s.ProjectID, s.PoolID, facilityID).Scan(
		&out.FacilityID, &out.TopologyRevision, &out.BudgetRevision, &out.BudgetSHA256, &out.DemandSHA256, &out.CreateOperationID, &out.Generation, &out.EvidenceExpiresAt, &out.EvidenceExpired,
		&out.WorkloadPhase, &out.AllocationPhase, &out.CreateStatus, &out.ReleasePreflightCount, &payload, &signature, &hostJSON, &aggregateJSON)
	if err != nil || out.CreateOperationID == "" || out.Generation <= 0 {
		return ThermalShadowHoldStatus{}, ErrThermalShadowReleaseUnproven
	}
	var aggregate []observation.ThermalConstraintAssessment
	if json.Unmarshal(hostJSON, &out.HostCharges) != nil || json.Unmarshal(aggregateJSON, &aggregate) != nil ||
		observation.CheckHistoricalThermalPlacement(s, out.FacilityID, out.TopologyRevision, out.BudgetSHA256, out.DemandSHA256,
			payload, signature, out.HostCharges, aggregate) != nil {
		return ThermalShadowHoldStatus{}, ErrThermalShadowReleaseUnproven
	}
	out.Held = true
	return out, nil
}

// RecordThermalShadowReleasePreflight journals one successful per-device
// preflight against the existing immutable DRA receipt and reconciled DELETE
// absence, under the same transaction as the authoritative current row locks.
// Never refunds any watts or mutates Workload/Allocation/Operation; the
// evidence is insufficient for whole-allocation physical release. Only for
// isolated candidate schema and an independently authorized experiment caller.
func (r *Repository) RecordThermalShadowReleasePreflight(ctx context.Context, s observation.ThermalAllocationScope, facilityID string,
	verifier *provider.DRAUnprepareVerifier, candidate provider.ReleaseEvidenceCandidate, signed provider.SignedDRAUnprepare) (bool, error) {
	if r == nil || r.db == nil || ctx == nil || ctx.Err() != nil || !s.Valid() || facilityID == "" || verifier == nil {
		return false, ErrThermalShadowReleaseUnproven
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	created, err := recordThermalShadowReleaseTx(ctx, tx, s, facilityID, verifier, candidate, signed)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return created, nil
}

func sameThermalAbsence(a, b operation.Observation) bool {
	if !a.ObservedAt.Equal(b.ObservedAt) {
		return false
	}
	a.ObservedAt, b.ObservedAt = time.Time{}, time.Time{}
	return a == b
}

func recordThermalShadowReleaseTx(ctx context.Context, tx *sql.Tx, s observation.ThermalAllocationScope, facilityID string,
	verifier *provider.DRAUnprepareVerifier, candidate provider.ReleaseEvidenceCandidate, signed provider.SignedDRAUnprepare) (bool, error) {
	if ctx == nil || tx == nil || !s.Valid() || facilityID == "" || verifier == nil || candidate.PreDeleteSnapshot == nil ||
		candidate.ExpectedAllocationID != s.AllocationID || candidate.Create.TenantID != s.TenantID || candidate.Create.WorkloadID != s.WorkloadID ||
		candidate.Create.AllocationID != s.AllocationID || candidate.Create.ProviderID != s.ProviderID || candidate.Delete.ID == "" {
		return false, ErrThermalShadowReleaseUnproven
	}
	// Same facility mutex as reservation. Expired budget/declaration is NOT
	// a reason to skip recovery evidence collection or release its charge.
	var locked string
	if err := tx.QueryRowContext(ctx, `SELECT facility_id FROM ccp_thermal_shadow_candidate.facility_budgets WHERE facility_id=$1 FOR UPDATE`, facilityID).Scan(&locked); err != nil {
		return false, ErrThermalShadowReleaseUnproven
	}
	var createID string
	var generation int64
	if err := tx.QueryRowContext(ctx, `SELECT create_operation_id,generation FROM ccp_thermal_shadow_candidate.reservations
		WHERE facility_id=$1 AND tenant_id=$2 AND workload_id=$3 AND allocation_id=$4 AND provider_id=$5`,
		facilityID, s.TenantID, s.WorkloadID, s.AllocationID, s.ProviderID).Scan(&createID, &generation); err != nil ||
		createID != candidate.Create.ID || generation <= 0 || uint64(generation) != candidate.Create.Generation {
		return false, ErrThermalShadowReleaseUnproven
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
		return false, err
	}
	if err := ValidateRecordedReleaseSameTx(ctx, tx, s.TenantID, s.WorkloadID, s.AllocationID, createID, candidate.Delete.ID, verifier, candidate, signed, now); err != nil {
		return false, err
	}
	fence, err := ResolveReleaseCommitFence(ctx, tx, s.TenantID, s.WorkloadID, s.AllocationID, createID, candidate.Delete.ID)
	if err != nil || fence.ProviderID != s.ProviderID || fence.AllocationGeneration != generation {
		return false, ErrThermalShadowReleaseUnproven
	}
	var project, pool string
	if err := tx.QueryRowContext(ctx, `SELECT w.project_id,a.pool_id FROM public.compute_workloads w JOIN public.compute_allocations a
		ON a.tenant_id=w.tenant_id AND a.workload_id=w.workload_id
		WHERE w.tenant_id=$1 AND w.workload_id=$2 AND a.allocation_id=$3`, s.TenantID, s.WorkloadID, s.AllocationID).Scan(&project, &pool); err != nil || project != s.ProjectID || pool != s.PoolID {
		return false, ErrThermalShadowReleaseUnproven
	}
	// A successful DELETE label alone never suffices. Require the exact
	// committed provider absence observation and reconciled outbox link.
	create, err := readHistoricalReleaseCreateTx(ctx, tx, *candidate.PreDeleteSnapshot)
	if err != nil || create != candidate.Create {
		return false, ErrThermalShadowReleaseUnproven
	}
	remove, absence, err := readDurableDeleteAbsenceTx(ctx, tx, s.TenantID, candidate.Delete.ID)
	if err != nil || remove != candidate.Delete || !sameThermalAbsence(absence.Observation, candidate.ProviderAbsence) {
		return false, ErrThermalShadowReleaseUnproven
	}
	// At this point the source row is locked. Recheck with a fresh
	// READ COMMITTED snapshot and DB clock before returning to the commit
	// owner (including after inserts/conflict waits). A revocation committed
	// just before the initial lock must not escape its old snapshot.
	checkRecordedNow := func() error {
		var now time.Time
		if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
			return err
		}
		return provider.RequireRecordedDRAUnprepareReceipt(ctx, tx, verifier, candidate, signed, now)
	}

	e := signed.Event
	var digest string
	if err := tx.QueryRowContext(ctx, `SELECT record_digest FROM public.dra_unprepare_receipt_journal
		WHERE cluster_id=$1 AND source_id=$2 AND event_id=$3 AND tenant_id=$4 AND provider_id=$5 AND allocation_id=$6`,
		e.ClusterID, e.SourceID, e.EventID, s.TenantID, s.ProviderID, s.AllocationID).Scan(&digest); err != nil {
		return false, ErrThermalShadowReleaseUnproven
	}

	args := []any{e.ClusterID, e.SourceID, e.EventID, s.AllocationID, facilityID, fence.DeleteOperationID, fence.DeleteGeneration,
		fence.WorkloadVersion, fence.AllocationVersion, fence.CreateOperationVersion, fence.DeleteOperationVersion, absence.ObservationID, digest}
	result, err := tx.ExecContext(ctx, `INSERT INTO ccp_thermal_shadow_candidate.release_preflights
		(cluster_id,source_id,event_id,allocation_id,facility_id,delete_operation_id,delete_generation,workload_version,allocation_version,create_version,delete_version,absence_observation_id,receipt_record_digest,recorded_at)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,pg_catalog.clock_timestamp())
		ON CONFLICT (cluster_id,source_id,event_id) DO NOTHING`, args...)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 1 {
		if err := checkRecordedNow(); err != nil {
			return false, err
		}
		return true, nil
	}
	// No renewal or update. Exact current evidence replay only; if the
	// fence advances, preserve the history but refuse to reinterpret it.
	var exact bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ccp_thermal_shadow_candidate.release_preflights
		WHERE cluster_id=$1 AND source_id=$2 AND event_id=$3 AND allocation_id=$4 AND facility_id=$5 AND delete_operation_id=$6 AND delete_generation=$7
		AND workload_version=$8 AND allocation_version=$9 AND create_version=$10 AND delete_version=$11 AND absence_observation_id=$12 AND receipt_record_digest=$13)`, args...).Scan(&exact); err != nil || !exact {
		return false, ErrIdempotencyConflict
	}
	return false, checkRecordedNow()
}
