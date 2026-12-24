package postgres

import (
	"context"
	"database/sql"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

// GetAcceptedPDCleanupEvent resolves a committed wakeup, using the immutable
// original CREATE pin and exact acceptance event. Historical inspection remains
// possible after revocation is restored or generation advances. This read does
// NOT authorize Apply; the Claim/Start/WithCurrent methods still lock and
// revalidate the current source. No caller-provided payload or UID is trusted.
func (r *Repository) GetAcceptedPDCleanupEvent(ctx context.Context, owner PDIntentOwner, eventID string) (PDCleanupLease, error) {
	intentID, ok := strings.CutPrefix(eventID, "pd-cleanup-event-")
	if r == nil || r.db == nil || !validPDIntentOwner(owner) || !ok || !validPDIntentDigest(intentID) {
		return PDCleanupLease{}, operation.ErrInvalid
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return PDCleanupLease{}, err
	}
	defer tx.Rollback()
	s, err := readPDCleanupSource(ctx, tx, owner, intentID, false)
	if err != nil {
		return PDCleanupLease{}, err
	}
	s, err = readAcceptedPDCleanup(ctx, tx, s, false)
	if err != nil {
		return PDCleanupLease{}, err
	}
	if err := tx.Commit(); err != nil {
		return PDCleanupLease{}, err
	}
	return s, nil
}

// ListAcceptedPDCleanupWakeups is a bounded keyset scan for one trusted owner,
// provider, pool and exact namespaced JobSet name. Delivery state is irrelevant; a published event may have
// lost its consumer. Active leases and terminal operations are excluded. Each
// candidate must be resolved and fenced again before any side effect.
func (r *Repository) ListAcceptedPDCleanupWakeups(ctx context.Context, owner PDIntentOwner, providerID, poolID, targetResourceID, afterEventID string, limit int) ([]string, error) {
	if r == nil || r.db == nil || !validPDIntentOwner(owner) || !outboxLabel(providerID) || !outboxLabel(poolID) || !outboxLabel(targetResourceID) ||
		(afterEventID != "" && !outboxLabel(afterEventID)) || limit < 1 || limit > 100 {
		return nil, operation.ErrInvalid
	}
	rows, err := r.db.QueryContext(ctx, `SELECT e.event_id
		FROM public.compute_pd_intents i
		JOIN public.compute_pd_promotions p ON p.intent_id=i.intent_id AND p.tenant_id=i.tenant_id
		JOIN public.compute_operations o ON o.compute_operation_id='pd-operation-cleanup-'||i.intent_id
			AND o.tenant_id=i.tenant_id AND o.allocation_id=p.allocation_id
			AND o.workload_id=i.workload_id AND o.provider_id=p.provider_id AND o.desired_generation=i.target_generation
		JOIN public.compute_outbox_events e ON e.event_id='pd-cleanup-event-'||i.intent_id
			AND e.tenant_id=o.tenant_id AND e.aggregate_id=o.compute_operation_id
			AND e.causation_id=p.operation_event_id
		WHERE i.tenant_id=$1 AND i.project_id=$2 AND i.owner_service=$3
			AND i.owner_resource_type=$4 AND i.owner_resource_id=$5
			AND p.provider_id=$6 AND p.pool_id=$7 AND o.target_resource_id=$8 AND ($9='' OR e.event_id>$9)
			AND e.producer=$10 AND e.event_type=$11 AND e.aggregate_type='compute_operation'
			AND e.aggregate_version=1 AND e.schema_version=1 AND o.operation_kind='DELETE'
			AND (o.status IN ('PENDING','UNKNOWN') OR
				(o.status IN ('LEASED','IN_FLIGHT','RECONCILING') AND o.lease_expires_at<=clock_timestamp()))
		ORDER BY e.event_id LIMIT $12`, owner.TenantID, owner.ProjectID, owner.Service,
		owner.ResourceType, owner.ResourceID, providerID, poolID, targetResourceID, afterEventID, producerName, pdCleanupRequestedV1, limit)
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
