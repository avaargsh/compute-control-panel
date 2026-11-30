package postgres

import (
	"context"
	"database/sql"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// HistoricalReleaseOperations contains read-only, durable operation evidence.
// It does not authenticate collectors or authorize a release state transition.
type HistoricalReleaseOperations struct {
	Create  operation.Operation
	Delete  operation.Operation
	Absence InspectionEvidence
}

// ReadHistoricalReleaseOperations reads both operations, Allocation identity
// and reconciled absence in one repeatable-read PostgreSQL snapshot. The pin
// must originate from the independently authenticated binding store. A later
// release writer still needs its own locked, current-state transaction fence.
func (r *Repository) ReadHistoricalReleaseOperations(ctx context.Context, pin provider.KueuePreDeleteDRASnapshot) (HistoricalReleaseOperations, error) {
	var zero HistoricalReleaseOperations
	if r == nil || r.db == nil || ctx == nil || pin.CreateOperationID == pin.DeleteOperationID ||
		pin.DeleteGeneration <= pin.CreateGeneration {
		return zero, operation.ErrInvalid
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	create, err := readHistoricalReleaseCreateTx(ctx, tx, pin)
	if err != nil {
		return zero, err
	}
	remove, absence, err := readDurableDeleteAbsenceTx(ctx, tx, pin.TenantID, pin.DeleteOperationID)
	if err != nil {
		return zero, err
	}
	if remove.TenantID != create.TenantID || remove.WorkloadID != create.WorkloadID ||
		remove.ProviderID != create.ProviderID || remove.Generation != pin.DeleteGeneration ||
		remove.AllocationID != "" || remove.TargetResourceID != create.ProviderResourceID ||
		remove.TargetResourceUID != create.ProviderResourceUID {
		return zero, operation.ErrObservation
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	return HistoricalReleaseOperations{Create: create, Delete: remove, Absence: absence}, nil
}
