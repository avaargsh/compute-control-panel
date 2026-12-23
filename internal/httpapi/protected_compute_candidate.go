package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
)

// protectedComputeCandidate is a local, non-wire proposal for an adapter
// input, not a Guard ActionRequest, a Permit claim, or an execution grant.
// The caller must supply an already authenticated principal. Guard must
// independently resolve its action, verify current authority, and bind the
// exact CCP intent and stable correlation before any protected effect.
type protectedComputeCandidate struct {
	tenant, subject, project string
	owner                    workloadintent.WorkloadOwnerRef
	kind                     operation.Kind
	requestDigest            string
	correlation              string
	guardReference           workloadintent.WorkloadAuthorizationRequest
}

var errInvalidProtectedComputeCandidate = errors.New("invalid protected compute candidate")

func newProtectedComputeCreateCandidate(ctx context.Context, principal WorkloadPrincipal, request workloadintent.WorkloadCreateRequest, digest string) (protectedComputeCandidate, error) {
	if err := workloadintent.ValidateCreate(request); err != nil {
		return protectedComputeCandidate{}, errInvalidProtectedComputeCandidate
	}
	intent := request
	intent.Authorization = nil
	normalized, err := json.Marshal(intent)
	if err != nil {
		return protectedComputeCandidate{}, errInvalidProtectedComputeCandidate
	}
	actual, err := postgres.DigestRequest(normalized)
	if err != nil || actual != digest {
		return protectedComputeCandidate{}, errInvalidProtectedComputeCandidate
	}
	return newProtectedComputeCandidate(ctx, principal, request.ProjectID, request.OwnerRef, operation.Create, digest, request.Authorization)
}

func newProtectedComputeDeleteCandidate(ctx context.Context, principal WorkloadPrincipal, request WorkloadDeleteRequest, digest string) (protectedComputeCandidate, error) {
	if request.APIVersion != workloadintent.APIVersion || request.TenantID != principal.TenantID ||
		request.Kind != operation.Delete || strings.TrimSpace(request.WorkloadID) == "" || request.DesiredGeneration < 2 {
		return protectedComputeCandidate{}, errInvalidProtectedComputeCandidate
	}
	actual, err := deleteRequestDigest(request)
	if err != nil || actual != digest {
		return protectedComputeCandidate{}, errInvalidProtectedComputeCandidate
	}
	return newProtectedComputeCandidate(ctx, principal, request.ProjectID, request.OwnerRef, operation.Delete, digest, request.Authorization)
}

func newProtectedComputeCandidate(ctx context.Context, principal WorkloadPrincipal, project string, owner workloadintent.WorkloadOwnerRef, kind operation.Kind, digest string, ref *workloadintent.WorkloadAuthorizationRequest) (protectedComputeCandidate, error) {
	if ctx == nil || ctx.Err() != nil || !validWorkloadPrincipal(principal) ||
		strings.TrimSpace(project) == "" || strings.TrimSpace(owner.ResourceID) == "" ||
		!projectAllowed(principal, project) || !ownerMatchesPrincipal(principal, owner) ||
		!workloadintent.ValidDigest(digest) || ref == nil || workloadintent.ValidateAuthorization(ref) != nil {
		return protectedComputeCandidate{}, errInvalidProtectedComputeCandidate
	}
	var prefix string
	switch kind {
	case operation.Create:
		prefix = "workload-create:"
	case operation.Delete:
		prefix = "workload-delete:"
	default:
		return protectedComputeCandidate{}, errInvalidProtectedComputeCandidate
	}
	correlation, ok := WorkloadAuthorizationCorrelation(ctx)
	if !ok || !strings.HasPrefix(correlation, prefix) ||
		!workloadintent.ValidDigest("sha256:"+strings.TrimPrefix(correlation, prefix)) {
		return protectedComputeCandidate{}, errInvalidProtectedComputeCandidate
	}
	return protectedComputeCandidate{
		tenant: principal.TenantID, subject: principal.Subject, project: project,
		owner: owner, kind: kind, requestDigest: digest, correlation: correlation,
		guardReference: *ref,
	}, nil
}
