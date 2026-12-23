package postgres

import (
	"context"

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
	req := provider.Request{OperationID: o.ID, TenantID: o.TenantID, WorkloadID: o.WorkloadID, ProviderID: o.ProviderID, IdempotencyKey: o.IdempotencyKey, RequestDigest: o.RequestDigest, DesiredGeneration: o.Generation, Kind: o.Kind, TargetResourceID: o.TargetResourceID, TargetResourceUID: o.TargetResourceUID}
	return provider.RenderExplicitJobPreviewCandidate(req, got.Intent, a.Allocation.PoolID, policy, route)
}
