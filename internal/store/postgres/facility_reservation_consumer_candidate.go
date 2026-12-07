package postgres

import (
	"context"
	"database/sql"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/observation"
)

// The isolated candidate exposes only the exact permit binding. No receipt
// fields or watts are supplied by the runtime connection. In particular,
// success is reported only after the deferred database fences commit.
// The trusted service owns this transaction, never allowing a caller to
// force the deferred checks early or hold it open after validation.
func consumeFacilityReservationPermitCandidate(ctx context.Context, db *sql.DB, p facilityReserveRequest, verified observation.VerifiedFacilityAssessment, mapping *facility.CanonicalMapping, permitID string) (bool, error) {
	if db == nil || !validSHA256Digest(permitID) || !verified.Allocation().Valid() || mapping.Digest() == "" {
		return false, errFacilityFence
	}
	digest, err := signedFacilityRequestDigest(&facilitySignedReservation{evidence: verified, mapping: mapping})
	if err != nil {
		return false, err
	}
	demandDigest, err := facilityReservationDemandSetDigest(p)
	if err != nil {
		return false, err
	}
	binding := verified.Allocation()
	if binding.Generation != p.Generation || binding.Scope != (observation.ThermalAllocationScope{
		TenantID: p.TenantID, ProjectID: p.ProjectID, WorkloadID: p.WorkloadID,
		AllocationID: p.AllocationID, ProviderID: p.ProviderID, PoolID: p.PoolID,
	}) {
		return false, errFacilityFence
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var created bool
	if err := tx.QueryRowContext(ctx, `SELECT public.compute_facility_consume_reservation_permit($1,$2,$3,$4,$5)`,
		permitID, p.AllocationID, p.TenantID, digest, demandDigest).Scan(&created); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return created, nil
}
