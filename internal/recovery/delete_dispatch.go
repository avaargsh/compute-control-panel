package recovery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

// DeleteDispatcher is the single-shot ordinary Workload DELETE execution
// boundary. It does not subscribe to a broker, claim GPU resources, or mark
// an allocation released. Only the durable acceptance event authorizes work.
type DeleteDispatcher struct {
	repo      *postgres.Repository
	providers map[string]RegisteredProvider
}

func NewDeleteDispatcher(repo *postgres.Repository, providers map[string]RegisteredProvider) (*DeleteDispatcher, error) {
	if repo == nil {
		return nil, ErrInvalidConfiguration
	}
	registered, err := validatedProviders(providers)
	if err != nil {
		return nil, err
	}
	return &DeleteDispatcher{repo: repo, providers: registered}, nil
}

// Dispatch resolves a tenant/event wake-up against committed state. It uses
// the same CAS, lease and fence token as recovery. Redelivery of a non-PENDING
// intent never calls Apply; the caller can invoke RecoverUnknown separately.
// An ACK (even a valid one) is not authoritative absence. Errors or lost ACKs
// leave UNKNOWN, or an expiring IN_FLIGHT lease if the journal write fails.
func (d *DeleteDispatcher) Dispatch(ctx context.Context, tenantID, eventID, owner string, ttl time.Duration) (operation.Operation, error) {
	if !validLabel(tenantID) || !validLabel(eventID) || !validLabel(owner) || !operation.ValidLeaseTTL(ttl) {
		return operation.Operation{}, operation.ErrInvalid
	}
	current, err := d.repo.GetAcceptedDeleteEvent(ctx, tenantID, eventID)
	if err != nil {
		return operation.Operation{}, fmt.Errorf("resolve accepted DELETE event: %w", err)
	}
	if current.Status != operation.Pending {
		return current, nil
	}
	registered, err := registeredProvider(ctx, d.repo, d.providers, current.ProviderID)
	if err != nil {
		return operation.Operation{}, err
	}
	claimed, err := d.repo.ClaimAcceptedDelete(ctx, tenantID, current.ID, eventID, current.Version, owner, ttl)
	if err != nil {
		return operation.Operation{}, err
	}
	started, err := d.repo.StartAcceptedDelete(ctx, tenantID, claimed.ID, eventID, claimed.Version, owner, claimed.FenceToken)
	if err != nil {
		return operation.Operation{}, err
	}
	req := provider.Request{
		OperationID: started.ID, TenantID: started.TenantID, WorkloadID: started.WorkloadID,
		ProviderID: started.ProviderID, IdempotencyKey: started.IdempotencyKey,
		RequestDigest: started.RequestDigest, DesiredGeneration: started.Generation, Kind: started.Kind,
		TargetResourceID: started.TargetResourceID, TargetResourceUID: started.TargetResourceUID,
	}
	ack, applyErr := registered.Adapter.Apply(ctx, req)
	if applyErr == nil && (ack.OperationID != req.OperationID || ack.RequestDigest != req.RequestDigest) {
		applyErr = errors.New("DELETE acknowledgement identity mismatch")
	}
	unknown, unknownErr := d.repo.MarkOperationUnknown(ctx, tenantID, started.ID, started.Version, owner, started.FenceToken)
	if unknownErr != nil {
		return operation.Operation{}, errors.Join(applyErr, unknownErr)
	}
	return unknown, applyErr
}

// ReconcileEvent is the broker-independent wake-up entry point. The
// committed operation journal, not message delivery or ACK history, selects
// execution vs inspection. An active lease remains fenced by PostgreSQL.
// Terminal operations are no-ops; this never commits resource release.
func (d *DeleteDispatcher) ReconcileEvent(ctx context.Context, tenantID, eventID, owner string, ttl time.Duration) (operation.Operation, error) {
	if !validLabel(tenantID) || !validLabel(eventID) || !validLabel(owner) || !operation.ValidLeaseTTL(ttl) {
		return operation.Operation{}, operation.ErrInvalid
	}
	current, err := d.repo.GetAcceptedDeleteEvent(ctx, tenantID, eventID)
	if err != nil {
		return operation.Operation{}, err
	}
	switch current.Status {
	case operation.Pending:
		return d.Dispatch(ctx, tenantID, eventID, owner, ttl)
	case operation.Unknown, operation.Leased, operation.InFlight, operation.Reconciling:
		worker := Worker{journal: d.repo, providers: d.providers}
		return worker.RecoverUnknown(ctx, tenantID, current.ID, owner, ttl)
	default:
		return current, nil
	}
}

// DeleteWakeupResult records one independently processed candidate. A failure
// is reported, not silently acknowledged or retried within the same page.
type DeleteWakeupResult struct {
	EventID   string
	Operation operation.Operation
	Err       error
}

// SweepPage makes bounded progress even without a broker wake-up (including
// after publication, process loss or an expired IN_FLIGHT lease). Advance the
// cursor to the last returned EventID even on per-event failures; start the
// next complete sweep from "" to revisit failed/newly eligible operations.
// No external call runs inside an Outbox/Inbox transaction. A failed
// candidate cannot block later IDs, and CAS handles concurrent sweeps.
// The trusted caller owns periodic scheduling, tenant scope and deadlines.
func (d *DeleteDispatcher) SweepPage(ctx context.Context, tenantID, afterEventID, owner string, ttl time.Duration, limit int) ([]DeleteWakeupResult, error) {
	if !validLabel(tenantID) || !validLabel(owner) || !operation.ValidLeaseTTL(ttl) {
		return nil, operation.ErrInvalid
	}
	ids, err := d.repo.ListAcceptedDeleteWakeups(ctx, tenantID, afterEventID, limit)
	if err != nil {
		return nil, err
	}
	results := make([]DeleteWakeupResult, 0, len(ids))
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return results, err
		}
		o, err := d.ReconcileEvent(ctx, tenantID, id, owner, ttl)
		results = append(results, DeleteWakeupResult{EventID: id, Operation: o, Err: err})
	}
	return results, ctx.Err()
}
