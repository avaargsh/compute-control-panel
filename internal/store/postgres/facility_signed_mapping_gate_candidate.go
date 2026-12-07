package postgres

import (
	"context"
	"database/sql"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/observation"
)

// lockSignedFacilityMappingCandidate joins a fresh signed scope roster to
// independently stored mapping approval, and requires the exact same global
// domains in the proposed reservation. It does not authorize watts, validate
// current allocation versions or write a hold. The eventual sole writer must
// also lock the authoritative allocation/CREATE and placement envelope in its
// existing order, then revalidate evidence after all waits.
func lockSignedFacilityMappingCandidate(ctx context.Context, tx *sql.Tx, p facilityReserveRequest, v observation.VerifiedFacilityAssessment, mapping *facility.CanonicalMapping) (facilityMappingApprovalReceipt, error) {
	deny := func(err error) (facilityMappingApprovalReceipt, error) {
		return facilityMappingApprovalReceipt{}, err
	}
	if ctx == nil || tx == nil {
		return deny(errFacilityFence)
	}
	demands, err := canonicalFacilityDemands(p)
	if err != nil {
		return deny(err)
	}
	b := v.Allocation()
	if !b.Valid() || b.Generation != p.Generation || b.Scope != (observation.ThermalAllocationScope{
		TenantID: p.TenantID, ProjectID: p.ProjectID, WorkloadID: p.WorkloadID,
		AllocationID: p.AllocationID, ProviderID: p.ProviderID, PoolID: p.PoolID,
	}) {
		return deny(errFacilityFence)
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
		return deny(err)
	}
	pin, scopes, err := observation.SignedFacilityConstraintRoster(now, v)
	if err != nil {
		return deny(errFacilityFence)
	}
	domains, receipt, err := lockFacilityMappingApprovalCandidate(ctx, tx, pin, mapping, scopes)
	if err != nil {
		return deny(err)
	}
	if len(domains) != len(demands) {
		return deny(errFacilityFence)
	}
	for i, domain := range domains {
		if demands[i].Domain != domain {
			return deny(errFacilityFence)
		}
	}
	// The approval lock may have waited past signed evidence expiry.
	if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
		return deny(err)
	}
	if !v.FreshAt(now) || !now.Before(receipt.validUntil) {
		return deny(errFacilityFence)
	}
	return receipt, nil
}
