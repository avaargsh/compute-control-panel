package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

type scopeRegressionAuthenticator struct{}

func (scopeRegressionAuthenticator) Authenticate(context.Context, *http.Request) (WorkloadPrincipal, error) {
	return WorkloadPrincipal{TenantID: "tenant-one", Subject: "spiffe://example.org/ns/runtime/sa/runtime", Service: "agent-runtime", ProjectIDs: []string{"project-one"}}, nil
}

type scopeRegressionRepository struct{ details postgres.WorkloadDetails }

func (r scopeRegressionRepository) GetWorkloadDetails(context.Context, string, string) (postgres.WorkloadDetails, error) {
	return r.details, nil
}

type scopeRegressionAuthorizer struct{ calls int }

func (a *scopeRegressionAuthorizer) AuthorizeRead(context.Context, WorkloadPrincipal, postgres.Workload) error {
	a.calls++
	return nil
}

func TestWorkloadReadRejectsInconsistentRepositoryScope(t *testing.T) {
	for _, tc := range []struct {
		name      string
		change    func(*postgres.WorkloadDetails)
		status    int
		authCalls int
		code      string
	}{
		{"consistent", func(*postgres.WorkloadDetails) {}, 200, 1, ""},
		{"workload tenant", func(d *postgres.WorkloadDetails) { d.Workload.TenantID = "other" }, 404, 0, "WORKLOAD_NOT_FOUND"},
		{"workload identity", func(d *postgres.WorkloadDetails) { d.Workload.WorkloadID = "other" }, 404, 0, "WORKLOAD_NOT_FOUND"},
		{"workload project", func(d *postgres.WorkloadDetails) { d.Workload.ProjectID = "other" }, 404, 0, "WORKLOAD_NOT_FOUND"},
		{"allocation tenant", func(d *postgres.WorkloadDetails) { d.Allocations[0].TenantID = "other" }, 500, 1, "WORKLOAD_READ_FAILED"},
		{"allocation workload", func(d *postgres.WorkloadDetails) { d.Allocations[0].WorkloadID = "other" }, 500, 1, "WORKLOAD_READ_FAILED"},
		{"operation tenant", func(d *postgres.WorkloadDetails) { d.Operations[0].TenantID = "other" }, 500, 1, "WORKLOAD_READ_FAILED"},
		{"operation workload", func(d *postgres.WorkloadDetails) { d.Operations[0].WorkloadID = "other" }, 500, 1, "WORKLOAD_READ_FAILED"},
		{"truncated history", func(d *postgres.WorkloadDetails) { d.HistoryTruncated = true }, 200, 1, ""},
		{"empty history", func(d *postgres.WorkloadDetails) { d.Allocations = nil; d.Operations = nil }, 200, 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			details := postgres.WorkloadDetails{Workload: postgres.Workload{TenantID: "tenant-one", WorkloadID: "work-one", ProjectID: "project-one", DesiredGeneration: 1, Version: 1, ObservedPhase: "ACCEPTED"}, Allocations: []postgres.Allocation{{TenantID: "tenant-one", WorkloadID: "work-one", AllocationID: "alloc-one"}}, Operations: []operation.Operation{{TenantID: "tenant-one", WorkloadID: "work-one", ID: "op-one"}}}
			tc.change(&details)
			authorizer := &scopeRegressionAuthorizer{}
			handler, err := NewWorkloadReadHandler(WorkloadReadDependencies{Authenticator: scopeRegressionAuthenticator{}, Authorizer: authorizer, Repository: scopeRegressionRepository{details}})
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/workloads/work-one", nil))
			if rec.Code != tc.status || authorizer.calls != tc.authCalls {
				t.Fatalf("status=%d auth calls=%d want %d/%d", rec.Code, authorizer.calls, tc.status, tc.authCalls)
			}
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("missing no-store")
			}
			if tc.code != "" {
				var body map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if body["code"] != tc.code || len(body) != 2 {
					t.Fatalf("unexpected error envelope: %v", body)
				}
			}
		})
	}
}
