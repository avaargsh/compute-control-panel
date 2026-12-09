package postgres

import (
	"context"
	"database/sql"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/operation"
)

// lockSignedFacilityMappingCandidate joins a fresh signed scope roster to
// independently stored mapping approval, and requires the exact same global
// domains in the proposed reservation. It locks the exact accepted CREATE
// and allocation versions in the existing global ledger order. Each domain
// must cover the entire signed demand for its own dimension; this is a
// conservative minimum, not independent physical watt qualification. It
// does not write a hold. The eventual sole writer must also lock
// the placement envelope and capacity domains, then revalidate evidence.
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
	if err := lockSignedFacilityCurrentBindingCandidate(ctx, tx, p, b); err != nil {
		return deny(err)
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
	power, cooling, err := signedFacilityWattFloor(v)
	if err != nil {
		return deny(err)
	}
	for i, domain := range domains {
		if demands[i].Domain != domain {
			return deny(errFacilityFence)
		}
		minimum := power
		if domain.Kind == facility.Cooling {
			minimum = cooling
		}
		if demands[i].Watts < minimum {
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

// signedFacilityWattFloor takes the facility-level total once per dimension,
// not the sum of hierarchical rack/feed/CDU charges. The global pre-placement
// ledger charges the complete workload upper bound on each possible domain.
// A greater independently qualified envelope is allowed; this floor cannot
// establish placement coverage or authorize a reservation by itself.
func signedFacilityWattFloor(v observation.VerifiedFacilityAssessment) (int64, int64, error) {
	a := v.Assessment()
	var power, cooling int64
	for _, c := range a.Power.Constraints {
		if c.Scope.Kind == observation.PowerConstraintFacility {
			if power != 0 || c.Scope.ID != "" || c.DemandWatts <= 0 {
				return 0, 0, errFacilityFence
			}
			power = c.DemandWatts
		}
	}
	for _, c := range a.Cooling.Constraints {
		if c.Scope.Kind == observation.ThermalConstraintFacility {
			if cooling != 0 || c.Scope.DomainID != "" || c.Scope.SourceID != "" || c.Scope.CDUID != "" || c.DemandWatts <= 0 {
				return 0, 0, errFacilityFence
			}
			cooling = c.DemandWatts
		}
	}
	if power <= 0 || cooling <= 0 {
		return 0, 0, errFacilityFence
	}
	return power, cooling, nil
}

// lockSignedFacilityCurrentBindingCandidate follows the global ledger lock
// order (Workload -> Allocation -> accepted CREATE NOWAIT). Never call the
// shadow operation-first locker while holding these locks. The durable
// acceptance identifies the CREATE, not a caller-chosen operation ID.
func lockSignedFacilityCurrentBindingCandidate(ctx context.Context, tx *sql.Tx, p facilityReserveRequest, b observation.ThermalAllocationBinding) error {
	if ctx == nil || tx == nil || !b.Valid() || b.Generation != p.Generation ||
		b.Scope != (observation.ThermalAllocationScope{
			TenantID: p.TenantID, ProjectID: p.ProjectID, WorkloadID: p.WorkloadID,
			AllocationID: p.AllocationID, ProviderID: p.ProviderID, PoolID: p.PoolID,
		}) {
		return errFacilityFence
	}
	s, err := lockFacilityAllocation(ctx, tx, p)
	if err != nil {
		return err
	}
	if !s.current(p) || s.workloadPhase != "ACCEPTED" || s.phase != "PENDING" ||
		s.workloadVersion != b.WorkloadVersion || s.allocationVersion != b.AllocationVersion {
		return errFacilityFence
	}
	create, err := lockFacilityAcceptedCreate(ctx, tx, p)
	if err != nil {
		return err
	}
	if create.Validate() != nil || create.ID != b.CreateOperationID || create.RequestDigest != b.CreateRequestDigest ||
		create.Kind != operation.Create || create.Status != operation.Pending || create.Version != b.CreateVersion ||
		create.Generation != uint64(b.Generation) || create.FenceToken != 0 ||
		create.TargetResourceID != "" || create.TargetResourceUID != "" || create.ProviderResourceID != "" || create.ProviderResourceUID != "" ||
		create.CleanupRequired || create.ReconcileRequired || create.ErrorCode != "" || create.ManualReviewCode != "" {
		return errFacilityFence
	}
	var digest string
	var count int64
	if err := tx.QueryRowContext(ctx, `SELECT request_digest,
		(SELECT count(*) FROM public.compute_operations WHERE tenant_id=$1 AND workload_id=$2 AND desired_generation=$3)
		FROM public.compute_workloads WHERE tenant_id=$1 AND workload_id=$2`,
		p.TenantID, p.WorkloadID, p.Generation).Scan(&digest, &count); err != nil {
		return err
	}
	if digest != b.WorkloadRequestDigest || count != 1 {
		return errFacilityFence
	}
	return nil
}
