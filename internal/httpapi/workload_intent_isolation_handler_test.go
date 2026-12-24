package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
)

type workloadIntentTestAuthorizer func(context.Context, WorkloadPrincipal, workloadintent.WorkloadCreateRequest, string) error

func (f workloadIntentTestAuthorizer) AuthorizeCreate(ctx context.Context, p WorkloadPrincipal, r workloadintent.WorkloadCreateRequest, digest string) error {
	return f(ctx, p, r, digest)
}

type workloadIntentTestSelector func(context.Context, WorkloadPrincipal, workloadintent.WorkloadCreateRequest) (WorkloadProviderSelection, error)

func (f workloadIntentTestSelector) SelectProvider(ctx context.Context, p WorkloadPrincipal, r workloadintent.WorkloadCreateRequest) (WorkloadProviderSelection, error) {
	return f(ctx, p, r)
}

func TestWorkloadCreateAuthorizationAndSelectionCannotMutateAcceptedIntent(t *testing.T) {
	principal, _, selector, repo := newAcceptanceFixture()
	body := strings.Replace(validCreateBody(), `"compute_profile_ref":`,
		`"authorization":{"guard_operation_id":"guard-001","permit_ref":"original","action_hash":"sha256:`+strings.Repeat("a", 64)+`","audience":"compute-control-panel"}, "compute_profile_ref":`, 1)
	_, expectedBody, expectedDigest, err := postgres.DecodeWorkloadCreate([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	auth := workloadIntentTestAuthorizer(func(_ context.Context, p WorkloadPrincipal, r workloadintent.WorkloadCreateRequest, digest string) error {
		if digest != expectedDigest || r.Authorization == nil || r.Authorization.PermitRef != "original" {
			t.Fatal("authorizer did not receive original intent")
		}
		p.ProjectIDs[0] = "auth-mutated"
		r.ComputeProfileRef.Revision = "auth-mutated"
		r.Constraints.PoolSelector["capability"] = "auth-mutated"
		r.Authorization.PermitRef = "auth-mutated"
		return nil
	})
	selectProvider := workloadIntentTestSelector(func(_ context.Context, p WorkloadPrincipal, r workloadintent.WorkloadCreateRequest) (WorkloadProviderSelection, error) {
		if p.ProjectIDs[0] != "project-001" || r.ComputeProfileRef.Revision != "3" ||
			r.Constraints.PoolSelector["capability"] != "gpu.h100" || r.Authorization != nil {
			t.Fatal("selection received mutated or confidential authorization state")
		}
		p.ProjectIDs[0] = "selector-mutated"
		r.ComputeProfileRef.Revision = "selector-mutated"
		r.Constraints.PoolSelector["capability"] = "selector-mutated"
		return selector.selection, nil
	})
	h, err := NewWorkloadCreateHandler(WorkloadCreateDependencies{
		Authenticator:    testPrincipalAuthenticator{principal: principal},
		Authorizer:       auth,
		ProviderSelector: selectProvider,
		Repository:       repo,
		IDs:              &sequentialWorkloadIDs{},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := performCreate(h, body, "immutable-request")
	if rec.Code != http.StatusAccepted || repo.lookupCalls != 1 || repo.calls != 1 {
		t.Fatalf("acceptance status=%d lookup=%d writes=%d body=%s", rec.Code, repo.lookupCalls, repo.calls, rec.Body)
	}
	if principal.ProjectIDs[0] != "project-001" ||
		repo.lookupParams.ComputeProfileRevision != "3" || repo.params.Workload.ComputeProfileRevision != "3" ||
		repo.lookupParams.RequestDigest != expectedDigest || repo.params.Workload.RequestDigest != expectedDigest ||
		string(repo.params.Workload.NormalizedRequest) != string(expectedBody) {
		t.Fatal("accepted intent diverged from original validated digest")
	}
}
