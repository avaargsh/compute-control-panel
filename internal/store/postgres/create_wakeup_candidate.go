package postgres

import (
	"context"
	"database/sql"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
)

// CreateWakeupCandidate is a point-in-time durable identity snapshot only.
// Registration is not readiness, and the snapshot is neither a permit nor a
// lease. Intent is the verified persisted v1 request without authorization;
// the snapshot does not resolve profiles or grant provider eligibility.
type CreateWakeupCandidate struct {
	Acceptance WorkloadAcceptance
	Provider   ProviderRecord
	Intent     workloadintent.WorkloadCreateRequest
}

// GetAcceptedCreateWakeup resolves only an ordinary, current PENDING CREATE
// from its committed event, not from broker payload or an externally chosen
// operation ID. It performs no writes and never authorizes provider Apply.
// A future claim/start path must repeat the evidence under transaction locks
// and validate current authorization and eligibility.
func (r *Repository) GetAcceptedCreateWakeup(ctx context.Context, tenantID, eventID string) (CreateWakeupCandidate, error) {
	if !outboxLabel(tenantID) || !outboxLabel(eventID) {
		return CreateWakeupCandidate{}, operation.ErrInvalid
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return CreateWakeupCandidate{}, err
	}
	defer tx.Rollback()
	candidate, err := r.readAcceptedCreateWakeup(ctx, tx, tenantID, eventID, operation.Pending)
	if err != nil {
		return CreateWakeupCandidate{}, err
	}
	if err := tx.Commit(); err != nil {
		return CreateWakeupCandidate{}, err
	}
	return candidate, nil
}

// readAcceptedCreateWakeup uses the caller's snapshot or locked transaction.
// Pending is the only public wakeup state; Leased is for the internal,
// non-dispatching transition-fence candidate.
func (r *Repository) readAcceptedCreateWakeup(ctx context.Context, tx *sql.Tx, tenantID, eventID string, expectedStatus operation.Status) (CreateWakeupCandidate, error) {
	if expectedStatus != operation.Pending && expectedStatus != operation.Leased {
		return CreateWakeupCandidate{}, operation.ErrInvalid
	}
	got, err := r.readAcceptedCreateRecord(ctx, tx, tenantID, eventID)
	if err != nil {
		return CreateWakeupCandidate{}, err
	}
	accepted := got.Acceptance
	if accepted.Operation.Status != expectedStatus || accepted.Workload.DesiredGeneration != 1 ||
		accepted.Workload.DesiredState != "ACTIVE" || accepted.Workload.ObservedPhase != "ACCEPTED" ||
		!accepted.Workload.LatestAllocationID.Valid ||
		accepted.Workload.LatestAllocationID.String != accepted.Allocation.AllocationID ||
		accepted.Allocation.Phase != "PENDING" {
		return CreateWakeupCandidate{}, operation.ErrStale
	}
	if got.Provider.State != ProviderRegistered {
		return CreateWakeupCandidate{}, ErrProviderDraining
	}
	return got, nil
}

// readAcceptedCreateRecord resolves the immutable original identity without
// requiring that the Workload is still pending. It cannot authorize a new
// effect; current state and eligibility belong to the calling transition.
func (r *Repository) readAcceptedCreateRecord(ctx context.Context, tx *sql.Tx, tenantID, eventID string) (CreateWakeupCandidate, error) {
	var operationID, workloadID string
	err := tx.QueryRowContext(ctx, `SELECT o.compute_operation_id, o.workload_id
		FROM public.compute_outbox_events e JOIN public.compute_operations o
		ON o.tenant_id=e.tenant_id AND o.compute_operation_id=e.aggregate_id
		WHERE e.tenant_id=$1 AND e.event_id=$2 AND e.producer=$3
		AND e.aggregate_type='compute_operation' AND e.aggregate_version=1
		AND e.event_type=$4 AND e.schema_version=1
		AND o.operation_kind='CREATE' AND o.desired_generation=1
		AND o.allocation_id IS NOT NULL`, tenantID, eventID, producerName, operationPendingV1).
		Scan(&operationID, &workloadID)
	if err != nil {
		return CreateWakeupCandidate{}, err
	}
	if strings.HasPrefix(operationID, "pd-operation-") {
		return CreateWakeupCandidate{}, ErrAcceptanceIncomplete
	}

	var p AcceptWorkloadParams
	p.Workload.TenantID = tenantID
	var profileID, profileRevision sql.NullString
	var storedIntent []byte
	err = tx.QueryRowContext(ctx, `SELECT idempotency_key,request_digest,project_id,
		owner_service,owner_resource_type,owner_resource_id,compute_profile_id,compute_profile_revision,
        CASE WHEN octet_length(normalized_request::text) <= $3 THEN normalized_request::text END
		FROM public.compute_workloads WHERE tenant_id=$1 AND workload_id=$2`,
		tenantID, workloadID, 4*workloadintent.MaxCreateBody).Scan(&p.Workload.IdempotencyKey, &p.Workload.RequestDigest,
		&p.Workload.ProjectID, &p.Workload.OwnerService, &p.Workload.OwnerResourceType,
		&p.Workload.OwnerResourceID, &profileID, &profileRevision, &storedIntent)
	if err != nil {
		return CreateWakeupCandidate{}, err
	}
	p.Workload.ComputeProfileID, p.Workload.ComputeProfileRevision = profileID.String, profileRevision.String
	// JSONB retains semantics but not byte formatting. Reconstruct exactly the
	// original typed normalized bytes, independently of the stored digest.
	intent, normalized, actualDigest, err := DecodeWorkloadCreate(storedIntent)
	if err != nil || intent.Authorization != nil ||
		actualDigest != p.Workload.RequestDigest ||
		intent.ProjectID != p.Workload.ProjectID ||
		intent.OwnerRef.Service != p.Workload.OwnerService ||
		intent.OwnerRef.ResourceType != p.Workload.OwnerResourceType ||
		intent.OwnerRef.ResourceID != p.Workload.OwnerResourceID {
		return CreateWakeupCandidate{}, ErrAcceptanceIncomplete
	}
	if intent.ComputeProfileRef == nil {
		if profileID.Valid || profileRevision.Valid {
			return CreateWakeupCandidate{}, ErrAcceptanceIncomplete
		}
	} else if !profileID.Valid || !profileRevision.Valid ||
		profileID.String != intent.ComputeProfileRef.ID || profileRevision.String != intent.ComputeProfileRef.Revision {
		return CreateWakeupCandidate{}, ErrAcceptanceIncomplete
	}
	// Reject noncanonical field aliases, omitted/empty fields differently
	// represented by json.Marshal, or any other unexpected stored shape even
	// if encoding/json reconstructs the same typed request. Same snapshot.
	var exactShape bool
	err = tx.QueryRowContext(ctx, `SELECT normalized_request=$3::jsonb
        FROM public.compute_workloads WHERE tenant_id=$1 AND workload_id=$2`,
		tenantID, workloadID, normalized).Scan(&exactShape)
	if err != nil {
		return CreateWakeupCandidate{}, err
	}
	if !exactShape {
		return CreateWakeupCandidate{}, ErrAcceptanceIncomplete
	}
	digest, err := CreateOperationIntentDigest(p.Workload.RequestDigest)
	if err != nil {
		return CreateWakeupCandidate{}, err
	}
	p.Operation = operation.Operation{
		TenantID: tenantID, Kind: operation.Create, Generation: 1,
		IdempotencyKey: CreateOperationIdempotencyKey(tenantID, p.Workload.IdempotencyKey),
		RequestDigest:  digest,
	}
	accepted, err := r.readAcceptanceReplay(ctx, tx, p)
	if err != nil {
		return CreateWakeupCandidate{}, err
	}
	if accepted.OperationEventID != eventID || accepted.Operation.ID != operationID ||
		accepted.Workload.WorkloadID != workloadID {
		return CreateWakeupCandidate{}, ErrAcceptanceIncomplete
	}
	provider, err := scanProvider(tx.QueryRowContext(ctx, "SELECT "+providerRecordColumns+
		" FROM public.compute_providers WHERE provider_id=$1", accepted.Allocation.ProviderID))
	if err != nil {
		return CreateWakeupCandidate{}, err
	}
	return CreateWakeupCandidate{Acceptance: accepted, Provider: provider, Intent: intent}, nil
}
