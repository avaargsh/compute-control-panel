package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

type referenceTestAuth struct {
	principal WorkloadPrincipal
	calls     int
	revoke    bool
	deny      bool
}

func (a *referenceTestAuth) Authenticate(context.Context, *http.Request) (WorkloadPrincipal, error) {
	a.calls++
	if a.revoke && a.calls > 1 {
		return WorkloadPrincipal{}, errors.New("revoked")
	}
	return a.principal, nil
}
func (a *referenceTestAuth) AuthorizeObservationRead(context.Context, WorkloadPrincipal) error {
	if a.deny {
		return errors.New("denied")
	}
	return nil
}

type referenceTestReader struct {
	calls            int
	summary          gpuobservation.NodeReferenceSummary
	err              error
	tenant, resource string
	projects         []string
}

func (r *referenceTestReader) Read(_ context.Context, tenant string, projects []string, resource string) (gpuobservation.NodeReferenceSummary, error) {
	r.calls++
	r.tenant = tenant
	r.resource = resource
	r.projects = append([]string(nil), projects...)
	return r.summary, r.err
}
func TestGPUReferenceReadBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
		change             func(*referenceTestAuth, *referenceTestReader)
		want, calls        int
		body               string
	}{
		{"matched", "GET", "/api/v1/gpu-references", nil, 200, 1, `"same_resource_plugin_references":1`},
		{"wrong tenant", "GET", "/api/v1/gpu-references", func(a *referenceTestAuth, _ *referenceTestReader) { a.principal.TenantID = "other" }, 403, 0, ""},
		{"wrong project", "GET", "/api/v1/gpu-references", func(a *referenceTestAuth, _ *referenceTestReader) { a.principal.ProjectIDs = []string{"other"} }, 403, 0, ""},
		{"anonymous", "GET", "/api/v1/gpu-references", func(a *referenceTestAuth, _ *referenceTestReader) { a.principal = WorkloadPrincipal{} }, 401, 0, ""},
		{"denied", "GET", "/api/v1/gpu-references", func(a *referenceTestAuth, _ *referenceTestReader) { a.deny = true }, 403, 0, ""},
		{"revoked while reading", "GET", "/api/v1/gpu-references", func(a *referenceTestAuth, _ *referenceTestReader) { a.revoke = true }, 401, 1, ""},
		{"scope injection", "GET", "/api/v1/gpu-references?project=other", nil, 400, 0, ""},
		{"mutation", "POST", "/api/v1/gpu-references", nil, 405, 0, ""},
		{"wrong path", "GET", "/api/v1/observations", nil, 404, 0, ""},
		{"upstream failure", "GET", "/api/v1/gpu-references", func(_ *referenceTestAuth, r *referenceTestReader) { r.err = errors.New("private-source-error") }, 502, 1, ""},
		{"unknown", "GET", "/api/v1/gpu-references", func(_ *referenceTestAuth, r *referenceTestReader) {
			r.summary = gpuobservation.NodeReferenceSummary{State: gpuobservation.ReferencesUnknown}
		}, 200, 1, `"state":"UNKNOWN"`},
		{"unknown with counts", "GET", "/api/v1/gpu-references", func(_ *referenceTestAuth, r *referenceTestReader) { r.summary.State = gpuobservation.ReferencesUnknown }, 502, 1, ""},
		{"zero matched", "GET", "/api/v1/gpu-references", func(_ *referenceTestAuth, r *referenceTestReader) {
			r.summary.Counts = &gpuobservation.NodeReferenceCounts{}
		}, 502, 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &referenceTestAuth{principal: WorkloadPrincipal{TenantID: "tenant-a", Subject: "admin", Service: "console", ProjectIDs: []string{"project-a", "other"}}}
			r := &referenceTestReader{summary: gpuobservation.NodeReferenceSummary{State: gpuobservation.ReferencesMatched, Counts: &gpuobservation.NodeReferenceCounts{SameResourcePluginReferences: 1}}}
			if tc.change != nil {
				tc.change(a, r)
			}
			h, err := NewGPUReferenceReadHandler(GPUReferenceReadDependencies{Authenticator: a, Authorizer: a, Reader: r, TenantID: "tenant-a", ProjectID: "project-a", ResourceName: "nvidia.com/gpu"})
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != tc.want || r.calls != tc.calls || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status=%d calls=%d body=%s", w.Code, r.calls, w.Body.String())
			}
			if tc.body != "" && !strings.Contains(w.Body.String(), tc.body) {
				t.Fatalf("missing response: %s", w.Body.String())
			}
			if strings.Contains(w.Body.String(), "private-source-error") || strings.Contains(w.Body.String(), "tenant-a") || strings.Contains(w.Body.String(), "project-a") || ((tc.want != 200 || tc.name == "unknown") && strings.Contains(w.Body.String(), "counts")) {
				t.Fatalf("unsafe response: %s", w.Body.String())
			}
			if tc.calls == 1 && (r.tenant != "tenant-a" || r.resource != "nvidia.com/gpu" || len(r.projects) != 1 || r.projects[0] != "project-a") {
				t.Fatalf("wrong reader binding: %+v", r)
			}
		})
	}
}
