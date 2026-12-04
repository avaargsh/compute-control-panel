package pdstaging

import (
	"context"
	"errors"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

var ErrPDCleanupAckMismatch = errors.New("inert JobSet DELETE acknowledgement mismatched canonical Operation")

// cleanupPlanAndRequest is shared by execution and inspect-only recovery. The
// latter uses historical authority, never the caller's target or a new UID.
func cleanupPlanAndRequest(s postgres.PDCleanupLease, owner postgres.PDIntentOwner, cfg Config) (provider.PDJobSetPlan, provider.Request, error) {
	p, o, c := s.Promotion, s.Operation, s.Proposal
	id := p.IntentID
	if cfg.TenantID != owner.TenantID || cfg.ProjectID != owner.ProjectID ||
		c.Scope.Tenant != cfg.TenantID || c.Scope.Project != cfg.ProjectID ||
		c.Scope.Pool != cfg.PoolID || p.PoolID != cfg.PoolID ||
		p.ProviderID != cfg.ProviderID || o.ProviderID != cfg.ProviderID ||
		id == "" || c.IntentID != id || o.ID != "pd-operation-cleanup-"+id ||
		o.IdempotencyKey != "pd-delete-"+id || o.RequestDigest != "sha256:"+id ||
		o.TenantID != owner.TenantID || o.WorkloadID != c.Workload ||
		o.AllocationID == "" || o.AllocationID != p.AllocationID || o.Generation != p.Generation || o.Generation != c.Generation ||
		o.Kind != operation.Delete || !strings.HasPrefix(o.TargetResourceID, cfg.Namespace+"/") {
		return provider.PDJobSetPlan{}, provider.Request{}, ErrPDStagingScopeDrift
	}
	plan := provider.PDJobSetPlan{
		IntentID: id, TenantID: o.TenantID, WorkloadID: o.WorkloadID,
		ProviderID: o.ProviderID, Generation: o.Generation,
		PrefillReplicas: c.PrefillReplicas, DecodeReplicas: c.DecodeReplicas,
		PrefillGPUsPerReplica: 1, DecodeGPUsPerReplica: 1,
		ResourceClaimTemplateName: cfg.ResourceClaimTemplateName,
	}
	req := provider.Request{
		OperationID: o.ID, TenantID: o.TenantID, WorkloadID: o.WorkloadID,
		ProviderID: o.ProviderID, IdempotencyKey: o.IdempotencyKey,
		RequestDigest: o.RequestDigest, DesiredGeneration: o.Generation, Kind: o.Kind,
		TargetResourceID: o.TargetResourceID, TargetResourceUID: o.TargetResourceUID,
	}
	if err := req.Validate(); err != nil {
		return provider.PDJobSetPlan{}, provider.Request{}, ErrPDStagingScopeDrift
	}
	return plan, req, nil
}

func openCleanupAdapter(ctx context.Context, cfg Config, plan provider.PDJobSetPlan) (*provider.PDJobSetAdapter, error) {
	return provider.OpenServiceAccountPDJobSetDeleteAdapter(ctx, cfg.APIURL, cfg.CAPath, cfg.TokenPath,
		cfg.Namespace, cfg.LocalQueue, cfg.BindingDSN, plan)
}

// CleanupInertPDJobSet is the production-facing DELETE entry for an already
// accepted and leased PD cleanup Operation. The operator supplies a separate
// name-scoped GET/DELETE ServiceAccount token; Config must not contain the
// staging identity. The canonical source is explicitly revoked, and the
// original CREATE UID is independently pinned. This is not live teardown,
// physical GPU release, workload completion or cost finalization.
func CleanupInertPDJobSet(ctx context.Context, repo *postgres.Repository, owner postgres.PDIntentOwner,
	intentID string, version uint64, worker string, token uint64, cfg Config) (postgres.PDCleanupLease, error) {
	if repo == nil || !cfg.valid() {
		return postgres.PDCleanupLease{}, ErrInvalidStagingConfig
	}
	return repo.WithCurrentPDCleanupFence(ctx, owner, intentID, version, worker, token,
		func(callCtx context.Context, s postgres.PDCleanupLease) error {
			o := s.Operation
			if s.Promotion.IntentID != intentID || o.Status != operation.InFlight ||
				o.Version != version || o.LeaseOwner != worker || o.FenceToken != token {
				return ErrPDStagingScopeDrift
			}
			plan, req, err := cleanupPlanAndRequest(s, owner, cfg)
			if err != nil {
				return err
			}
			writer, err := openCleanupAdapter(callCtx, cfg, plan)
			if err != nil {
				return err
			}
			defer writer.Close()
			ack, err := writer.Apply(callCtx, req)
			if err != nil {
				return err
			}
			if ack.OperationID != req.OperationID || ack.RequestDigest != req.RequestDigest {
				return ErrPDCleanupAckMismatch
			}
			return nil
		})
}
