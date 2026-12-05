package postgres

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// assessFacilityAdmissionCandidate is an unmounted rehearsal of quota-pending
// facility admission. CREATE already dispatched a suspended Job using the
// pre-dispatch commitment. Re-evaluate the exact committed set, not a second
// reservation and never an idempotent reserve/commit replay. The administrative
// envelope establishes conservative coverage; real topology issuance and
// native evidence source authentication remain outside this candidate. The result is
// valid only for this observation and transaction, not permission to mutate
// Kueue status later. In particular no Retry/Rejected is sent to active Jobs.
func (r *Repository) assessFacilityAdmissionCandidate(ctx context.Context, p facilityReserveRequest, e provider.KueueJobEvidence, checkName, clusterQueue string) (bool, error) {
	demands, err := canonicalFacilityDemands(p)
	if err != nil {
		return false, err
	}
	if err := provider.AssessFacilityAdmissionPending(e, checkName, clusterQueue); err != nil {
		return false, err
	}
	if e.TenantID != p.TenantID || e.WorkloadID != p.WorkloadID || e.DesiredGeneration != uint64(p.Generation) {
		return false, errFacilityFence
	}

	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	scope, err := lockFacilityAllocation(ctx, tx, p)
	if err != nil {
		return false, err
	}
	if !scope.current(p) || scope.phase != "PENDING" {
		return false, errFacilityFence
	}
	create, err := lockFacilityAcceptedCreate(ctx, tx, p)
	if err != nil {
		return false, err
	}
	if create.Status != operation.Succeeded || create.ReconcileRequired || create.CleanupRequired ||
		create.ProviderResourceID != e.Job.Namespace+"/"+e.Job.Name || create.ProviderResourceUID != e.Job.UID {
		return false, errFacilityFence
	}
	// The accepted CREATE and immutable acknowledged Job pin must agree.
	// Query all binding fields, not just a caller-supplied name or UID.
	var pinned bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM public.kueue_job_create_pins
		WHERE namespace=$1 AND tenant_id=$2 AND operation_id=$3 AND job_name=$4 AND job_uid=$5
		AND workload_id=$6 AND provider_id=$7 AND idempotency_key=$8 AND request_digest=$9
		AND desired_generation=$10 AND operation_kind='CREATE' AND target_resource_id=$11 AND target_resource_uid=$12)`,
		e.Job.Namespace, p.TenantID, create.ID, e.Job.Name, e.Job.UID, p.WorkloadID, p.ProviderID,
		create.IdempotencyKey, create.RequestDigest, p.Generation, create.TargetResourceID, create.TargetResourceUID).Scan(&pinned)
	if err != nil {
		return false, err
	}
	if !pinned {
		return false, errFacilityFence
	}
	existing, receipts, state, boundCreate, err := readFacilityReceipts(ctx, tx, p)
	if err != nil {
		return false, err
	}
	if state != "COMMITTED" || boundCreate != create.ID || !slices.Equal(existing, demands) {
		return false, errFacilityFence
	}

	topology, err := lockFacilityTopology(ctx, tx, p, create.ID, demands)
	if err != nil {
		return false, err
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
		if err := requireFacilityTelemetryCandidate(ctx, tx, l); err != nil {
			return false, err
		}
		proof := receipts[d.Domain]
		if l.snapshot.Revision != d.Revision || l.digest != proof.digest ||
			!l.validUntil.Equal(proof.validUntil) || l.qualificationState != "QUALIFIED" ||
			l.qualificationEvidenceType != "REAL" || !l.qualification.same(proof.qualification) || !topology.same(proof.topology) {
			return false, errFacilityFence
		}
		locked[i] = l
	}
	for i, d := range demands {
		l := &locked[i]
		if err := readFacilityDomainCharges(ctx, tx, d, &l.snapshot); err != nil {
			return false, err
		}
		budget, err := facility.EvaluateBudget(l.snapshot)
		if err != nil || !budget.ActualKnown || budget.ActualOverageWatts != 0 || budget.DeficitWatts != 0 {
			return false, errFacilityCapacity
		}
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return false, err
	}
	if !now.Before(topology.validUntil) {
		return false, errFacilityFence
	}
	for _, l := range locked {
		if !now.Before(l.validUntil) || !now.Before(l.qualification.validUntil) {
			return false, errFacilityFence
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
