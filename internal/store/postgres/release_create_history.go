package postgres

import (
	"context"
	"database/sql"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// ReadHistoricalReleaseCreate obtains the historical CREATE and its Allocation
// identity from durable records. The caller must supply a snapshot from the
// authenticated, tenant-scoped binding store. This is read-only history, not
// current release authority; it cannot replace the same-transaction fence.
func (r *Repository) ReadHistoricalReleaseCreate(ctx context.Context, pin provider.KueuePreDeleteDRASnapshot) (operation.Operation, error) {
	if r == nil || r.db == nil || ctx == nil {
		return operation.Operation{}, operation.ErrInvalid
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return operation.Operation{}, err
	}
	defer tx.Rollback()
	o, err := readHistoricalReleaseCreateTx(ctx, tx, pin)
	if err != nil {
		return operation.Operation{}, err
	}
	if err := tx.Commit(); err != nil {
		return operation.Operation{}, err
	}
	return o, nil
}

func readHistoricalReleaseCreateTx(ctx context.Context, tx *sql.Tx, pin provider.KueuePreDeleteDRASnapshot) (operation.Operation, error) {
	var zero operation.Operation
	if pin.CreateGeneration == 0 || pin.Namespace != pin.Job.Namespace {
		return zero, operation.ErrInvalid
	}
	for _, v := range []string{pin.TenantID, pin.WorkloadID, pin.ProviderID, pin.CreateOperationID,
		pin.Namespace, pin.Job.Name, pin.Job.UID} {
		if v == "" || strings.TrimSpace(v) != v || strings.ContainsRune(v, 0) {
			return zero, operation.ErrInvalid
		}
	}
	o, err := scanOperation(tx.QueryRowContext(ctx,
		"SELECT "+operationColumns+" FROM public.compute_operations WHERE tenant_id=$1 AND compute_operation_id=$2",
		pin.TenantID, pin.CreateOperationID))
	if err != nil {
		return zero, err
	}
	if o.Kind != operation.Create || o.Status != operation.Succeeded ||
		o.TenantID != pin.TenantID || o.WorkloadID != pin.WorkloadID ||
		o.ProviderID != pin.ProviderID || o.Generation != pin.CreateGeneration ||
		o.AllocationID == "" || o.ProviderResourceID != pin.Namespace+"/"+pin.Job.Name ||
		o.ProviderResourceUID != pin.Job.UID {
		return zero, operation.ErrObservation
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM public.compute_allocations WHERE tenant_id=$1 AND workload_id=$2
		AND allocation_id=$3 AND provider_id=$4 AND desired_generation=$5
	)`, o.TenantID, o.WorkloadID, o.AllocationID, o.ProviderID, o.Generation).Scan(&exists); err != nil {
		return zero, err
	}
	if !exists {
		return zero, operation.ErrObservation
	}
	return o, nil
}
