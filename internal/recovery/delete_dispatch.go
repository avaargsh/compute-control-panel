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
