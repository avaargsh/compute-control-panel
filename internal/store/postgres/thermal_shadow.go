package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/operation"
)

var (
	ErrThermalShadowUnproven = errors.New("thermal shadow reservation lacks current candidate evidence")
	ErrThermalShadowExceeded = errors.New("thermal shadow reservation exceeds shared declared envelope")
)

// ReserveThermalShadowCandidate is a disconnected, experimental write to the
// optional candidate schema in a disposable database. It does not permit a
// provider call or prevent the existing dispatch path from running. The
// caller must independently authorize the project, current signer policies,
// topology and placement. The installed facility budget pins the exact
// signed payload; its commitments must exclude these simulated holds.
// No expiry-based release, revision rotation, scheduler or production use.
// A true result is a committed new shadow record, false/nil an exact replay.
// On ambiguous commit, retry only the same signed request if still current.
func (r *Repository) ReserveThermalShadowCandidate(ctx context.Context, v observation.VerifiedThermalAssessment) (bool, error) {
	if r == nil || r.db == nil || ctx == nil || ctx.Err() != nil {
		return false, ErrThermalShadowUnproven
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	created, err := reserveThermalShadowTx(ctx, tx, v)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return created, nil
}

// Lock operation -> workload -> allocation, matching the existing CREATE
// lease path's operation-before-workload order. Exclusive workload lock
// blocks a competing CreateOperation (which holds FOR SHARE). Re-read after
// waits, never rely on the earlier read-side pending candidate.
func lockThermalAllocation(ctx context.Context, tx *sql.Tx, b observation.ThermalAllocationBinding) error {
	s := b.Scope
	c, err := scanOperation(tx.QueryRowContext(ctx, "SELECT "+operationColumns+
		" FROM public.compute_operations WHERE tenant_id=$1 AND compute_operation_id=$2 FOR UPDATE", s.TenantID, b.CreateOperationID))
	if err != nil {
		return ErrThermalShadowUnproven
	}
	w, err := scanWorkload(tx.QueryRowContext(ctx, `SELECT workload_id, tenant_id, project_id, request_digest, idempotency_key,
		desired_generation, version, desired_state, observed_phase,
		latest_allocation_id, created_at, updated_at FROM public.compute_workloads
		WHERE tenant_id=$1 AND workload_id=$2 FOR UPDATE`, s.TenantID, s.WorkloadID))
	if err != nil {
		return ErrThermalShadowUnproven
	}
	a, err := scanAllocation(tx.QueryRowContext(ctx, "SELECT "+allocationColumns+
		" FROM public.compute_allocations WHERE tenant_id=$1 AND workload_id=$2 AND allocation_id=$3 FOR SHARE",
		s.TenantID, s.WorkloadID, s.AllocationID))
	if err != nil {
		return ErrThermalShadowUnproven
	}
	var count int64
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_operations
		WHERE tenant_id=$1 AND workload_id=$2 AND desired_generation=$3`, s.TenantID, s.WorkloadID, w.DesiredGeneration).Scan(&count); err != nil || count != 1 {
		return ErrThermalShadowUnproven
	}
	current, err := resolveThermalAllocation(s, WorkloadDetails{Workload: w, Allocations: []Allocation{a}, Operations: []operation.Operation{c}})
	if err != nil || current != b {
		return ErrThermalShadowUnproven
	}
	return nil
}

func reserveThermalShadowTx(ctx context.Context, tx *sql.Tx, v observation.VerifiedThermalAssessment) (bool, error) {
	return reserveFacilityShadowTx(ctx, tx, v, nil)
}

// The optional joint receipt extends, never replaces, the thermal ledger.
func reserveFacilityShadowTx(ctx context.Context, tx *sql.Tx, v observation.VerifiedThermalAssessment, joint *jointShadow) (bool, error) {
	return evaluateOrReserveFacilityShadowTx(ctx, tx, v, joint, nil)
}

// A non-nil preview records a bounded result without ever reaching the
// INSERT path. Both callers use the same locks, clock and capacity checks.
func evaluateOrReserveFacilityShadowTx(ctx context.Context, tx *sql.Tx, v observation.VerifiedThermalAssessment, joint *jointShadow, preview *facilityShadowEvaluation) (bool, error) {
	if preview != nil && joint == nil {
		return false, ErrThermalShadowUnproven
	}

	a, b := v.Assessment(), v.Allocation()
	budgetDigest, demandDigest := v.Digests()
	if joint != nil && (joint.receipt.Allocation() != b || joint.digests.CoolingBudgetSHA256 != budgetDigest ||
		joint.digests.CoolingDemandSHA256 != demandDigest || !reflect.DeepEqual(joint.assessment.Cooling, a)) {
		return false, ErrThermalShadowUnproven
	}
	if !b.Valid() || a.Admitted || len(a.Constraints) == 0 || budgetDigest == "" || demandDigest == "" {
		return false, ErrThermalShadowUnproven
	}
	payload, signature := v.DemandEvidence()
	if err := observation.CheckHistoricalThermalPlacement(b.Scope, a.FacilityID, a.TopologyRevision, budgetDigest, demandDigest, payload, signature, a.HostCharges, a.Constraints); err != nil {
		return false, ErrThermalShadowUnproven
	}
	hostJSON, err := json.Marshal(a.HostCharges)
	if err != nil {
		return false, ErrThermalShadowUnproven
	}
	if a.Outcome != observation.ThermalBudgetWithinDeclared && a.Outcome != observation.ThermalBudgetExceeded {
		return false, ErrThermalShadowUnproven
	}

	// Serialize by physical facility, NOT tenant or domain. All candidate
	// writers take this single row lock before reading any shared charges.
	// READ COMMITTED gives each subsequent statement a fresh snapshot.
	var topology, revision, digest string
	var budgetExpiry time.Time
	var powerTopology, powerRevision, powerDigest sql.NullString
	var powerExpiry sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT topology_revision,budget_revision,budget_sha256,expires_at,
		joint_topology_sha256,power_budget_revision,power_budget_sha256,power_expires_at
		FROM ccp_thermal_shadow_candidate.facility_budgets WHERE facility_id=$1 FOR UPDATE`, a.FacilityID).Scan(&topology, &revision, &digest, &budgetExpiry, &powerTopology, &powerRevision, &powerDigest, &powerExpiry)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrThermalShadowUnproven
	}
	if err != nil {
		return false, err
	}
	if topology != a.TopologyRevision || revision != a.BudgetRevision || digest != budgetDigest {
		return false, ErrThermalShadowUnproven
	}
	// Mode and complete pin must match; a legacy thermal-only call cannot
	// spend cooling capacity independently of a joint facility's power limit.
	if joint == nil {
		if powerTopology.Valid || powerRevision.Valid || powerDigest.Valid || powerExpiry.Valid {
			return false, ErrThermalShadowUnproven
		}
	} else {
		if !powerTopology.Valid || !powerRevision.Valid || !powerDigest.Valid || !powerExpiry.Valid ||
			powerTopology.String != joint.digests.TopologySHA256 || powerRevision.String != joint.assessment.Power.BudgetRevision ||
			powerDigest.String != joint.digests.PowerBudgetSHA256 {
			return false, ErrThermalShadowUnproven
		}
		// Fail closed on incomplete historical joint accounting. Normal
		// cooperating writers only ever create the pair in one transaction.
		var incomplete bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM ccp_thermal_shadow_candidate.reservations r
			LEFT JOIN ccp_thermal_shadow_candidate.joint_evidence j ON j.allocation_id=r.allocation_id AND j.facility_id=r.facility_id
			WHERE r.facility_id=$1 AND j.allocation_id IS NULL)`, a.FacilityID).Scan(&incomplete); err != nil {
			return false, err
		}
		if incomplete {
			return false, ErrThermalShadowUnproven
		}
	}
	if err := lockThermalAllocation(ctx, tx, b); err != nil {
		return false, err
	}

	// PostgreSQL stores microseconds. Round DOWN, not to a later expiry.
	expires := a.ExpiresAt.Truncate(time.Microsecond)
	if budgetExpiry.Before(expires) {
		expires = budgetExpiry
	}
	if joint != nil {
		expires = minTime(expires, joint.assessment.ExpiresAt.Truncate(time.Microsecond), powerExpiry.Time)
	}
	nowValid := func() (time.Time, error) {
		var now time.Time
		if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
			return time.Time{}, err
		}
		if !v.FreshAt(now) || !now.Before(expires) || (joint != nil && !joint.receipt.FreshAt(now)) {
			return time.Time{}, ErrThermalShadowUnproven
		}
		return now, nil
	}
	if _, err := nowValid(); err != nil {
		return false, err
	}
	record := func(reason FacilityShadowReason, now time.Time) {
		if preview != nil {
			*preview = facilityShadowEvaluation{reason: reason, at: now, expires: expires}
		}
	}
	denied := func(reason FacilityShadowReason) (bool, error) {
		if preview != nil {
			// A limit check may have waited or consumed the remainder of the
			// freshness window. Never return a stale definitive decision.
			now, err := nowValid()
			if err != nil {
				return false, err
			}
			record(reason, now)
		}
		return false, ErrThermalShadowExceeded
	}
	if a.Outcome == observation.ThermalBudgetExceeded || (joint != nil && joint.assessment.Outcome == observation.FacilityBudgetExceeded) {
		reason := FacilityShadowDeclaredCooling
		if joint != nil && joint.assessment.Power.Outcome == observation.PowerBudgetExceeded {
			reason = FacilityShadowDeclaredPower
			if a.Outcome == observation.ThermalBudgetExceeded {
				reason = FacilityShadowDeclaredBoth
			}
		}
		return denied(reason)
	}

	// An Allocation can have at most one shadow hold, including across
	// facilities. The locked authoritative CREATE serializes that key too.
	var oldFacility, oldBudget, oldDemand string
	var oldExpiry time.Time
	var exactPlacement bool
	err = tx.QueryRowContext(ctx, `SELECT facility_id,budget_sha256,demand_sha256,evidence_expires_at,
		demand_payload=$3 AND demand_signature=$4 AND host_charges=$5::jsonb
		FROM ccp_thermal_shadow_candidate.reservations WHERE allocation_id=$1 AND tenant_id=$2`,
		b.Scope.AllocationID, b.Scope.TenantID, payload, signature, hostJSON).Scan(&oldFacility, &oldBudget, &oldDemand, &oldExpiry, &exactPlacement)
	if err == nil {
		if oldFacility != a.FacilityID || oldBudget != budgetDigest || oldDemand != demandDigest || !exactPlacement {
			return false, ErrIdempotencyConflict
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM ccp_thermal_shadow_candidate.charges WHERE allocation_id=$1`, b.Scope.AllocationID).Scan(&count); err != nil || count != len(a.Constraints) {
			return false, ErrThermalShadowUnproven
		}
		for _, c := range a.Constraints {
			var watts int64
			k := c.Scope
			if err := tx.QueryRowContext(ctx, `SELECT watts FROM ccp_thermal_shadow_candidate.charges
				WHERE allocation_id=$1 AND facility_id=$2 AND scope_kind=$3 AND domain_id=$4 AND source_id=$5 AND cdu_id=$6`,
				b.Scope.AllocationID, a.FacilityID, k.Kind, k.DomainID, k.SourceID, k.CDUID).Scan(&watts); err != nil || watts != c.DemandWatts {
				return false, ErrThermalShadowUnproven
			}
		}
		if joint != nil {
			if err := joint.checkReplay(ctx, tx, b.Scope.AllocationID, a.FacilityID); err != nil {
				return false, err
			}
		}
		if oldExpiry.Before(expires) {
			expires = oldExpiry
		}
		now, err := nowValid()
		if err == nil {
			record(FacilityShadowExactHold, now)
		}
		return false, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}

	// Summation uses PostgreSQL numeric (SUM(bigint)), avoiding overflow.
	// Subtract candidate demand only after checking it fits the baseline.
	// Count ALL existing holds, even when their evidence expires.
	for _, c := range a.Constraints {
		if !c.Fits || c.DemandWatts <= 0 || c.DemandWatts > c.RemainingWatts {
			return false, ErrThermalShadowUnproven
		}
		k := c.Scope
		var fits bool
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(sum(watts),0) <= $6::bigint
			FROM ccp_thermal_shadow_candidate.charges
			WHERE facility_id=$1 AND scope_kind=$2 AND domain_id=$3 AND source_id=$4 AND cdu_id=$5`,
			a.FacilityID, k.Kind, k.DomainID, k.SourceID, k.CDUID, c.RemainingWatts-c.DemandWatts).Scan(&fits); err != nil {
			return false, err
		}
		if !fits {
			return denied(FacilityShadowHeldCooling)
		}
	}
	if joint != nil {
		if err := joint.checkCapacity(ctx, tx, a.FacilityID); err != nil {
			if errors.Is(err, ErrThermalShadowExceeded) {
				return denied(FacilityShadowHeldPower)
			}
			return false, err
		}
	}
	now, err := nowValid()
	if err != nil {
		return false, err
	}
	if preview != nil {
		record(FacilityShadowFits, now)
		return false, nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO ccp_thermal_shadow_candidate.reservations
		(allocation_id,tenant_id,workload_id,provider_id,generation,create_operation_id,workload_version,allocation_version,
		 facility_id,topology_revision,budget_revision,budget_sha256,demand_sha256,recorded_at,evidence_expires_at,
		 demand_payload,demand_signature,host_charges)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18::jsonb)`,
		b.Scope.AllocationID, b.Scope.TenantID, b.Scope.WorkloadID, b.Scope.ProviderID, b.Generation, b.CreateOperationID, b.WorkloadVersion, b.AllocationVersion,
		a.FacilityID, a.TopologyRevision, a.BudgetRevision, budgetDigest, demandDigest, now, expires, payload, signature, hostJSON)
	if err != nil {
		return false, err
	}
	for _, c := range a.Constraints {
		k := c.Scope
		if _, err := tx.ExecContext(ctx, `INSERT INTO ccp_thermal_shadow_candidate.charges
			(allocation_id,facility_id,scope_kind,domain_id,source_id,cdu_id,watts) VALUES($1,$2,$3,$4,$5,$6,$7)`,
			b.Scope.AllocationID, a.FacilityID, k.Kind, k.DomainID, k.SourceID, k.CDUID, c.DemandWatts); err != nil {
			return false, err
		}
	}
	if joint != nil {
		if err := joint.insert(ctx, tx, b.Scope.AllocationID, a.FacilityID); err != nil {
			return false, err
		}
	}
	// A transaction can wait on another database lock after the initial
	// check. Reject any observed expiry before returning to the sole commit
	// owner. This is not a promise about state after commit.
	if _, err := nowValid(); err != nil {
		return false, err
	}
	return true, nil
}
