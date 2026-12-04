package pdstaging

import (
	"context"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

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
			p, o := s.Promotion, s.Operation
			c := s.Proposal
			if cfg.TenantID != owner.TenantID || cfg.ProjectID != owner.ProjectID ||
				c.Scope.Tenant != cfg.TenantID || c.Scope.Project != cfg.ProjectID ||
				c.Scope.Pool != cfg.PoolID || p.PoolID != cfg.PoolID ||
				p.ProviderID != cfg.ProviderID || o.ProviderID != cfg.ProviderID ||
				p.IntentID != intentID || c.IntentID != intentID ||
				o.TenantID != owner.TenantID || o.WorkloadID != c.Workload ||
				o.AllocationID != p.AllocationID || o.Generation != p.Generation || o.Generation != c.Generation ||
				o.Kind != operation.Delete || o.Status != operation.InFlight ||
				o.Version != version || o.LeaseOwner != worker || o.FenceToken != token ||
				!strings.HasPrefix(o.TargetResourceID, cfg.Namespace+"/") {
				return ErrPDStagingScopeDrift
			}
			plan := provider.PDJobSetPlan{
				IntentID: intentID, TenantID: o.TenantID, WorkloadID: o.WorkloadID,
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
			writer, err := provider.NewServiceAccountPDJobSetDeleteAdapter(cfg.APIURL, cfg.CAPath, cfg.TokenPath,
				cfg.Namespace, cfg.LocalQueue, cfg.BindingDSN, plan)
			if err != nil {
				return err
			}
			ack, err := writer.Apply(callCtx, req)
			if err != nil {
				return err
			}
			if ack.OperationID != req.OperationID || ack.RequestDigest != req.RequestDigest {
				return ErrPDStagingAckMismatch
			}
			return nil
		})
}
