package postgres

import (
	"context"

	"github.com/avaargsh/compute-control-panel/internal/identity"
	"github.com/avaargsh/compute-control-panel/internal/operation"
)

// NativeBatchWakeup is a bounded read-only hint. The dispatcher independently
// verifies the accepted event, scope, grant and journal version before effects.
type NativeBatchWakeup struct {
	EventID string
	Kind    operation.Kind
	Status  operation.Status
}

// ListNativeBatchWakeups walks the exact native operator/class only, including
// unpublished and published committed acceptance events. UNKNOWN and expired
// leases are inspect-only candidates, never another CREATE/DELETE attempt.
func (r *Repository) ListNativeBatchWakeups(ctx context.Context, g identity.NativeBatchGrant, after string, limit int) ([]NativeBatchWakeup, error) {
	if g.Validate() != nil || (after != "" && !outboxLabel(after)) || limit < 1 || limit > 100 {
		return nil, operation.ErrInvalid
	}
	rows, err := r.db.QueryContext(ctx, `SELECT e.event_id,o.operation_kind,o.status
		FROM public.compute_outbox_events e JOIN public.compute_operations o
		ON e.tenant_id=o.tenant_id AND e.aggregate_id=o.compute_operation_id
		JOIN public.compute_workloads w ON w.tenant_id=o.tenant_id AND w.workload_id=o.workload_id
		JOIN public.compute_allocations a ON a.tenant_id=w.tenant_id AND a.workload_id=w.workload_id AND a.allocation_id=w.latest_allocation_id
		WHERE e.tenant_id=$1 AND w.project_id=$2 AND o.accepted_caller_subject=$3
		AND o.provider_id=$4 AND a.provider_id=$4 AND a.pool_id=$5
		AND w.owner_service=$6 AND w.owner_resource_type=$7
		AND e.producer=$8 AND e.aggregate_type='compute_operation' AND e.aggregate_version=1
		AND e.event_type=$9 AND e.schema_version=1 AND e.event_id>$10
		AND o.operation_kind IN ('CREATE','DELETE')
		AND (o.status IN ('PENDING','UNKNOWN') OR
		     (o.status IN ('LEASED','IN_FLIGHT','RECONCILING') AND o.lease_expires_at<=clock_timestamp()))
		ORDER BY e.event_id LIMIT $11`, g.TenantID, g.ProjectID, g.Subject, g.ProviderID, g.PoolID, identity.NativeBatchService, identity.NativeBatchResourceType, producerName, operationPendingV1, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]NativeBatchWakeup, 0, limit)
	for rows.Next() {
		var w NativeBatchWakeup
		if err := rows.Scan(&w.EventID, &w.Kind, &w.Status); err != nil {
			return nil, err
		}
		result = append(result, w)
	}
	return result, rows.Err()
}
