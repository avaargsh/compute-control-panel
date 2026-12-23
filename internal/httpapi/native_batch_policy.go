package httpapi

import (
	"context"
	"errors"
	"maps"

	"github.com/avaargsh/compute-control-panel/internal/identity"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
)

// NativeBatchPolicy is explicit platform operator policy. It accepts no
// Runtime/Agent or Sandbox owner, even if another principal has project
// grants, and never interprets a caller-supplied Permit as native authority.
// Use only with the verified workload identity authenticator.
type NativeBatchPolicy struct {
	grant identity.NativeBatchGrant
	repo  *postgres.Repository
	class provider.JobPreviewPolicy
}

func NewNativeBatchPolicy(grant identity.NativeBatchGrant, class provider.JobPreviewPolicy, repo *postgres.Repository) (*NativeBatchPolicy, error) {
	digest, err := provider.BoundedBatchCapabilityDigest(class)
	if grant.Validate() != nil || repo == nil || err != nil || digest != grant.CapabilityDigest || class.TenantID != grant.TenantID || class.ProjectID != grant.ProjectID || class.ProviderID != grant.ProviderID || class.PoolID != grant.PoolID {
		return nil, identity.ErrNativeBatchDenied
	}
	class.FlavorNodeLabels = maps.Clone(class.FlavorNodeLabels)
	if class.Accelerator != nil {
		v := *class.Accelerator
		class.Accelerator = &v
	}
	return &NativeBatchPolicy{grant: grant, class: class, repo: repo}, nil
}

func (p *NativeBatchPolicy) authorize(principal WorkloadPrincipal, project string, ref workloadintent.WorkloadOwnerRef) error {
	if p == nil || !p.grant.Allows(principal, project, ref.Service, ref.ResourceType) || ref.ResourceID == "" {
		return identity.ErrNativeBatchDenied
	}
	return nil
}

func (p *NativeBatchPolicy) AuthorizeCreate(_ context.Context, principal WorkloadPrincipal, r workloadintent.WorkloadCreateRequest, digest string) error {
	if r.Authorization != nil || r.ComputeProfileRef != nil || r.Resources == nil || r.Resources.Storage != nil || !workloadintent.ValidDigest(digest) {
		return identity.ErrNativeBatchDenied
	}
	if err := p.authorize(principal, r.ProjectID, r.OwnerRef); err != nil {
		return err
	}
	return provider.ValidateBoundedBatchIntent(r, p.class)
}

func (p *NativeBatchPolicy) AuthorizeDelete(ctx context.Context, principal WorkloadPrincipal, r WorkloadDeleteRequest, digest string) error {
	if r.Authorization != nil || r.TenantID != principal.TenantID || !workloadintent.ValidDigest(digest) {
		return identity.ErrNativeBatchDenied
	}
	if err := p.authorize(principal, r.ProjectID, r.OwnerRef); err != nil {
		return err
	}
	target, err := p.repo.GetWorkloadDeleteTarget(ctx, principal.TenantID, r.WorkloadID)
	if err != nil || target.Create.ProviderID != p.grant.ProviderID || target.Scope.ProjectID != r.ProjectID || target.Scope.OwnerService != r.OwnerRef.Service || target.Scope.OwnerResourceType != r.OwnerRef.ResourceType || target.Scope.OwnerResourceID != r.OwnerRef.ResourceID {
		return identity.ErrNativeBatchDenied
	}
	return nil
}

func (p *NativeBatchPolicy) AuthorizeRead(ctx context.Context, principal WorkloadPrincipal, w postgres.Workload) error {
	if p == nil || w.TenantID != principal.TenantID {
		return identity.ErrNativeBatchDenied
	}
	target, err := p.repo.GetWorkloadDeleteTarget(ctx, w.TenantID, w.WorkloadID)
	if err != nil || target.Scope.ProjectID != w.ProjectID {
		return identity.ErrNativeBatchDenied
	}
	if err := p.authorize(principal, w.ProjectID, workloadintent.WorkloadOwnerRef{Service: target.Scope.OwnerService, ResourceType: target.Scope.OwnerResourceType, ResourceID: target.Scope.OwnerResourceID}); err != nil {
		return err
	}
	details, err := p.repo.GetWorkloadDetails(ctx, w.TenantID, w.WorkloadID)
	if err != nil || details.Workload.Version != w.Version || !details.Workload.LatestAllocationID.Valid {
		return identity.ErrNativeBatchDenied
	}
	for _, a := range details.Allocations {
		if a.AllocationID == details.Workload.LatestAllocationID.String && a.TenantID == w.TenantID && a.WorkloadID == w.WorkloadID && a.PoolID == p.grant.PoolID && a.ProviderID == p.grant.ProviderID {
			return nil
		}
	}
	return identity.ErrNativeBatchDenied
}

// SelectProvider uses only the configured class and immutable registry, never
// a caller-supplied provider/queue. This is eligibility, not GPU availability.
func (p *NativeBatchPolicy) SelectProvider(ctx context.Context, principal WorkloadPrincipal, r workloadintent.WorkloadCreateRequest) (WorkloadProviderSelection, error) {
	if err := p.authorize(principal, r.ProjectID, r.OwnerRef); err != nil {
		return WorkloadProviderSelection{}, err
	}
	got, err := p.repo.GetProvider(ctx, p.grant.ProviderID)
	if err != nil || got.State != postgres.ProviderRegistered || got.CapabilityDigest != p.grant.CapabilityDigest {
		return WorkloadProviderSelection{}, errors.New("native batch provider unavailable")
	}
	return WorkloadProviderSelection{ProviderID: p.grant.ProviderID, PoolID: p.grant.PoolID}, nil
}

var _ WorkloadCreateAuthorizer = (*NativeBatchPolicy)(nil)
var _ WorkloadDeleteAuthorizer = (*NativeBatchPolicy)(nil)
var _ WorkloadReadAuthorizer = (*NativeBatchPolicy)(nil)
var _ WorkloadProviderSelector = (*NativeBatchPolicy)(nil)

// NativeBatchWorkloadDependencies composes the existing API routes with a
// dedicated native policy. The caller still supplies TLS roots and readiness
// and explicitly mounts the server; the default service is unchanged.
func NativeBatchWorkloadDependencies(grant identity.NativeBatchGrant, class provider.JobPreviewPolicy, repo *postgres.Repository, directory WorkloadIdentityResolver) (WorkloadMTLSDependencies, error) {
	p, err := NewNativeBatchPolicy(grant, class, repo)
	if err != nil || directory == nil {
		return WorkloadMTLSDependencies{}, identity.ErrNativeBatchDenied
	}
	return WorkloadMTLSDependencies{IdentityResolver: directory, Create: WorkloadCreateDependencies{Authorizer: p, ProviderSelector: p, Repository: repo}, Read: WorkloadReadDependencies{Authorizer: p, Repository: repo}, Delete: WorkloadDeleteDependencies{Authorizer: p, Repository: repo}}, nil
}
