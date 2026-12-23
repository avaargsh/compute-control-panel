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
	return checkAcceptedDeleteProjection(ctx, tx, current, allocationID, true)
}

// Use the same projection predicate for a read-only candidate and the
// locked effect-time gate; a snapshot cannot replace the locked gate.
func checkAcceptedDeleteProjection(ctx context.Context, tx *sql.Tx, current operation.Operation, allocationID string, lock bool) error {
	var id string
	query := `SELECT a.allocation_id
		FROM public.compute_workloads w JOIN public.compute_allocations a
		ON a.tenant_id=w.tenant_id AND a.workload_id=w.workload_id AND a.allocation_id=w.latest_allocation_id
		WHERE w.tenant_id=$1 AND w.workload_id=$2 AND w.desired_generation=$3
		AND w.desired_state='DELETE_REQUESTED' AND w.observed_phase='RELEASING'
		AND a.allocation_id=$4 AND a.provider_id=$5 AND a.desired_generation=$6 AND a.phase='RELEASING'`
	if lock {
		query += " FOR SHARE OF w,a"
	}
	err := tx.QueryRowContext(ctx, query, current.TenantID, current.WorkloadID, int64(current.Generation),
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

// ListAcceptedDeleteWakeups returns a bounded, tenant-scoped keyset page of
// candidate event IDs, not dispatch authority. Broker delivery state is
// deliberately irrelevant: a PUBLISHED event may outlive a crashed consumer.
// PostgreSQL's clock decides which lease is expired. The caller must resolve
// and fence every candidate again before execution/recovery.
func (r *Repository) ListAcceptedDeleteWakeups(ctx context.Context, tenantID, afterEventID string, limit int) ([]string, error) {
	if !outboxLabel(tenantID) || (afterEventID != "" && !outboxLabel(afterEventID)) || limit < 1 || limit > 100 {
		return nil, operation.ErrInvalid
	}
	rows, err := r.db.QueryContext(ctx, `SELECT e.event_id
		FROM public.compute_operations o JOIN public.compute_outbox_events e
		ON e.tenant_id=o.tenant_id AND e.aggregate_id=o.compute_operation_id
		WHERE o.tenant_id=$1 AND ($2='' OR e.event_id>$2)
		AND e.producer=$3 AND e.aggregate_type='compute_operation'
		AND e.aggregate_version=1 AND e.event_type=$4 AND e.schema_version=1
		AND o.operation_kind='DELETE' AND o.desired_generation>1 AND o.allocation_id IS NULL
		AND o.compute_operation_id NOT LIKE 'pd-operation-%'
		AND (o.status IN ('PENDING','UNKNOWN') OR
			(o.status IN ('LEASED','IN_FLIGHT','RECONCILING') AND o.lease_expires_at<=clock_timestamp()))
		ORDER BY e.event_id LIMIT $5`, tenantID, afterEventID, producerName, operationPendingV1, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
