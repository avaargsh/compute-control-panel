package postgres

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

// GetAcceptedDeleteEvent resolves only a committed, ordinary Workload DELETE
// acceptance event. A broker message is a wake-up hint, not target authority;
// no caller-supplied payload or Operation ID is used. Historical events remain
// resolvable after reconciliation, without implying another dispatch.
func (r *Repository) GetAcceptedDeleteEvent(ctx context.Context, tenantID, eventID string) (operation.Operation, error) {
	if !outboxLabel(tenantID) || !outboxLabel(eventID) {
		return operation.Operation{}, operation.ErrInvalid
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return operation.Operation{}, err
	}
	defer tx.Rollback()
	o, _, err := readAcceptedDeleteEvent(ctx, tx, tenantID, eventID)
	if err != nil {
		return operation.Operation{}, err
	}
	if err := tx.Commit(); err != nil {
		return operation.Operation{}, err
	}
	return o, nil
}

func readAcceptedDeleteEvent(ctx context.Context, tx *sql.Tx, tenantID, eventID string) (operation.Operation, string, error) {
	var operationID string
	var createID, allocationID sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT aggregate_id,payload->>'create_operation_id',payload->>'historical_allocation_id'
		FROM public.compute_outbox_events WHERE tenant_id=$1 AND event_id=$2 AND producer=$3
		AND aggregate_type='compute_operation' AND aggregate_version=1 AND event_type=$4 AND schema_version=1`,
		tenantID, eventID, producerName, operationPendingV1).Scan(&operationID, &createID, &allocationID)
	if err != nil {
		return operation.Operation{}, "", err
	}
	if !createID.Valid || createID.String == "" || !allocationID.Valid || allocationID.String == "" ||
		strings.HasPrefix(operationID, "pd-operation-") || strings.HasPrefix(createID.String, "pd-operation-") {
		return operation.Operation{}, "", ErrAcceptanceIncomplete
	}
	o, err := scanOperation(tx.QueryRowContext(ctx, "SELECT "+operationColumns+
		" FROM public.compute_operations WHERE tenant_id=$1 AND compute_operation_id=$2", tenantID, operationID))
	if err != nil {
		return operation.Operation{}, "", err
	}
	if o.Kind != operation.Delete || o.Generation <= 1 || o.AllocationID != "" {
		return operation.Operation{}, "", ErrAcceptanceIncomplete
	}
	if err := verifyDeleteAcceptanceReplay(ctx, tx, o, createID.String); err != nil {
		return operation.Operation{}, "", err
	}
	return o, allocationID.String, nil
}

// Verify the exact historical acceptance and current RELEASING projection
// under the operation CAS and Workload generation lock. A missing or changed
// causal event, allocation, or generation must fail before external Apply.
func verifyAcceptedDeleteDispatch(ctx context.Context, tx *sql.Tx, current operation.Operation, eventID string) error {
	o, allocationID, err := readAcceptedDeleteEvent(ctx, tx, current.TenantID, eventID)
	if err != nil {
		return err
	}
	if o.ID != current.ID || o.Version != current.Version || !sameOperationIntent(o, current) {
		return ErrAcceptanceIncomplete
	}
	var id string
	err = tx.QueryRowContext(ctx, `SELECT a.allocation_id
		FROM public.compute_workloads w JOIN public.compute_allocations a
		ON a.tenant_id=w.tenant_id AND a.workload_id=w.workload_id AND a.allocation_id=w.latest_allocation_id
		WHERE w.tenant_id=$1 AND w.workload_id=$2 AND w.desired_generation=$3
		AND w.desired_state='DELETE_REQUESTED' AND w.observed_phase='RELEASING'
		AND a.allocation_id=$4 AND a.provider_id=$5 AND a.desired_generation=$6 AND a.phase='RELEASING'
		FOR SHARE OF w,a`, current.TenantID, current.WorkloadID, int64(current.Generation),
		allocationID, current.ProviderID, int64(current.Generation-1)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return operation.ErrStale
	}
	return err
}

// ClaimAcceptedDelete and StartAcceptedDelete revalidate the exact event at
// both lease boundaries. Only a current PENDING intent can claim a lease;
// an expired or ambiguous effect must go through inspect-first recovery.
func (r *Repository) ClaimAcceptedDelete(ctx context.Context, tenantID, operationID, eventID string, version uint64, owner string, ttl time.Duration) (operation.Operation, error) {
	if !outboxLabel(eventID) || !outboxLabel(owner) || !operation.ValidLeaseTTL(ttl) {
		return operation.Operation{}, operation.ErrInvalid
	}
	return r.mutateOperationWithDeleteEvent(ctx, tenantID, operationID, version, eventID, func(o operation.Operation, now time.Time) (operation.Operation, error) {
		return o.Claim(version, owner, now, ttl)
	})
}

func (r *Repository) StartAcceptedDelete(ctx context.Context, tenantID, operationID, eventID string, version uint64, owner string, fence uint64) (operation.Operation, error) {
	if !outboxLabel(eventID) || !outboxLabel(owner) {
		return operation.Operation{}, operation.ErrInvalid
	}
	return r.mutateOperationWithDeleteEvent(ctx, tenantID, operationID, version, eventID, func(o operation.Operation, now time.Time) (operation.Operation, error) {
		return o.Start(version, owner, fence, now)
	})
}
