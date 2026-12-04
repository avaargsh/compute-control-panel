package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

const draAllocationReleasedEvent = "compute.allocation.released.v1"

// commitDRARelease is an unmounted controller-side transaction boundary.
// Only an independently authenticated route, policy-selected sources and
// trusted live Kubernetes observations may reach it. The signed receipt is
// not a release command. No production role or HTTP endpoint is provisioned.
// Returns true for a new commit and false for an exact historical replay;
// replay is not a new authorization. Any failure rolls back both projections
// and the Outbox event. This path does not write Usage or Cost records.
func commitDRARelease(ctx context.Context, db *sql.DB, scope DRAHistoryScope, ids [2]DRAHistorySourceIdentity, verifier *provider.DRAUnprepareVerifier, c provider.ReleaseEvidenceCandidate, signed provider.SignedDRAUnprepare, asOf time.Time) (bool, error) {
	if ctx == nil || db == nil || c.PreDeleteSnapshot == nil || scope.TenantID != c.Create.TenantID ||
		scope.ProviderID != c.Create.ProviderID || scope.ClusterID != signed.Event.ClusterID || scope.Namespace != signed.Event.ClaimNamespace {
		return false, provider.ErrDRAReceiptSourceUntrusted
	}
	verified, err := verifier.Correlate(c, signed, asOf)
	if err != nil {
		return false, err
	}
	// Stable identity is independent of observations and caller retry IDs.
	// The exact evidence digest below distinguishes conflicting replays.
	r := verified.Release
	identity, err := json.Marshal([3]string{r.TenantID, r.AllocationID, r.DeleteOperationID})
	if err != nil {
		return false, err
	}
	eventID := draHistoryPayloadDigest("CCP:DRA:ReleaseCommitEvent:v1\n", identity)
	// Normalize all time-bearing historical fields, preserving every other
	// collected field. No raw signed envelopes or secrets enter the Outbox.
	c.Create.LeaseExpiresAt = c.Create.LeaseExpiresAt.UTC()
	c.Delete.LeaseExpiresAt = c.Delete.LeaseExpiresAt.UTC()
	c.ProviderAbsence.ObservedAt = c.ProviderAbsence.ObservedAt.UTC()
	pin := *c.PreDeleteSnapshot
	pin.ObservedAt = pin.ObservedAt.UTC()
	c.PreDeleteSnapshot = &pin
	raw, err := json.Marshal(struct {
		Scope     DRAHistoryScope
		Sources   [2]DRAHistorySourceIdentity
		Candidate provider.ReleaseEvidenceCandidate
		Receipt   provider.DRAUnprepareCorrelation
	}{scope, ids, c, verified})
	if err != nil {
		return false, err
	}
	evidenceDigest := draHistoryPayloadDigest("CCP:DRA:ReleaseCommitEvidence:v1\n", raw)

	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var allocationPhase, workloadPhase string
	var allocationVersion, workloadVersion, observedGeneration int64
	// Serialize new commits and retries using the same authoritative rows.
	err = tx.QueryRowContext(ctx, `SELECT a.phase,w.observed_phase,a.version,w.version,w.observed_generation
		FROM public.compute_workloads w JOIN public.compute_allocations a
		ON a.tenant_id=w.tenant_id AND a.workload_id=w.workload_id
		WHERE w.tenant_id=$1 AND w.workload_id=$2 AND a.allocation_id=$3
		AND w.latest_allocation_id=a.allocation_id AND a.provider_id=$4
		AND w.desired_state='DELETE_REQUESTED' AND w.desired_generation=$5 AND a.desired_generation=$6
		FOR UPDATE OF w,a`, r.TenantID, r.WorkloadID, r.AllocationID, r.ProviderID, c.Delete.Generation, c.Create.Generation).Scan(&allocationPhase, &workloadPhase, &allocationVersion, &workloadVersion, &observedGeneration)
	if err != nil {
		return false, postgres.ErrReleaseCommitFence
	}
	replay := allocationPhase == "RELEASED" && workloadPhase == "RELEASED" && observedGeneration == int64(c.Delete.Generation)
	if !replay {
		if allocationPhase != "RELEASING" || workloadPhase != "RELEASING" || allocationVersion == math.MaxInt64 || workloadVersion == math.MaxInt64 {
			return false, postgres.ErrReleaseCommitFence
		}
		allocationVersion++
		workloadVersion++
	}
	payload, err := json.Marshal(map[string]any{
		"workload_id": r.WorkloadID, "allocation_id": r.AllocationID, "provider_id": r.ProviderID,
		"create_operation_id": c.Create.ID, "delete_operation_id": r.DeleteOperationID,
		"allocation_generation": c.Create.Generation, "desired_generation": c.Delete.Generation,
		"allocation_version": allocationVersion, "workload_version": workloadVersion,
		"phase": "RELEASED", "evidence_digest": evidenceDigest,
		"driver_event_id": signed.Event.EventID, "driver_payload_digest": verified.PayloadSHA256,
		"predelete_snapshot_digest": verified.PreDeleteSnapshotDigest,
	})
	if err != nil {
		return false, err
	}
	if replay {
		var exact bool
		err = tx.QueryRowContext(ctx, `SELECT payload=$4::jsonb FROM public.compute_outbox_events
			WHERE event_id=$1 AND tenant_id=$2 AND aggregate_id=$3 AND producer='compute-control-panel'
			AND aggregate_type='compute_allocation' AND event_type='compute.allocation.released.v1' AND schema_version=1`, eventID, r.TenantID, r.AllocationID, payload).Scan(&exact)
		if err != nil || !exact {
			return false, postgres.ErrReleaseCommitFence
		}
		return false, tx.Commit()
	}
	fence, err := postgres.ResolveReleaseCommitFence(ctx, tx, r.TenantID, r.WorkloadID, r.AllocationID, c.Create.ID, c.Delete.ID)
	if err != nil {
		return false, err
	}
	if fence.AllocationVersion != allocationVersion-1 || fence.WorkloadVersion != workloadVersion-1 {
		return false, postgres.ErrReleaseCommitFence
	}
	ops, err := postgres.ReadFencedHistoricalReleaseOperations(ctx, tx, pin, fence)
	if err != nil {
		return false, err
	}
	// Reuse the existing event sequence (not the row version) and the
	// authoritative DELETE reconciliation event's correlation/causation.
	var sequence int64
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(aggregate_version),0)+1 FROM public.compute_outbox_events
		WHERE producer='compute-control-panel' AND tenant_id=$1 AND aggregate_type='compute_allocation' AND aggregate_id=$2`, r.TenantID, r.AllocationID).Scan(&sequence); err != nil {
		return false, err
	}
	// Verify last, with all state locks already held. Do not perform external
	// I/O after this check, and retain all source locks through commit.
	if err = validateDRAReleaseEvidenceSameTx(ctx, tx, scope, ids, fence, verifier, c, signed, asOf); err != nil {
		return false, err
	}
	update, err := tx.ExecContext(ctx, `UPDATE public.compute_allocations SET phase='RELEASED',version=version+1,observed_at=clock_timestamp(),updated_at=clock_timestamp()
		WHERE tenant_id=$1 AND allocation_id=$2 AND workload_id=$3 AND provider_id=$4 AND desired_generation=$5 AND version=$6 AND phase='RELEASING'`, r.TenantID, r.AllocationID, r.WorkloadID, r.ProviderID, fence.AllocationGeneration, fence.AllocationVersion)
	if err != nil {
		return false, err
	}
	if n, err := update.RowsAffected(); err != nil || n != 1 {
		return false, postgres.ErrReleaseCommitFence
	}
	update, err = tx.ExecContext(ctx, `UPDATE public.compute_workloads SET observed_phase='RELEASED',observed_generation=desired_generation,version=version+1,updated_at=clock_timestamp()
		WHERE tenant_id=$1 AND workload_id=$2 AND latest_allocation_id=$3 AND desired_generation=$4 AND version=$5 AND desired_state='DELETE_REQUESTED' AND observed_phase='RELEASING'`, r.TenantID, r.WorkloadID, r.AllocationID, fence.DeleteGeneration, fence.WorkloadVersion)
	if err != nil {
		return false, err
	}
	if n, err := update.RowsAffected(); err != nil || n != 1 {
		return false, postgres.ErrReleaseCommitFence
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO public.compute_outbox_events(event_id,producer,event_type,schema_version,tenant_id,aggregate_type,aggregate_id,aggregate_version,occurred_at,correlation_id,causation_id,payload)
		VALUES($1,'compute-control-panel',$2,1,$3,'compute_allocation',$4,$5,clock_timestamp(),$6,$7,$8::jsonb)`, eventID, draAllocationReleasedEvent, r.TenantID, r.AllocationID, sequence, ops.Absence.CorrelationID, ops.Absence.EventID, payload); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
