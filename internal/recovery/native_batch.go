package recovery

import (
	"context"
	"errors"
	"maps"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/identity"
	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

// NativeBatchDispatcher is an opt-in single-shot executor for a dedicated
// native CCP operator and one registered class. It is not a broker, scheduler,
// public API handler, Guard Permit verifier or deployment entry point.
type NativeBatchDispatcher struct {
	repo                      *postgres.Repository
	grant                     identity.NativeBatchGrant
	class                     provider.JobPreviewPolicy
	route                     *provider.KueueV1Beta2QueueCandidate
	apiURL, caPath, tokenPath string
	bindings                  *provider.PostgresKueueJobBindingStore
	admission                 *provider.NativeBatchAdmission
}

func NewNativeBatchDispatcher(repo *postgres.Repository, g identity.NativeBatchGrant, class provider.JobPreviewPolicy, route *provider.KueueV1Beta2QueueCandidate, apiURL, caPath, tokenPath string, bindings *provider.PostgresKueueJobBindingStore) (*NativeBatchDispatcher, error) {
	digest, err := provider.BoundedBatchCapabilityDigest(class)
	if repo == nil || g.Validate() != nil || err != nil || digest != g.CapabilityDigest || class.TenantID != g.TenantID || class.ProjectID != g.ProjectID || class.ProviderID != g.ProviderID || class.PoolID != g.PoolID || route == nil || bindings == nil || apiURL == "" || caPath == "" || tokenPath == "" {
		return nil, ErrInvalidConfiguration
	}
	class.FlavorNodeLabels = maps.Clone(class.FlavorNodeLabels)
	if class.Accelerator != nil {
		v := *class.Accelerator
		class.Accelerator = &v
	}
	return &NativeBatchDispatcher{repo: repo, grant: g, class: class, route: route, apiURL: apiURL, caPath: caPath, tokenPath: tokenPath, bindings: bindings}, nil
}

// NewGuardedNativeBatchDispatcher is the deployment composition. It checks
// independently provisioned Job and Pod admission policies at startup and
// again immediately before each CREATE. Teardown is not blocked by a missing
// policy; it still requires the exact current native DELETE authorization.
func NewGuardedNativeBatchDispatcher(ctx context.Context, repo *postgres.Repository, g identity.NativeBatchGrant, class provider.JobPreviewPolicy, route *provider.KueueV1Beta2QueueCandidate, apiURL, caPath, tokenPath string, bindings *provider.PostgresKueueJobBindingStore, admission provider.NativeBatchAdmission) (*NativeBatchDispatcher, error) {
	d, err := NewNativeBatchDispatcher(repo, g, class, route, apiURL, caPath, tokenPath, bindings)
	if err != nil {
		return nil, err
	}
	if err := route.CheckNativeBatchAdmission(ctx, class, admission); err != nil {
		return nil, err
	}
	d.admission = &admission
	return d, nil
}

func (d *NativeBatchDispatcher) adapter(b provider.BoundedBatchCandidate) (*provider.KueueJobAdapter, error) {
	return provider.NewServiceAccountBoundedBatchJobAdapterCandidate(d.apiURL, d.caPath, d.tokenPath, d.bindings, b, d.route)
}

// Dispatch commits claim/start with the native scope and current directory
// grant. Immediately before Apply it repeats the live effect preflight.
// Any error after commit is UNKNOWN, not permission for a blind new effect.
func (d *NativeBatchDispatcher) Dispatch(ctx context.Context, eventID string, kind operation.Kind, owner string, ttl time.Duration) (operation.Operation, error) {
	if d == nil || !validLabel(eventID) || !validLabel(owner) || !operation.ValidLeaseTTL(ttl) {
		return operation.Operation{}, ErrInvalidConfiguration
	}
	var s postgres.NativeBatchStart
	var err error
	switch kind {
	case operation.Create:
		if d.admission != nil {
			if err := d.route.CheckNativeBatchAdmission(ctx, d.class, *d.admission); err != nil {
				return operation.Operation{}, err
			}
		}
		route, e := d.route.ReadRouteCandidate(ctx, d.class.Route)
		if e != nil {
			return operation.Operation{}, e
		}
		s, err = d.repo.StartNativeBatchCreate(ctx, d.grant, eventID, owner, ttl, d.class, route)
	case operation.Delete:
		s, err = d.repo.StartNativeBatchDelete(ctx, d.grant, eventID, owner, ttl, d.class)
	default:
		return operation.Operation{}, operation.ErrInvalid
	}
	if err != nil {
		return operation.Operation{}, err
	}
	o := s.Operation
	req := provider.Request{OperationID: o.ID, TenantID: o.TenantID, WorkloadID: o.WorkloadID, ProviderID: o.ProviderID, IdempotencyKey: o.IdempotencyKey, RequestDigest: o.RequestDigest, DesiredGeneration: o.Generation, Kind: o.Kind, TargetResourceID: o.TargetResourceID, TargetResourceUID: o.TargetResourceUID}
	check := func(ctx context.Context, got provider.Request) error {
		if got != req {
			return identity.ErrNativeBatchDenied
		}
		if o.Kind == operation.Create && d.admission != nil {
			if err := d.route.CheckNativeBatchAdmission(ctx, d.class, *d.admission); err != nil {
				return err
			}
		}
		return d.repo.CheckNativeBatchEffect(ctx, d.grant, o)
	}
	a, applyErr := provider.NewFencedServiceAccountBoundedBatchJobAdapterCandidate(d.apiURL, d.caPath, d.tokenPath, d.bindings, s.Batch, d.route, check)
	if applyErr == nil {
		applyErr = check(ctx, req)
	}
	if applyErr == nil {
		var ack provider.Acknowledgement
		ack, applyErr = a.Apply(ctx, req)
		if applyErr == nil && (ack.OperationID != req.OperationID || ack.RequestDigest != req.RequestDigest) {
			applyErr = errors.New("native batch acknowledgement mismatch")
		}
	}
	unknown, markErr := d.repo.MarkOperationUnknown(ctx, o.TenantID, o.ID, o.Version, owner, o.FenceToken)
	if markErr != nil {
		return operation.Operation{}, errors.Join(applyErr, markErr)
	}
	return unknown, applyErr
}

// Recover resolves exact accepted history and delegates to the existing
// inspect-only worker. No external CREATE/DELETE is issued by recovery.
func (d *NativeBatchDispatcher) Recover(ctx context.Context, eventID string, kind operation.Kind, owner string, ttl time.Duration) (operation.Operation, error) {
	if d == nil || !validLabel(eventID) || !validLabel(owner) || !operation.ValidLeaseTTL(ttl) {
		return operation.Operation{}, ErrInvalidConfiguration
	}
	h, err := d.repo.ReadNativeBatchRecovery(ctx, d.grant, eventID, kind, d.class)
	if err != nil {
		return operation.Operation{}, err
	}
	switch h.Operation.Status {
	case operation.Succeeded, operation.Failed, operation.ManualReview:
		return h.Operation, nil
	}
	a, err := d.adapter(h.Batch)
	if err != nil {
		return operation.Operation{}, err
	}
	p := h.Provider
	worker, err := NewWorker(d.repo, map[string]RegisteredProvider{p.ProviderID: {Adapter: nativeBatchInspectOnly{Adapter: a}, ClusterScope: p.ClusterScope, Source: p.AdapterSource, AdapterVersion: p.AdapterVersion, CapabilityDigest: p.CapabilityDigest}})
	if err != nil {
		return operation.Operation{}, err
	}
	return worker.RecoverUnknown(ctx, h.Operation.TenantID, h.Operation.ID, owner, ttl)
}

// Recovery is structurally unable to issue a provider mutation.
type nativeBatchInspectOnly struct{ provider.Adapter }

func (nativeBatchInspectOnly) Apply(context.Context, provider.Request) (provider.Acknowledgement, error) {
	return provider.Acknowledgement{}, identity.ErrNativeBatchDenied
}
