package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

const workloadDeleteRequestedV1 = "compute.workload.delete_requested.v1"

// ErrDeleteScopeChanged denies an intent if its authorized scope changed.
var ErrDeleteScopeChanged = errors.New("Workload delete authorization scope changed")

type WorkloadDeleteScope struct {
	ProjectID         string
	OwnerService      string
	OwnerResourceType string
	OwnerResourceID   string
}

// WorkloadDeleteTarget is a read-only candidate, not dispatch authority.
// Create is empty when the latest Allocation has no unique successful CREATE.
type WorkloadDeleteTarget struct {
	TenantID         string
	WorkloadID       string
	Scope            WorkloadDeleteScope
	SourceGeneration int64
	Create           operation.Operation
}

// GetWorkloadDeleteTarget resolves the tenant-scoped owner and historical
// CREATE from one snapshot. The acceptance transaction rechecks the scope,
// generation and UID.
func (r *Repository) GetWorkloadDeleteTarget(ctx context.Context, tenantID, workloadID string) (WorkloadDeleteTarget, error) {
	if strings.TrimSpace(tenantID) == "" || strings.TrimSpace(workloadID) == "" {
		return WorkloadDeleteTarget{}, operation.ErrInvalid
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return WorkloadDeleteTarget{}, err
	}
	defer tx.Rollback()
	var target WorkloadDeleteTarget
	var allocationID, providerID sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT w.tenant_id,w.workload_id,w.project_id,
		w.owner_service,w.owner_resource_type,w.owner_resource_id,
		COALESCE(a.desired_generation,w.desired_generation),a.allocation_id,a.provider_id
		FROM public.compute_workloads w
		LEFT JOIN public.compute_allocations a ON a.tenant_id=w.tenant_id AND a.workload_id=w.workload_id
			AND a.allocation_id=w.latest_allocation_id
		WHERE w.tenant_id=$1 AND w.workload_id=$2`, tenantID, workloadID).
		Scan(&target.TenantID, &target.WorkloadID, &target.Scope.ProjectID, &target.Scope.OwnerService,
			&target.Scope.OwnerResourceType, &target.Scope.OwnerResourceID, &target.SourceGeneration,
			&allocationID, &providerID)
	if err != nil {
		return WorkloadDeleteTarget{}, err
	}
	if allocationID.Valid && providerID.Valid {
		rows, err := tx.QueryContext(ctx, "SELECT "+operationColumns+
			" FROM public.compute_operations WHERE tenant_id=$1 AND workload_id=$2 AND allocation_id=$3"+
			" AND provider_id=$4 AND desired_generation=$5 AND operation_kind='CREATE' AND status='SUCCEEDED' LIMIT 2",
			tenantID, workloadID, allocationID.String, providerID.String, target.SourceGeneration)
		if err != nil {
			return WorkloadDeleteTarget{}, err
		}
		var count int
		for rows.Next() {
			create, err := scanOperation(rows)
			if err != nil {
				rows.Close()
				return WorkloadDeleteTarget{}, err
			}
			count++
			target.Create = create
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return WorkloadDeleteTarget{}, err
		}
		if err := rows.Close(); err != nil {
			return WorkloadDeleteTarget{}, err
		}
		if count != 1 {
			target.Create = operation.Operation{}
		}
	}
	if err := tx.Commit(); err != nil {
		return WorkloadDeleteTarget{}, err
	}
	return target, nil
}

// AcceptWorkloadDeleteParams is an internal, authorized intent, not an HTTP
// request body. The exact target and provider must match the durable CREATE.
type AcceptWorkloadDeleteParams struct {
	RequestKey        string // transient ingress key, never stored; pins protected DELETE correlation
	Caller            AcceptedCaller
	Scope             WorkloadDeleteScope
	Operation         operation.Operation
	CreateOperationID string
	WorkloadEventID   string
	OperationEventID  string
	CorrelationID     string
}

// DeleteAcceptanceLookup identifies a previously submitted DELETE intent.
// It has no event IDs and cannot create an acceptance or grant dispatch.
// Operation is the original PENDING proposal; its generated ID may differ
// on an exact idempotent retry.
type DeleteAcceptanceLookup struct {
	Scope             WorkloadDeleteScope
	Operation         operation.Operation
	CreateOperationID string
}

func validateDeleteIntent(q DeleteAcceptanceLookup) error {
	o := q.Operation
	if o.Validate() != nil || !validOperationCounters(o) || o.Kind != operation.Delete ||
		o.Status != operation.Pending || o.Version != 1 || o.FenceToken != 0 ||
		o.Generation <= 1 || o.AllocationID != "" || q.CreateOperationID == o.ID ||
		strings.HasPrefix(o.ID, "pd-operation-") || strings.HasPrefix(q.CreateOperationID, "pd-operation-") {
		return operation.ErrInvalid
	}
	for _, v := range []string{o.ID, o.TenantID, o.WorkloadID, o.ProviderID, o.IdempotencyKey,
		o.TargetResourceID, o.TargetResourceUID, q.CreateOperationID,
		q.Scope.ProjectID, q.Scope.OwnerService, q.Scope.OwnerResourceType, q.Scope.OwnerResourceID} {
		if v == "" || strings.TrimSpace(v) != v || strings.ContainsRune(v, 0) {
			return operation.ErrInvalid
		}
	}
	return nil
}

func validateAcceptWorkloadDelete(p AcceptWorkloadDeleteParams) error {
	if err := p.Caller.validate(); err != nil {
		return err
	}
	if p.Caller != (AcceptedCaller{}) {
		if strings.TrimSpace(p.RequestKey) == "" || strings.TrimSpace(p.RequestKey) != p.RequestKey || strings.ContainsRune(p.RequestKey, 0) ||
			p.Operation.IdempotencyKey != DeleteOperationIdempotencyKey(p.Operation.TenantID, p.RequestKey) {
			return operation.ErrInvalid
		}
	}
	if err := validateDeleteIntent(DeleteAcceptanceLookup{
		Scope: p.Scope, Operation: p.Operation, CreateOperationID: p.CreateOperationID,
	}); err != nil {
		return err
	}
	if p.WorkloadEventID == p.OperationEventID {
		return operation.ErrInvalid
	}
	for _, v := range []string{p.WorkloadEventID, p.OperationEventID, p.CorrelationID} {
		if v == "" || strings.TrimSpace(v) != v || strings.ContainsRune(v, 0) {
			return operation.ErrInvalid
		}
	}
	return nil
}

// GetDeleteAcceptanceByIdempotency reads an exact historical acceptance in a
// read-only snapshot. A missing record is not permission to retry an effect.
// Authorization must be established separately by the caller. No workload,
// allocation, operation, outbox or provider state can be changed here.
func (r *Repository) GetDeleteAcceptanceByIdempotency(ctx context.Context, q DeleteAcceptanceLookup) (operation.Operation, bool, error) {
	if err := validateDeleteIntent(q); err != nil {
		return operation.Operation{}, false, err
	}
	o := q.Operation
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return operation.Operation{}, false, err
	}
	defer tx.Rollback()

	existing, err := scanOperation(tx.QueryRowContext(ctx,
		"SELECT "+operationColumns+" FROM public.compute_operations WHERE tenant_id=$1 AND idempotency_key=$2",
		o.TenantID, o.IdempotencyKey))
	if errors.Is(err, sql.ErrNoRows) {
		return operation.Operation{}, false, nil
	}
	if err != nil {
		return operation.Operation{}, false, err
	}
	if !sameOperationIntent(existing, o) {
		return operation.Operation{}, false, ErrIdempotencyConflict
	}
	var scope WorkloadDeleteScope
	err = tx.QueryRowContext(ctx, `SELECT project_id,owner_service,owner_resource_type,owner_resource_id
		FROM public.compute_workloads WHERE tenant_id=$1 AND workload_id=$2`,
		o.TenantID, o.WorkloadID).Scan(&scope.ProjectID, &scope.OwnerService, &scope.OwnerResourceType, &scope.OwnerResourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return operation.Operation{}, false, ErrAcceptanceIncomplete
	}
	if err != nil {
		return operation.Operation{}, false, err
	}
	if scope != q.Scope {
		return operation.Operation{}, false, ErrDeleteScopeChanged
	}
	if err := verifyDeleteAcceptanceReplay(ctx, tx, existing, q.CreateOperationID); err != nil {
		return operation.Operation{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return operation.Operation{}, false, err
	}
	return existing, true, nil
}

// AcceptWorkloadDelete is the atomic ordinary Workload teardown boundary.
// It advances desired generation, preserves the historical Allocation at
// its CREATE generation, marks both projections RELEASING, and records the
// exact-UID pending DELETE and its two outbox events. It neither calls a
// provider nor certifies absence or release. An unresolved CREATE, competing
// current-generation operation, or ordinary DELETE of a PD staging intent
// is outside this boundary. Draining providers are intentionally eligible
// for teardown; no new capacity is allocated.
func (r *Repository) AcceptWorkloadDelete(ctx context.Context, p AcceptWorkloadDeleteParams) (operation.Operation, bool, error) {
	if err := validateAcceptWorkloadDelete(p); err != nil {
		return operation.Operation{}, false, err
	}
	o := p.Operation
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return operation.Operation{}, false, err
	}
	defer tx.Rollback()

	// Serialize generation changes and exact retries on the tenant Workload.
	// Read the idempotency record *after* the lock so a competing acceptance
	// cannot leave a retry looking stale merely because it advanced generation.
	var generation, version int64
	var desiredState, phase string
	var allocationID sql.NullString
	var scope WorkloadDeleteScope
	err = tx.QueryRowContext(ctx, `SELECT desired_generation,version,desired_state,observed_phase,latest_allocation_id,
		project_id,owner_service,owner_resource_type,owner_resource_id
		FROM public.compute_workloads WHERE tenant_id=$1 AND workload_id=$2 FOR UPDATE`,
		o.TenantID, o.WorkloadID).Scan(&generation, &version, &desiredState, &phase, &allocationID,
		&scope.ProjectID, &scope.OwnerService, &scope.OwnerResourceType, &scope.OwnerResourceID)
	if err != nil {
		return operation.Operation{}, false, err
	}
	if scope != p.Scope {
		return operation.Operation{}, false, ErrDeleteScopeChanged
	}
	existing, err := scanOperation(tx.QueryRowContext(ctx,
		"SELECT "+operationColumns+" FROM public.compute_operations WHERE tenant_id=$1 AND idempotency_key=$2",
		o.TenantID, o.IdempotencyKey))
	if err == nil {
		if !sameOperationIntent(existing, o) {
			return operation.Operation{}, false, ErrIdempotencyConflict
		}
		if err := verifyDeleteAcceptanceReplay(ctx, tx, existing, p.CreateOperationID); err != nil {
			return operation.Operation{}, false, err
		}
		if err := tx.Commit(); err != nil {
			return operation.Operation{}, false, err
		}
		return existing, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return operation.Operation{}, false, err
	}
	if desiredState != "ACTIVE" || (phase != "ACCEPTED" && phase != "PROVISIONING" && phase != "ALLOCATED") ||
		generation <= 0 || generation == math.MaxInt64 || version == math.MaxInt64 ||
		o.Generation != uint64(generation+1) || !allocationID.Valid {
		return operation.Operation{}, false, operation.ErrStale
	}

	a, err := scanAllocation(tx.QueryRowContext(ctx, "SELECT "+allocationColumns+
		" FROM public.compute_allocations WHERE tenant_id=$1 AND workload_id=$2 AND allocation_id=$3 FOR UPDATE",
		o.TenantID, o.WorkloadID, allocationID.String))
	if err != nil {
		return operation.Operation{}, false, err
	}
	if a.DesiredGeneration != generation || a.ProviderID != o.ProviderID ||
		(a.Phase != "PENDING" && a.Phase != "BOUND") || a.Version == math.MaxInt64 {
		return operation.Operation{}, false, operation.ErrObservation
	}
	// Lock only a completed CREATE. A pending or ambiguous operation must
	// reconcile first. Existing CREATE status and exact target identity,
	// not caller assertions or a name match, establish the source.
	create, err := scanOperation(tx.QueryRowContext(ctx,
		"SELECT "+operationColumns+" FROM public.compute_operations WHERE tenant_id=$1 AND compute_operation_id=$2"+
			" AND workload_id=$3 AND status='SUCCEEDED' AND operation_kind='CREATE' FOR SHARE",
		o.TenantID, p.CreateOperationID, o.WorkloadID))
	if errors.Is(err, sql.ErrNoRows) {
		return operation.Operation{}, false, operation.ErrObservation
	}
	if err != nil {
		return operation.Operation{}, false, err
	}
	if create.AllocationID != a.AllocationID || create.ProviderID != o.ProviderID ||
		create.Generation != uint64(generation) || create.ProviderResourceID != o.TargetResourceID ||
		create.ProviderResourceUID != o.TargetResourceUID {
		return operation.Operation{}, false, operation.ErrObservation
	}
	if p.Caller != (AcceptedCaller{}) {
		requestDigest, requestErr := scopedDeleteRequestDigest(scope, o)
		digest, err := DeleteOperationIntentDigest(p.Caller.RequestDigest, create)
		if requestErr != nil || requestDigest != p.Caller.RequestDigest || err != nil || digest != o.RequestDigest {
			return operation.Operation{}, false, operation.ErrInvalid
		}
	}
	// The source must come from the normal composite acceptance path, not
	// the non-dispatchable low-level CreateOperation primitive.
	var acceptedSource bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM public.compute_outbox_events c
		JOIN public.compute_outbox_events w ON w.event_id=c.causation_id
			AND w.tenant_id=c.tenant_id AND w.producer=c.producer AND w.correlation_id=c.correlation_id
		WHERE c.tenant_id=$1 AND c.producer=$2 AND c.aggregate_type='compute_operation'
			AND c.aggregate_id=$3 AND c.aggregate_version=1 AND c.event_type=$4
			AND c.payload->>'allocation_id'=$5 AND c.payload->>'workload_id'=$6
			AND c.payload->>'operation_id'=$3 AND c.payload->>'provider_id'=$7
			AND c.payload->>'operation_kind'='CREATE' AND c.payload->>'request_digest'=$8
			AND c.payload->>'desired_generation'=$9
			AND w.aggregate_type='compute_workload' AND w.aggregate_id=$6 AND w.event_type=$10
			AND w.payload->>'allocation_id'=$5 AND w.payload->>'operation_id'=$3
			AND w.payload->>'workload_id'=$6 AND w.payload->>'desired_generation'=$9)`,
		o.TenantID, producerName, create.ID, operationPendingV1, a.AllocationID, o.WorkloadID,
		o.ProviderID, create.RequestDigest, fmt.Sprint(create.Generation), workloadAcceptedV1).Scan(&acceptedSource); err != nil {
		return operation.Operation{}, false, err
	}
	if !acceptedSource {
		return operation.Operation{}, false, ErrAcceptanceIncomplete
	}
	var competing bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM public.compute_operations
		WHERE tenant_id=$1 AND workload_id=$2 AND desired_generation=$3 AND compute_operation_id<>$4)`,
		o.TenantID, o.WorkloadID, generation, create.ID).Scan(&competing); err != nil {
		return operation.Operation{}, false, err
	}
	if competing {
		return operation.Operation{}, false, operation.ErrObservation
	}

	// The cross-generation Allocation FK must remain NULL on DELETE. The
	// original Allocation and CREATE are correlated in immutable event payloads.
	const insert = `INSERT INTO public.compute_operations (
		compute_operation_id,tenant_id,workload_id,provider_id,operation_kind,
		desired_generation,provider_request_digest,idempotency_key,version,fence_token,
		status,target_resource_id,target_resource_uid,accepted_caller_subject,accepted_request_digest)
		VALUES($1,$2,$3,$4,'DELETE',$5,$6,$7,1,0,'PENDING',$8,$9,$10,$11)
		ON CONFLICT(tenant_id,idempotency_key) DO NOTHING RETURNING ` + operationColumns
	got, err := scanOperation(tx.QueryRowContext(ctx, insert, o.ID, o.TenantID, o.WorkloadID,
		o.ProviderID, int64(o.Generation), o.RequestDigest, o.IdempotencyKey, o.TargetResourceID, o.TargetResourceUID,
		nullableString(p.Caller.Subject), nullableString(p.Caller.RequestDigest)))
	if errors.Is(err, sql.ErrNoRows) {
		// Another Workload used this tenant's key concurrently. Same-Workload
		// retries were serialized above; this transaction must not advance it.
		return operation.Operation{}, false, ErrIdempotencyConflict
	}
	if err != nil {
		return operation.Operation{}, false, err
	}
	update, err := tx.ExecContext(ctx, `UPDATE public.compute_workloads SET desired_generation=$3,
		desired_state='DELETE_REQUESTED',observed_phase='RELEASING',version=version+1,updated_at=clock_timestamp()
		WHERE tenant_id=$1 AND workload_id=$2 AND version=$4 AND desired_generation=$5`,
		o.TenantID, o.WorkloadID, got.Generation, version, generation)
	if err != nil {
		return operation.Operation{}, false, err
	}
	if n, err := update.RowsAffected(); err != nil || n != 1 {
		return operation.Operation{}, false, operation.ErrStale
	}
	update, err = tx.ExecContext(ctx, `UPDATE public.compute_allocations SET phase='RELEASING',
		version=version+1,updated_at=clock_timestamp() WHERE tenant_id=$1 AND allocation_id=$2 AND version=$3`,
		o.TenantID, a.AllocationID, a.Version)
	if err != nil {
		return operation.Operation{}, false, err
	}
	if n, err := update.RowsAffected(); err != nil || n != 1 {
		return operation.Operation{}, false, operation.ErrStale
	}
	var eventSequence int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(aggregate_version),0)+1
		FROM public.compute_outbox_events WHERE producer=$1 AND tenant_id=$2
		AND aggregate_type='compute_workload' AND aggregate_id=$3`,
		producerName, o.TenantID, o.WorkloadID).Scan(&eventSequence); err != nil {
		return operation.Operation{}, false, err
	}
	payload, err := deleteAcceptancePayload(got, create.ID, a.AllocationID)
	if err != nil {
		return operation.Operation{}, false, err
	}
	const outbox = `INSERT INTO public.compute_outbox_events(event_id,producer,event_type,schema_version,
		tenant_id,aggregate_type,aggregate_id,aggregate_version,occurred_at,correlation_id,causation_id,payload)
		VALUES($1,$2,$3,1,$4,$5,$6,$7,clock_timestamp(),$8,$9,$10::jsonb)`
	if _, err := tx.ExecContext(ctx, outbox, p.WorkloadEventID, producerName, workloadDeleteRequestedV1,
		o.TenantID, "compute_workload", o.WorkloadID, eventSequence, p.CorrelationID, nil, payload); err != nil {
		return operation.Operation{}, false, fmt.Errorf("insert delete Workload outbox: %w", err)
	}
	if _, err := tx.ExecContext(ctx, outbox, p.OperationEventID, producerName, operationPendingV1,
		o.TenantID, "compute_operation", got.ID, 1, p.CorrelationID, p.WorkloadEventID, payload); err != nil {
		return operation.Operation{}, false, fmt.Errorf("insert delete Operation outbox: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return operation.Operation{}, false, err
	}
	return got, true, nil
}

func deleteAcceptancePayload(o operation.Operation, createID, allocationID string) ([]byte, error) {
	return json.Marshal(map[string]any{
		"operation_id": o.ID, "workload_id": o.WorkloadID,
		"allocation_id": o.AllocationID, "historical_allocation_id": allocationID,
		"provider_id": o.ProviderID, "desired_generation": o.Generation,
		"operation_kind": o.Kind, "request_digest": o.RequestDigest,
		"create_operation_id": createID, "target_resource_id": o.TargetResourceID,
		"target_resource_uid": o.TargetResourceUID,
	})
}

// A low-level recorded operation is not an accepted delete. Replays must
// still have the exact causal outbox pair, without re-evaluating current
// workload or allocation phase after subsequent recovery or release.
func verifyDeleteAcceptanceReplay(ctx context.Context, tx *sql.Tx, o operation.Operation, createID string) error {
	var storedCreateID, allocationID string
	var operationPayload []byte
	var matchingPayloads bool
	err := tx.QueryRowContext(ctx, `SELECT d.payload->>'create_operation_id',
		d.payload->>'historical_allocation_id',d.payload,d.payload=w.payload
		FROM public.compute_outbox_events d
		JOIN public.compute_outbox_events w ON w.event_id=d.causation_id
			AND w.tenant_id=d.tenant_id AND w.producer=d.producer AND w.correlation_id=d.correlation_id
		WHERE d.producer=$1 AND d.tenant_id=$2 AND d.aggregate_type='compute_operation'
			AND d.aggregate_id=$3 AND d.aggregate_version=1 AND d.event_type=$4 AND d.schema_version=1
			AND w.aggregate_type='compute_workload' AND w.aggregate_id=$5 AND w.event_type=$6 AND w.schema_version=1 AND w.causation_id IS NULL`,
		producerName, o.TenantID, o.ID, operationPendingV1, o.WorkloadID, workloadDeleteRequestedV1).
		Scan(&storedCreateID, &allocationID, &operationPayload, &matchingPayloads)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAcceptanceIncomplete
	}
	if err != nil {
		return err
	}
	if storedCreateID != createID {
		return ErrIdempotencyConflict
	}
	if allocationID == "" || !matchingPayloads {
		return ErrAcceptanceIncomplete
	}
	// Check the historical linkage independently of both event payloads:
	// matching but corrupted events cannot manufacture an Allocation ID.
	create, err := scanOperation(tx.QueryRowContext(ctx,
		"SELECT "+operationColumns+" FROM public.compute_operations WHERE tenant_id=$1 AND compute_operation_id=$2",
		o.TenantID, createID))
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAcceptanceIncomplete
	}
	if err != nil {
		return err
	}
	if create.Kind != operation.Create || create.Status != operation.Succeeded ||
		create.WorkloadID != o.WorkloadID || create.ProviderID != o.ProviderID ||
		create.Generation != o.Generation-1 || create.AllocationID != allocationID ||
		create.ProviderResourceID != o.TargetResourceID || create.ProviderResourceUID != o.TargetResourceUID {
		return ErrAcceptanceIncomplete
	}
	payload, err := deleteAcceptancePayload(o, createID, allocationID)
	if err != nil {
		return err
	}
	var exact bool
	if err := tx.QueryRowContext(ctx, `SELECT $1::jsonb=$2::jsonb`,
		payload, operationPayload).Scan(&exact); err != nil {
		return err
	}
	if !exact {
		return ErrAcceptanceIncomplete
	}
	return nil
}
