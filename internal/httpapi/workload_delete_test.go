package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
)

type testWorkloadDeleteAuthorizer struct {
	err         error
	calls       int
	last        WorkloadDeleteRequest
	digest      string
	correlation string
}

func (a *testWorkloadDeleteAuthorizer) AuthorizeDelete(ctx context.Context, _ WorkloadPrincipal, request WorkloadDeleteRequest, digest string) error {
	a.calls++
	a.last, a.digest = request, digest
	a.correlation, _ = WorkloadAuthorizationCorrelation(ctx)
	return a.err
}

type testWorkloadDeleteRepository struct {
	target                   postgres.WorkloadDeleteTarget
	readErr, acceptErr       error
	reads, writes            int
	lastTenant, lastWorkload string
	params                   postgres.AcceptWorkloadDeleteParams
	accepted                 operation.Operation
}

func (r *testWorkloadDeleteRepository) GetWorkloadDeleteTarget(_ context.Context, tenant, workload string) (postgres.WorkloadDeleteTarget, error) {
	r.reads++
	r.lastTenant, r.lastWorkload = tenant, workload
	return r.target, r.readErr
}

func (r *testWorkloadDeleteRepository) AcceptWorkloadDelete(_ context.Context, p postgres.AcceptWorkloadDeleteParams) (operation.Operation, bool, error) {
	r.writes++
	r.params = p
	if r.acceptErr != nil {
		return operation.Operation{}, false, r.acceptErr
	}
	created := r.accepted.ID == ""
	if created {
		r.accepted = p.Operation
	}
	return r.accepted, created, nil
}

func newDeleteFixture() (WorkloadPrincipal, *testWorkloadDeleteAuthorizer, *testWorkloadDeleteRepository) {
	principal, _, _, _ := newAcceptanceFixture()
	return principal, &testWorkloadDeleteAuthorizer{}, &testWorkloadDeleteRepository{target: postgres.WorkloadDeleteTarget{
		TenantID: principal.TenantID, WorkloadID: "workload-stable", SourceGeneration: 1,
		Scope: postgres.WorkloadDeleteScope{ProjectID: "project-001", OwnerService: "agent-runtime", OwnerResourceType: "run", OwnerResourceID: "run-001"},
		Create: operation.Operation{ID: "create-001", TenantID: principal.TenantID, WorkloadID: "workload-stable", AllocationID: "allocation-001",
			ProviderID: "provider-001", IdempotencyKey: "key-create", RequestDigest: "sha256:" + strings.Repeat("a", 64),
			Generation: 1, Version: 6, Kind: operation.Create, Status: operation.Succeeded,
			ProviderResourceID: "tenant-a/job-001", ProviderResourceUID: "uid-001"},
	}}
}

func newDeleteTestHandler(t *testing.T, principal WorkloadPrincipal, authErr error, authorizer *testWorkloadDeleteAuthorizer, repo *testWorkloadDeleteRepository) http.Handler {
	t.Helper()
	h, err := NewWorkloadDeleteHandler(WorkloadDeleteDependencies{
		Authenticator: testPrincipalAuthenticator{principal: principal, err: authErr},
		Authorizer:    authorizer, Repository: repo, IDs: &sequentialWorkloadIDs{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func performDelete(h http.Handler, path, body, key string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodDelete, path, strings.NewReader(body))
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func deletePermitBody(ref string) string {
	return `{"authorization":{"guard_operation_id":"guard-001","permit_ref":"` + ref + `","action_hash":"sha256:` + strings.Repeat("b", 64) + `","audience":"compute-control-panel"}}`
}

func TestWorkloadDeleteUsesDurableScopeAndReauthorizesReplay(t *testing.T) {
	principal, a, r := newDeleteFixture()
	h := newDeleteTestHandler(t, principal, nil, a, r)
	const path = "/api/v1/workloads/workload-stable"
	first := performDelete(h, path, deletePermitBody("permit-first"), "delete-key")
	if first.Code != 202 || first.Header().Get("Location") != path || first.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("delete: %d %s", first.Code, first.Body)
	}
	var accepted workloadDeleteAcceptedResponse
	if err := json.Unmarshal(first.Body.Bytes(), &accepted); err != nil || accepted.DesiredState != "DELETE_REQUESTED" ||
		accepted.DesiredGeneration != 2 || accepted.ComputeOperationID != r.params.Operation.ID || accepted.StatusURL != path {
		t.Fatalf("accepted %+v err=%v", accepted, err)
	}
	if a.calls != 1 || r.reads != 1 || r.writes != 1 || r.lastTenant != principal.TenantID || r.lastWorkload != "workload-stable" ||
		a.last.OwnerRef.ResourceID != "run-001" || a.last.ProjectID != "project-001" || a.last.Kind != operation.Delete || a.last.DesiredGeneration != 2 ||
		a.last.Authorization.PermitRef != "permit-first" || !workloadintent.ValidDigest(a.digest) {
		t.Fatalf("auth scope %+v digest=%s", a.last, a.digest)
	}
	p := r.params
	if a.correlation == "" || a.correlation != p.Operation.IdempotencyKey {
		t.Fatal("delete authorizer correlation must match persisted operation")
	}
	if p.Scope != r.target.Scope || p.CreateOperationID != r.target.Create.ID || p.Operation.TargetResourceUID != "uid-001" ||
		p.Operation.TargetResourceID != "tenant-a/job-001" || p.Operation.ProviderID != "provider-001" || p.Operation.AllocationID != "" ||
		p.Operation.Generation != 2 || p.Operation.Kind != operation.Delete || p.Operation.Status != operation.Pending ||
		p.Operation.IdempotencyKey == postgres.CreateOperationIdempotencyKey(principal.TenantID, "delete-key") {
		t.Fatalf("provider params %+v", p)
	}
	if strings.Contains(first.Body.String(), "uid-001") || strings.Contains(first.Body.String(), "permit-first") || strings.Contains(first.Body.String(), "provider-001") {
		t.Fatal("private target leaked")
	}
	digest := a.digest
	a.err = errors.New("permit revoked")
	denied := performDelete(h, path, deletePermitBody("permit-revoked"), "delete-key")
	if denied.Code != 403 || r.writes != 1 {
		t.Fatalf("revoked replay %d writes=%d", denied.Code, r.writes)
	}
	a.err = nil
	replayed := performDelete(h, path, deletePermitBody("permit-refreshed"), "delete-key")
	if replayed.Code != 202 || replayed.Body.String() != first.Body.String() || a.calls != 3 || a.digest != digest || a.correlation != p.Operation.IdempotencyKey ||
		r.params.Operation.RequestDigest != p.Operation.RequestDigest || r.params.Operation.IdempotencyKey != p.Operation.IdempotencyKey {
		t.Fatalf("replay %d %s digest=%s", replayed.Code, replayed.Body, a.digest)
	}
}

func TestWorkloadDeleteRejectsInvalidInputsAndScopeBeforeMutation(t *testing.T) {
	for _, tc := range []struct {
		name, body, key          string
		change                   func(*WorkloadPrincipal, *testWorkloadDeleteAuthorizer, *testWorkloadDeleteRepository)
		authErr                  error
		status, reads, authCalls int
	}{
		{name: "no authentication", key: "key", authErr: errors.New("invalid TLS"), status: 401},
		{name: "missing key", status: 400},
		{name: "target injection", key: "key", body: `{"target_resource_uid":"attacker"}`, status: 400},
		{name: "tenant injection", key: "key", body: `{"tenant_id":"other"}`, status: 400},
		{name: "duplicate auth", key: "key", body: `{"authorization":{},"authorization":{}}`, status: 400},
		{name: "null auth", key: "key", body: `{"authorization":null}`, status: 400},
		{name: "authorization case alias", key: "key", body: strings.Replace(deletePermitBody("permit"), `"authorization"`, `"AUTHORIZATION"`, 1), status: 400},
		{name: "permit field case alias", key: "key", body: strings.Replace(deletePermitBody("permit"), `"permit_ref"`, `"PERMIT_REF"`, 1), status: 400},
		{name: "conflicting permit case alias", key: "key", body: strings.Replace(deletePermitBody("permit"), `"permit_ref":"permit"`, `"permit_ref":"permit","PERMIT_REF":"other"`, 1), status: 400},
		{name: "bad audience", key: "key", body: strings.Replace(deletePermitBody("permit"), "compute-control-panel", "other", 1), status: 400},
		{name: "oversized", key: "key", body: strings.Repeat(" ", maxWorkloadDeleteBody+1), status: 400},
		{name: "missing workload", key: "key", status: 404, reads: 1, change: func(_ *WorkloadPrincipal, _ *testWorkloadDeleteAuthorizer, r *testWorkloadDeleteRepository) {
			r.readErr = sql.ErrNoRows
		}},
		{name: "foreign tenant", key: "key", status: 404, reads: 1, change: func(_ *WorkloadPrincipal, _ *testWorkloadDeleteAuthorizer, r *testWorkloadDeleteRepository) {
			r.target.TenantID = "other"
		}},
		{name: "foreign project", key: "key", status: 404, reads: 1, change: func(_ *WorkloadPrincipal, _ *testWorkloadDeleteAuthorizer, r *testWorkloadDeleteRepository) {
			r.target.Scope.ProjectID = "other"
		}},
		{name: "foreign owner service", key: "key", status: 404, reads: 1, change: func(_ *WorkloadPrincipal, _ *testWorkloadDeleteAuthorizer, r *testWorkloadDeleteRepository) {
			r.target.Scope.OwnerService = "sandbox-provider"
			r.target.Scope.OwnerResourceType = "sandbox-claim"
		}},
		{name: "authorization denied", key: "key", status: 403, reads: 1, authCalls: 1, change: func(_ *WorkloadPrincipal, a *testWorkloadDeleteAuthorizer, _ *testWorkloadDeleteRepository) {
			a.err = errors.New("policy denied")
		}},
		{name: "unresolved create", key: "key", status: 409, reads: 1, authCalls: 1, change: func(_ *WorkloadPrincipal, _ *testWorkloadDeleteAuthorizer, r *testWorkloadDeleteRepository) {
			r.target.Create = operation.Operation{}
		}},
		{name: "wrong create scope", key: "key", status: 409, reads: 1, authCalls: 1, change: func(_ *WorkloadPrincipal, _ *testWorkloadDeleteAuthorizer, r *testWorkloadDeleteRepository) {
			r.target.Create.TenantID = "other"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, a, r := newDeleteFixture()
			if tc.change != nil {
				tc.change(&p, a, r)
			}
			got := performDelete(newDeleteTestHandler(t, p, tc.authErr, a, r), "/api/v1/workloads/workload-stable", tc.body, tc.key)
			if got.Code != tc.status || r.reads != tc.reads || a.calls != tc.authCalls || r.writes != 0 {
				t.Fatalf("status %d reads=%d auth=%d writes=%d body=%s", got.Code, r.reads, a.calls, r.writes, got.Body)
			}
		})
	}
}

func TestWorkloadDeleteMapsTransactionFences(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{postgres.ErrDeleteScopeChanged, 404, "WORKLOAD_NOT_FOUND"},
		{postgres.ErrIdempotencyConflict, 409, "IDEMPOTENCY_KEY_REUSED"},
		{operation.ErrObservation, 409, "WORKLOAD_DELETE_CONFLICT"},
		{operation.ErrStale, 409, "WORKLOAD_DELETE_CONFLICT"},
		{postgres.ErrAcceptanceIncomplete, 500, "WORKLOAD_DELETE_FAILED"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			p, a, r := newDeleteFixture()
			r.acceptErr = tc.err
			got := performDelete(newDeleteTestHandler(t, p, nil, a, r), "/api/v1/workloads/workload-stable", "", "key")
			if got.Code != tc.status || !strings.Contains(got.Body.String(), tc.code) || r.writes != 1 || a.calls != 1 {
				t.Fatalf("status %d body=%s", got.Code, got.Body)
			}
		})
	}
}

func TestWorkloadDeleteRequiresDependenciesAndIsNotMountedByDefault(t *testing.T) {
	if _, err := NewWorkloadDeleteHandler(WorkloadDeleteDependencies{}); err == nil {
		t.Fatal("missing dependencies accepted")
	}
	p, a, r := newDeleteFixture()
	h := newDeleteTestHandler(t, p, nil, a, r)
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/workloads/workload-stable", nil)
	req.Header.Add("Idempotency-Key", "one")
	req.Header.Add("Idempotency-Key", "two")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 400 || r.reads != 0 {
		t.Fatalf("duplicate key status=%d", rec.Code)
	}
}
