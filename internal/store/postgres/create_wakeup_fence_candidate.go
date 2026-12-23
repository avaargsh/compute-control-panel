package postgres

import (
	"context"
	"database/sql"
	"errors"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

// lockAcceptedCreateWakeup is an internal prerequisite, not a claim/start
// API. It cannot authorize dispatch: the caller must independently establish
// current policy, Guard authority and Provider eligibility before any
// committed lease transition or external effect. Only a rollback-only test
// calls this candidate today. The caller owns the READ COMMITTED transaction.
func (r *Repository) lockAcceptedCreateWakeup(ctx context.Context, tx *sql.Tx, expected CreateWakeupCandidate) (CreateWakeupCandidate, error) {
	e := expected.Acceptance
	op := e.Operation
	if tx == nil || !outboxLabel(op.TenantID) || !outboxLabel(op.ID) ||
		!outboxLabel(op.WorkloadID) || !outboxLabel(op.AllocationID) ||
		!outboxLabel(op.ProviderID) || !outboxLabel(e.OperationEventID) ||
		!outboxLabel(e.WorkloadEventID) || e.OperationEventID == e.WorkloadEventID ||
		op.Kind != operation.Create || op.Generation != 1 ||
		(op.Status != operation.Pending && op.Status != operation.Leased) ||
		op.Version == 0 || !validOperationCounters(op) {
		return CreateWakeupCandidate{}, operation.ErrInvalid
	}

	// The journal/reconciliation path locks the operation first. Do not hold
	// Workload or provider locks while waiting for a stale operation.
	current, err := scanOperation(tx.QueryRowContext(ctx,
		"SELECT "+operationColumns+" FROM public.compute_operations WHERE tenant_id=$1 AND compute_operation_id=$2 FOR UPDATE",
		op.TenantID, op.ID))
	if err != nil {
		return CreateWakeupCandidate{}, err
	}
	if !sameOperationIntent(current, op) || current.Version != op.Version ||
		current.FenceToken != op.FenceToken || current.Status != op.Status ||
		current.LeaseOwner != op.LeaseOwner || !current.LeaseExpiresAt.Equal(op.LeaseExpiresAt) {
		return CreateWakeupCandidate{}, operation.ErrStale
	}
	// Use exact durable IDs from the locked operation. Workload then
	// Allocation follows the existing projection order. The provider row
	// must remain stable through the transaction, including a concurrent
	// drain. These locks are only held while checking/committing journal
	// state; never hold them across provider/network calls.
	for _, row := range []struct {
		query string
		args  []any
	}{
		{"SELECT workload_id FROM public.compute_workloads WHERE tenant_id=$1 AND workload_id=$2 FOR SHARE", []any{current.TenantID, current.WorkloadID}},
		{"SELECT allocation_id FROM public.compute_allocations WHERE tenant_id=$1 AND workload_id=$2 AND allocation_id=$3 FOR SHARE", []any{current.TenantID, current.WorkloadID, current.AllocationID}},
		{"SELECT provider_id FROM public.compute_providers WHERE provider_id=$1 FOR SHARE", []any{current.ProviderID}},
	} {
		var id string
		if err := tx.QueryRowContext(ctx, row.query, row.args...).Scan(&id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return CreateWakeupCandidate{}, ErrAcceptanceIncomplete
			}
			return CreateWakeupCandidate{}, err
		}
	}
	// Hold both exact outbox rows as well. Publication may wait briefly,
	// but neither payload nor causal identity can change during the CAS.
	rows, err := tx.QueryContext(ctx, "SELECT event_id FROM public.compute_outbox_events WHERE tenant_id=$1 AND event_id IN ($2,$3) ORDER BY event_id FOR SHARE",
		current.TenantID, e.WorkloadEventID, e.OperationEventID)
	if err != nil {
		return CreateWakeupCandidate{}, err
	}
	n := 0
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return CreateWakeupCandidate{}, err
		}
		n++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return CreateWakeupCandidate{}, err
	}
	if n != 2 {
		return CreateWakeupCandidate{}, ErrAcceptanceIncomplete
	}

	// All rows used by the shared intent/causal resolver are now locked,
	// and the expected snapshot is only a compare-and-swap expectation.
	// Re-read, never take provider parameters from expected.Intent.
	fresh, err := r.readAcceptedCreateWakeup(ctx, tx, current.TenantID, e.OperationEventID, current.Status)
	if err != nil {
		return CreateWakeupCandidate{}, err
	}
	a := fresh.Acceptance
	w := a.Workload
	if a.Operation.ID != current.ID || a.Operation.Version != current.Version ||
		a.Operation.FenceToken != current.FenceToken || !sameOperationIntent(a.Operation, current) ||
		a.WorkloadEventID != e.WorkloadEventID || a.OperationEventID != e.OperationEventID ||
		w.WorkloadID != e.Workload.WorkloadID || w.TenantID != e.Workload.TenantID ||
		w.ProjectID != e.Workload.ProjectID || w.RequestDigest != e.Workload.RequestDigest ||
		w.IdempotencyKey != e.Workload.IdempotencyKey ||
		w.DesiredGeneration != e.Workload.DesiredGeneration || w.Version != e.Workload.Version ||
		w.DesiredState != e.Workload.DesiredState || w.ObservedPhase != e.Workload.ObservedPhase ||
		w.LatestAllocationID != e.Workload.LatestAllocationID ||
		a.Allocation != e.Allocation || fresh.Provider.ProviderRegistration != expected.Provider.ProviderRegistration ||
		fresh.Provider.Version != expected.Provider.Version || fresh.Provider.State != expected.Provider.State {
		return CreateWakeupCandidate{}, operation.ErrStale
	}
	return fresh, nil
}
