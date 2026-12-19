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
	joined, err := readHistoricalReleaseOperationsTx(ctx, tx, pin)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	return joined, nil
}

// ReadFencedHistoricalReleaseOperations re-reads the durable history in the
// caller's READ COMMITTED transaction after acquiring the exact current
// Workload, Allocation, CREATE and DELETE locks. It never opens or commits
// another transaction. History signatures and source authorization remain
// separate requirements; this function does not authorize release.
func ReadFencedHistoricalReleaseOperations(ctx context.Context, tx *sql.Tx, pin provider.KueuePreDeleteDRASnapshot, fence ReleaseCommitFence) (HistoricalReleaseOperations, error) {
	var zero HistoricalReleaseOperations
	if ctx == nil || tx == nil || !validReleaseCommitFence(fence) ||
		pin.TenantID != fence.TenantID || pin.WorkloadID != fence.WorkloadID ||
		pin.ProviderID != fence.ProviderID || pin.CreateOperationID != fence.CreateOperationID ||
		pin.DeleteOperationID != fence.DeleteOperationID ||
		int64(pin.CreateGeneration) != fence.AllocationGeneration ||
		int64(pin.DeleteGeneration) != fence.DeleteGeneration ||
		pin.Namespace+"/"+pin.Job.Name != fence.TargetResourceID || pin.Job.UID != fence.TargetResourceUID {
		return zero, ErrReleaseCommitFence
	}
	var isolation string
	if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.current_setting('transaction_isolation')").Scan(&isolation); err != nil || isolation != "read committed" {
		return zero, ErrReleaseCommitFence
	}
	if err := ValidateReleaseCommitFence(ctx, tx, fence); err != nil {
		return zero, err
	}
	history, err := readHistoricalReleaseOperationsTx(ctx, tx, pin)
	if err != nil {
		return zero, err
	}
	if history.Create.AllocationID != fence.AllocationID ||
		int64(history.Create.Version) != fence.CreateOperationVersion ||
		int64(history.Delete.Version) != fence.DeleteOperationVersion {
		return zero, ErrReleaseCommitFence
	}
	return history, nil
}

func readHistoricalReleaseOperationsTx(ctx context.Context, tx *sql.Tx, pin provider.KueuePreDeleteDRASnapshot) (HistoricalReleaseOperations, error) {
	var zero HistoricalReleaseOperations
	if ctx == nil || tx == nil || pin.CreateOperationID == pin.DeleteOperationID ||
		pin.DeleteGeneration <= pin.CreateGeneration {
		return zero, operation.ErrInvalid
	}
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
	return HistoricalReleaseOperations{Create: create, Delete: remove, Absence: absence}, nil
}
