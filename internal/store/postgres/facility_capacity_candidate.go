package postgres

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
)

var (
	errFacilityFence    = errors.New("facility reservation scope or revision is not current")
	errFacilityCapacity = errors.New("facility capacity unavailable or unproven")
)

type facilityDemand struct {
	Domain   facility.Domain
	Revision int64
	Watts    int64
}

type facilityReserveRequest struct {
	TenantID, ProjectID, Service, ResourceType, ResourceID string
	WorkloadID, AllocationID, ProviderID, PoolID           string
	Generation                                             int64
	Demands                                                []facilityDemand
}

func canonicalFacilityDemands(p facilityReserveRequest) ([]facilityDemand, error) {
	for _, id := range []string{p.TenantID, p.ProjectID, p.Service, p.ResourceType, p.ResourceID,
		p.WorkloadID, p.AllocationID, p.ProviderID, p.PoolID} {
		if !outboxLabel(id) || strings.ContainsRune(id, 0) {
			return nil, errFacilityFence
		}
	}
	if p.Generation <= 0 || len(p.Demands) == 0 || len(p.Demands) > 64 {
		return nil, errFacilityFence
	}
	demands := slices.Clone(p.Demands)
	for _, d := range demands {
		if !outboxLabel(d.Domain.ID) || strings.ContainsRune(d.Domain.ID, 0) ||
			(d.Domain.Kind != facility.Power && d.Domain.Kind != facility.Cooling) || d.Revision <= 0 || d.Watts <= 0 {
			return nil, errFacilityFence
		}
	}
	slices.SortFunc(demands, func(a, b facilityDemand) int {
		if n := strings.Compare(a.Domain.ID, b.Domain.ID); n != 0 {
			return n
		}
		return strings.Compare(string(a.Domain.Kind), string(b.Domain.Kind))
	})
	for i := 1; i < len(demands); i++ {
		if demands[i-1].Domain == demands[i].Domain {
			return nil, errFacilityFence
		}
	}
	return demands, nil
}

type facilityLockedDomain struct {
	snapshot   facility.BudgetSnapshot
	digest     string
	validUntil time.Time
}

func lockFacilityDomain(ctx context.Context, tx *sql.Tx, d facilityDemand) (facilityLockedDomain, error) {
	var l facilityLockedDomain
	var unmanaged, actual sql.NullInt64
	l.snapshot.Domain = d.Domain
	err := tx.QueryRowContext(ctx, `SELECT revision,rated_watts,qualified_watts,operational_watts,
		safety_margin_watts,unmanaged_watts,actual_managed_watts,evidence_digest,valid_until
		FROM public.compute_facility_capacity_domains WHERE domain_id=$1 AND kind=$2 FOR UPDATE`,
		d.Domain.ID, d.Domain.Kind).Scan(&l.snapshot.Revision, &l.snapshot.RatedWatts, &l.snapshot.QualifiedWatts,
		&l.snapshot.OperationalWatts, &l.snapshot.SafetyMarginWatts, &unmanaged, &actual, &l.digest, &l.validUntil)
	if err != nil {
		return facilityLockedDomain{}, err
	}
	if unmanaged.Valid {
		l.snapshot.UnmanagedWatts = &unmanaged.Int64
	}
	if actual.Valid {
		l.snapshot.ActualManagedWatts = &actual.Int64
	}
	return l, nil
}

// reserveFacilityCandidate is deliberately unmounted and uses only a dedicated
// administrative candidate database in CI. It records RESERVED accounting
// entries; it does not admit, start, update or release any Workload/Allocation.
// Every writer must use the same Workload -> Allocation -> sorted domain lock
// order. Domain sums are read in new READ COMMITTED statements after locking,
// so different tenants cannot each reserve the same physical headroom.
func (r *Repository) reserveFacilityCandidate(ctx context.Context, p facilityReserveRequest) (bool, error) {
	return r.reserveOrCommitFacilityCandidate(ctx, p, false)
}

// commitFacilityCandidate promotes the entire exact reserved demand set.
// This is an unmounted accounting rehearsal, NOT an admission grant,
// Kueue status update, qualification authority or provider dispatch.
func (r *Repository) commitFacilityCandidate(ctx context.Context, p facilityReserveRequest) (bool, error) {
	return r.reserveOrCommitFacilityCandidate(ctx, p, true)
}

func (r *Repository) reserveOrCommitFacilityCandidate(ctx context.Context, p facilityReserveRequest, commit bool) (bool, error) {
	demands, err := canonicalFacilityDemands(p)
	if err != nil {
		return false, err
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var generation int64
	var state, phase string
	var latest sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT desired_generation,desired_state,latest_allocation_id
		FROM public.compute_workloads WHERE tenant_id=$1 AND project_id=$2 AND workload_id=$3
		AND owner_service=$4 AND owner_resource_type=$5 AND owner_resource_id=$6 FOR UPDATE`,
		p.TenantID, p.ProjectID, p.WorkloadID, p.Service, p.ResourceType, p.ResourceID).Scan(&generation, &state, &latest)
	if errors.Is(err, sql.ErrNoRows) {
		return false, errFacilityFence
	}
	if err != nil {
		return false, err
	}
	err = tx.QueryRowContext(ctx, `SELECT phase FROM public.compute_allocations WHERE allocation_id=$1
		AND workload_id=$2 AND tenant_id=$3 AND provider_id=$4 AND pool_id=$5 AND desired_generation=$6 FOR UPDATE`,
		p.AllocationID, p.WorkloadID, p.TenantID, p.ProviderID, p.PoolID, p.Generation).Scan(&phase)
	if errors.Is(err, sql.ErrNoRows) {
		return false, errFacilityFence
	}
	if err != nil {
		return false, err
	}

	// Historical exact replay is non-actuating even if evidence has expired
	// or the Allocation has subsequently entered a different phase.
	rows, err := tx.QueryContext(ctx, `SELECT domain_id,kind,domain_revision,watts,state,evidence_digest,evidence_valid_until
		FROM public.compute_facility_capacity_reservations WHERE allocation_id=$1 AND tenant_id=$2`, p.AllocationID, p.TenantID)
	if err != nil {
		return false, err
	}
	var existing []facilityDemand
	type receipt struct {
		digest     string
		validUntil time.Time
	}
	receipts := make(map[facility.Domain]receipt)
	var existingState string
	for rows.Next() {
		var d facilityDemand
		var state string
		var proof receipt
		if err := rows.Scan(&d.Domain.ID, &d.Domain.Kind, &d.Revision, &d.Watts, &state, &proof.digest, &proof.validUntil); err != nil {
			rows.Close()
			return false, err
		}
		if (state != "RESERVED" && state != "COMMITTED") || (existingState != "" && state != existingState) {
			rows.Close()
			return false, errFacilityFence
		}
		existingState = state
		receipts[d.Domain] = proof
		existing = append(existing, d)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return false, err
	}
	if len(existing) != 0 {
		replay := p
		replay.Demands = existing
		sorted, err := canonicalFacilityDemands(replay)
		if err != nil || !slices.Equal(sorted, demands) {
			return false, ErrIdempotencyConflict
		}
		if !commit || existingState == "COMMITTED" {
			return false, tx.Commit()
		}
	} else if commit {
		return false, errFacilityFence
	}
	if generation != p.Generation || state != "ACTIVE" || !latest.Valid || latest.String != p.AllocationID || phase != "PENDING" {
		return false, errFacilityFence
	}

	locked := make([]facilityLockedDomain, len(demands))
	for i, d := range demands {
		l, err := lockFacilityDomain(ctx, tx, d)
		if errors.Is(err, sql.ErrNoRows) {
			return false, errFacilityFence
		}
		if err != nil {
			return false, err
		}
		if l.snapshot.Revision != d.Revision {
			return false, errFacilityFence
		}
		if commit {
			proof := receipts[d.Domain]
			if l.digest != proof.digest || !l.validUntil.Equal(proof.validUntil) {
				return false, errFacilityFence
			}
		}
		locked[i] = l
	}
	for i, d := range demands {
		l := &locked[i]
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(sum(watts) FILTER (WHERE state='RESERVED'),0)::bigint,
			COALESCE(sum(watts) FILTER (WHERE state='COMMITTED'),0)::bigint
			FROM public.compute_facility_capacity_reservations WHERE domain_id=$1 AND kind=$2`,
			d.Domain.ID, d.Domain.Kind).Scan(&l.snapshot.ReservedWatts, &l.snapshot.CommittedWatts); err != nil {
			return false, err
		}
		budget, err := facility.EvaluateBudget(l.snapshot)
		// Unknown actual or an actual overage denies new commitments. For
		// promotion the requested watts are already charged as RESERVED:
		// requiring that much *additional* headroom would double-count.
		if err != nil || !budget.ActualKnown || budget.ActualOverageWatts != 0 ||
			budget.DeficitWatts != 0 || (!commit && budget.AvailableWatts < d.Watts) {
			return false, errFacilityCapacity
		}
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return false, err
	}
	for _, l := range locked {
		if !now.Before(l.validUntil) {
			return false, errFacilityFence
		}
	}
	if commit {
		result, err := tx.ExecContext(ctx, `UPDATE public.compute_facility_capacity_reservations
			SET state='COMMITTED',committed_at=clock_timestamp()
			WHERE allocation_id=$1 AND tenant_id=$2 AND state='RESERVED'`, p.AllocationID, p.TenantID)
		if err != nil {
			return false, err
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return false, err
		}
		if affected != int64(len(demands)) {
			return false, errFacilityFence
		}
		if err := tx.Commit(); err != nil {
			return false, err
		}
		return true, nil
	}
	for i, d := range demands {
		l := locked[i]
		if _, err := tx.ExecContext(ctx, `INSERT INTO public.compute_facility_capacity_reservations
			(allocation_id,workload_id,tenant_id,provider_id,desired_generation,domain_id,kind,domain_revision,watts,evidence_digest,evidence_valid_until,reserved_at)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,clock_timestamp())`,
			p.AllocationID, p.WorkloadID, p.TenantID, p.ProviderID, p.Generation, d.Domain.ID, d.Domain.Kind,
			d.Revision, d.Watts, l.digest, l.validUntil); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
