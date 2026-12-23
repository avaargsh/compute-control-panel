package postgres

import (
	"context"
	"database/sql"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// RenderAcceptedJobPreviewCandidate re-reads the committed event and exact
// normalized intent before rendering. No caller-sourced resources, operation
// request, image or queue fields may override the durability read. policy and
// route must originate from the independent development administrator/reader;
// absence of original caller provenance still blocks effectful execution.
// This is an inert, unmounted preview, never a CREATE delivery operation.
func (r *Repository) RenderAcceptedJobPreviewCandidate(ctx context.Context, tenantID, eventID string, policy provider.JobPreviewPolicy, route provider.KueueQueueRouteObservation) ([]byte, error) {
	got, err := r.GetAcceptedCreateWakeup(ctx, tenantID, eventID)
	if err != nil {
		return nil, err
	}
	a := got.Acceptance
	o := a.Operation
	req := acceptedBatchRequest(o)
	return provider.RenderExplicitJobPreviewCandidate(req, got.Intent, a.Allocation.PoolID, policy, route)
}

// PrepareAcceptedBoundedBatchCandidate binds the accepted request to the
// current immutable provider registration. This is deliberately not a lease,
// approval or authorization to dispatch. In particular, callers must resolve
// the live original subject and permissions separately before an effect.
func (r *Repository) PrepareAcceptedBoundedBatchCandidate(ctx context.Context, tenantID, eventID string, policy provider.JobPreviewPolicy, route provider.KueueQueueRouteObservation) (provider.BoundedBatchCandidate, error) {
	return r.prepareAcceptedBatch(ctx, tenantID, eventID, policy, route, false)
}

// PrepareHistoricalBoundedBatchCandidate resolves original acceptance and
// original caller from the same durable snapshot after a lease or terminal
// transition. It is inspect-only until the original CREATE is SUCCEEDED;
// only then can a separately authorized DELETE use its original UID pin.
// Provider draining does not disable inspection or teardown.
func (r *Repository) PrepareHistoricalBoundedBatchCandidate(ctx context.Context, tenantID, eventID string, policy provider.JobPreviewPolicy) (provider.BoundedBatchCandidate, error) {
	return r.prepareAcceptedBatch(ctx, tenantID, eventID, policy, provider.KueueQueueRouteObservation{}, true)
}

func (r *Repository) prepareAcceptedBatch(ctx context.Context, tenantID, eventID string, policy provider.JobPreviewPolicy, route provider.KueueQueueRouteObservation, historical bool) (provider.BoundedBatchCandidate, error) {
	if !outboxLabel(tenantID) || !outboxLabel(eventID) {
		return provider.BoundedBatchCandidate{}, operation.ErrInvalid
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return provider.BoundedBatchCandidate{}, err
	}
	defer tx.Rollback()
	var got CreateWakeupCandidate
	if historical {
		got, err = r.readAcceptedCreateRecord(ctx, tx, tenantID, eventID)
	} else {
		got, err = r.readAcceptedCreateWakeup(ctx, tx, tenantID, eventID, operation.Pending)
	}
	if err != nil {
		return provider.BoundedBatchCandidate{}, err
	}
	a := got.Acceptance
	o := a.Operation
	if historical && o.Status == operation.Pending {
		return provider.BoundedBatchCandidate{}, operation.ErrStale
	}
	var caller AcceptedCaller
	var subject, digest sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT accepted_caller_subject, accepted_request_digest FROM public.compute_operations WHERE tenant_id=$1 AND compute_operation_id=$2`, tenantID, o.ID).Scan(&subject, &digest); err != nil {
		return provider.BoundedBatchCandidate{}, err
	}
	caller = AcceptedCaller{Subject: subject.String, RequestDigest: digest.String}
	if !subject.Valid || !digest.Valid || caller.Subject == "" || caller.validate() != nil || caller.RequestDigest != a.Workload.RequestDigest {
		return provider.BoundedBatchCandidate{}, ErrAcceptedCallerMissing
	}
	var batch provider.BoundedBatchCandidate
	if historical {
		batch, err = provider.PrepareHistoricalBoundedBatchCandidate(acceptedBatchRequest(o), got.Intent, a.Allocation.PoolID, got.Provider.CapabilityDigest, policy, o.Status == operation.Succeeded)
	} else {
		batch, err = provider.PrepareBoundedBatchCandidate(acceptedBatchRequest(o), got.Intent, a.Allocation.PoolID, got.Provider.CapabilityDigest, policy, route)
	}
	if err != nil {
		return provider.BoundedBatchCandidate{}, err
	}
	if err = tx.Commit(); err != nil {
		return provider.BoundedBatchCandidate{}, err
	}
	return batch, nil
}

func acceptedBatchRequest(o operation.Operation) provider.Request {
	return provider.Request{OperationID: o.ID, TenantID: o.TenantID, WorkloadID: o.WorkloadID, ProviderID: o.ProviderID, IdempotencyKey: o.IdempotencyKey, RequestDigest: o.RequestDigest, DesiredGeneration: o.Generation, Kind: o.Kind, TargetResourceID: o.TargetResourceID, TargetResourceUID: o.TargetResourceUID}
}
