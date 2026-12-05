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
// envelope establishes conservative coverage. An independently registered
// adapter key authenticates the snapshot, but real topology/source issuance
// remains outside this candidate. The result is valid only for this
// observation and transaction, not permission to mutate
// Kueue status later. In particular no Retry/Rejected is sent to active Jobs.
func (r *Repository) assessFacilityAdmissionCandidate(ctx context.Context, p facilityReserveRequest, signed provider.SignedFacilityAdmissionObservation) (bool, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := checkFacilityAdmissionCandidateTx(ctx, tx, p, signed); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// The caller must keep this transaction open until the candidate decision is
// recorded or rechecked. No independently replayable admission authority is
// returned from this helper.
func checkFacilityAdmissionCandidateTx(ctx context.Context, tx *sql.Tx, p facilityReserveRequest, signed provider.SignedFacilityAdmissionObservation) (facilityAdmissionDecisionBasis, error) {
	demands, err := canonicalFacilityDemands(p)
	if err != nil {
		return facilityAdmissionDecisionBasis{}, err
	}
	o := signed.Observation
	e := o.Evidence
	if err := provider.AssessFacilityAdmissionPending(e, o.CheckName, o.ClusterQueue); err != nil {
		return facilityAdmissionDecisionBasis{}, err
	}
	if o.TenantID != p.TenantID || o.ProviderID != p.ProviderID || o.AllocationID != p.AllocationID ||
		e.TenantID != p.TenantID || e.WorkloadID != p.WorkloadID || e.DesiredGeneration != uint64(p.Generation) {
		return facilityAdmissionDecisionBasis{}, errFacilityFence
	}

	scope, err := lockFacilityAllocation(ctx, tx, p)
	if err != nil {
		return facilityAdmissionDecisionBasis{}, err
	}
	if !scope.current(p) || scope.phase != "PENDING" {
		return facilityAdmissionDecisionBasis{}, errFacilityFence
	}
	create, err := lockFacilityAcceptedCreate(ctx, tx, p)
	if err != nil {
		return facilityAdmissionDecisionBasis{}, err
	}
	if create.Status != operation.Succeeded || create.ReconcileRequired || create.CleanupRequired ||
		o.CreateOperationID != create.ID || o.RequestDigest != create.RequestDigest ||
		create.ProviderResourceID != e.Job.Namespace+"/"+e.Job.Name || create.ProviderResourceUID != e.Job.UID {
		return facilityAdmissionDecisionBasis{}, errFacilityFence
	}
	// Lock the independently provisioned source row until the assessment
	// ends. A revocation that wins the lock becomes visible before success.
	policy, err := lockFacilityAdmissionSource(ctx, tx, p, o)
	if err != nil {
		return facilityAdmissionDecisionBasis{}, err
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return facilityAdmissionDecisionBasis{}, err
	}
	if err := provider.VerifyFacilityAdmissionSource(signed, policy, now); err != nil {
		return facilityAdmissionDecisionBasis{}, err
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
		return facilityAdmissionDecisionBasis{}, err
	}
	if !pinned {
		return facilityAdmissionDecisionBasis{}, errFacilityFence
	}
	existing, receipts, state, boundCreate, err := readFacilityReceipts(ctx, tx, p)
	if err != nil {
		return facilityAdmissionDecisionBasis{}, err
	}
	if state != "COMMITTED" || boundCreate != create.ID || !slices.Equal(existing, demands) {
		return facilityAdmissionDecisionBasis{}, errFacilityFence
	}

	topology, err := lockFacilityTopology(ctx, tx, p, create.ID, demands)
	if err != nil {
		return facilityAdmissionDecisionBasis{}, err
	}
	locked := make([]facilityLockedDomain, len(demands))
	for i, d := range demands {
		l, err := lockFacilityDomain(ctx, tx, d)
		if errors.Is(err, sql.ErrNoRows) {
			return facilityAdmissionDecisionBasis{}, errFacilityFence
		}
		if err != nil {
			return facilityAdmissionDecisionBasis{}, err
		}
		if err := requireFacilityTelemetryCandidate(ctx, tx, &l); err != nil {
			return facilityAdmissionDecisionBasis{}, err
		}
		proof := receipts[d.Domain]
		if !currentFacilityTelemetry(l, proof.telemetry, proof.commitRevision, proof.commitDigest, proof.commitValidUntil) ||
			l.qualificationState != "QUALIFIED" ||
			l.qualificationEvidenceType != "REAL" || !l.qualification.same(proof.qualification) || !topology.same(proof.topology) {
			return facilityAdmissionDecisionBasis{}, errFacilityFence
		}
		locked[i] = l
	}
	for i, d := range demands {
		l := &locked[i]
		if err := readFacilityDomainCharges(ctx, tx, d, &l.snapshot); err != nil {
			return facilityAdmissionDecisionBasis{}, err
		}
		budget, err := facility.EvaluateBudget(l.snapshot)
		if err != nil || !budget.ActualKnown || budget.ActualOverageWatts != 0 || budget.DeficitWatts != 0 {
			return facilityAdmissionDecisionBasis{}, errFacilityCapacity
		}
	}
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return facilityAdmissionDecisionBasis{}, err
	}
	// An assertion that expired while waiting for another domain lock
	// cannot be revived by its successful initial signature verification.
	if err := provider.VerifyFacilityAdmissionSource(signed, policy, now); err != nil {
		return facilityAdmissionDecisionBasis{}, err
	}
	if !now.Before(topology.validUntil) {
		return facilityAdmissionDecisionBasis{}, errFacilityFence
	}
	for _, l := range locked {
		if !now.Before(l.validUntil) || !now.Before(l.qualification.validUntil) {
			return facilityAdmissionDecisionBasis{}, errFacilityFence
		}
	}
	return buildFacilityAdmissionDecisionBasis(p, scope, create, policy, o, topology, demands, receipts, locked, now)
}

func lockFacilityAdmissionSource(ctx context.Context, tx *sql.Tx, p facilityReserveRequest, o provider.FacilityAdmissionObservation) (provider.FacilityAdmissionSourcePolicy, error) {
	var policy provider.FacilityAdmissionSourcePolicy
	var maxAge int64
	var state string
	var key []byte
	err := tx.QueryRowContext(ctx, `SELECT s.tenant_id,s.provider_id,s.cluster_scope,s.namespace,s.source_id,s.key_id,
		s.check_name,s.cluster_queue,s.public_key,s.valid_from,s.valid_until,s.maximum_age_seconds,s.state
		FROM public.compute_facility_admission_sources s JOIN public.compute_providers p
		ON p.provider_id=s.provider_id AND p.cluster_scope=s.cluster_scope
		WHERE s.tenant_id=$1 AND s.provider_id=$2 AND s.cluster_scope=$3 AND s.namespace=$4
		AND s.source_id=$5 AND s.key_id=$6 FOR SHARE OF s`,
		p.TenantID, p.ProviderID, o.ClusterScope, o.Evidence.Job.Namespace, o.SourceID, o.KeyID).
		Scan(&policy.TenantID, &policy.ProviderID, &policy.ClusterScope, &policy.Namespace, &policy.SourceID,
			&policy.KeyID, &policy.CheckName, &policy.ClusterQueue, &key, &policy.ValidFrom,
			&policy.ValidUntil, &maxAge, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return provider.FacilityAdmissionSourcePolicy{}, provider.ErrInvalidFacilityAdmissionEvidence
	}
	if err != nil {
		return provider.FacilityAdmissionSourcePolicy{}, err
	}
	policy.PublicKey = key
	policy.MaximumAge = time.Duration(maxAge) * time.Second
	policy.Revoked = state != "ACTIVE"
	return policy, nil
}
