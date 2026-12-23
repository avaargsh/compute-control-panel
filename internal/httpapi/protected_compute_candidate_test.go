package httpapi

import (
	"context"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
)

func TestProtectedComputeCreateCandidateBindsOriginalIntent(t *testing.T) {
	principal, _, _, _ := newAcceptanceFixture()
	body := strings.Replace(validCreateBody(), `"compute_profile_ref":`,
		`"authorization":{"guard_operation_id":"guard-001","permit_ref":"permit-001","action_hash":"sha256:`+strings.Repeat("a", 64)+`","audience":"compute-control-panel"}, "compute_profile_ref":`, 1)
	request, _, digest, err := postgres.DecodeWorkloadCreate([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	base := context.Background()
	key := postgres.CreateOperationIdempotencyKey(principal.TenantID, "request-001")
	ctx := withWorkloadAuthorizationCorrelation(base, key)
	got, err := newProtectedComputeCreateCandidate(ctx, principal, request, digest)
	if err != nil || got.tenant != principal.TenantID || got.subject != principal.Subject ||
		got.project != request.ProjectID || got.owner != request.OwnerRef || got.kind != operation.Create ||
		got.requestDigest != digest || got.correlation != key || got.guardReference != *request.Authorization {
		t.Fatalf("unexpected protected candidate: %v", err)
	}
	for _, tc := range []struct {
		name string
		edit func(*WorkloadPrincipal, *workloadintent.WorkloadCreateRequest, *string, *context.Context)
	}{
		{"missing correlation", func(_ *WorkloadPrincipal, _ *workloadintent.WorkloadCreateRequest, _ *string, c *context.Context) {
			*c = base
		}},
		{"wrong operation correlation", func(_ *WorkloadPrincipal, _ *workloadintent.WorkloadCreateRequest, _ *string, c *context.Context) {
			*c = withWorkloadAuthorizationCorrelation(base, stableDeleteOperationIdempotencyKey(principal.TenantID, "request-001"))
		}},
		{"malformed correlation", func(_ *WorkloadPrincipal, _ *workloadintent.WorkloadCreateRequest, _ *string, c *context.Context) {
			*c = withWorkloadAuthorizationCorrelation(base, "workload-create:bad")
		}},
		{"project grant", func(p *WorkloadPrincipal, _ *workloadintent.WorkloadCreateRequest, _ *string, _ *context.Context) {
			p.ProjectIDs = nil
		}},
		{"owner service", func(p *WorkloadPrincipal, _ *workloadintent.WorkloadCreateRequest, _ *string, _ *context.Context) {
			p.Service = "sandbox-provider"
		}},
		{"changed digest", func(_ *WorkloadPrincipal, _ *workloadintent.WorkloadCreateRequest, d *string, _ *context.Context) {
			*d = "sha256:" + strings.Repeat("0", 64)
		}},
		{"changed profile", func(_ *WorkloadPrincipal, r *workloadintent.WorkloadCreateRequest, _ *string, _ *context.Context) {
			r.ComputeProfileRef.Revision = "9"
		}},
		{"missing permit", func(_ *WorkloadPrincipal, r *workloadintent.WorkloadCreateRequest, _ *string, _ *context.Context) {
			r.Authorization = nil
		}},
		{"wrong audience", func(_ *WorkloadPrincipal, r *workloadintent.WorkloadCreateRequest, _ *string, _ *context.Context) {
			r.Authorization.Audience = "other"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, r, d, c := cloneWorkloadIntentPrincipal(principal), cloneWorkloadCreateIntent(request), digest, ctx
			tc.edit(&p, &r, &d, &c)
			if candidate, err := newProtectedComputeCreateCandidate(c, p, r, d); err == nil || candidate != (protectedComputeCandidate{}) {
				t.Fatal("invalid protected candidate accepted")
			}
		})
	}
	request.Authorization.PermitRef = "refreshed"
	if got.guardReference.PermitRef != "permit-001" {
		t.Fatal("candidate retained mutable proof")
	}
}

func TestProtectedComputeDeleteCandidateBindsDurableTarget(t *testing.T) {
	principal, _, _ := newDeleteFixture()
	request := WorkloadDeleteRequest{
		APIVersion: workloadintent.APIVersion, TenantID: principal.TenantID, ProjectID: "project-001",
		OwnerRef:   workloadintent.WorkloadOwnerRef{Service: "agent-runtime", ResourceType: "run", ResourceID: "run-001"},
		WorkloadID: "workload-stable", DesiredGeneration: 2, Kind: operation.Delete,
		Authorization: &workloadintent.WorkloadAuthorizationRequest{GuardOperationID: "guard-001", PermitRef: "permit-001",
			ActionHash: "sha256:" + strings.Repeat("a", 64), Audience: "compute-control-panel"},
	}
	digest, err := deleteRequestDigest(request)
	if err != nil {
		t.Fatal(err)
	}
	key := stableDeleteOperationIdempotencyKey(principal.TenantID, "delete-key")
	ctx := withWorkloadAuthorizationCorrelation(context.Background(), key)
	got, err := newProtectedComputeDeleteCandidate(ctx, principal, request, digest)
	if err != nil || got.kind != operation.Delete || got.requestDigest != digest || got.correlation != key {
		t.Fatalf("unexpected delete candidate: %v", err)
	}
	for _, change := range []func(*WorkloadDeleteRequest){
		func(r *WorkloadDeleteRequest) { r.TenantID = "foreign" },
		func(r *WorkloadDeleteRequest) { r.WorkloadID = "other" },
		func(r *WorkloadDeleteRequest) { r.DesiredGeneration = 3 },
		func(r *WorkloadDeleteRequest) { r.Kind = operation.Create },
	} {
		changed := cloneWorkloadDeleteIntent(request)
		change(&changed)
		if candidate, err := newProtectedComputeDeleteCandidate(ctx, principal, changed, digest); err == nil || candidate != (protectedComputeCandidate{}) {
			t.Fatal("changed delete target accepted")
		}
	}
}
