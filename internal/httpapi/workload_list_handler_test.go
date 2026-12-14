package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

type listTestAuth struct {
	p   WorkloadPrincipal
	err error
}

func (a *listTestAuth) Authenticate(context.Context, *http.Request) (WorkloadPrincipal, error) {
	return a.p, a.err
}

type listTestPolicy struct {
	projects []string
	err      error
	denyItem bool
	calls    int
}

func (a *listTestPolicy) AuthorizeListProjects(context.Context, WorkloadPrincipal) ([]string, error) {
	a.calls++
	return a.projects, a.err
}
func (a *listTestPolicy) AuthorizeListItem(context.Context, WorkloadPrincipal, postgres.WorkloadListItem) error {
	if a.denyItem {
		return errors.New("private policy")
	}
	return nil
}

type listTestRepo struct {
	page   postgres.WorkloadListPage
	err    error
	params postgres.WorkloadListParams
	calls  int
}

func (r *listTestRepo) ListWorkloads(_ context.Context, p postgres.WorkloadListParams) (postgres.WorkloadListPage, error) {
	r.calls++
	r.params = p
	return r.page, r.err
}
func TestWorkloadListHandlerCandidate(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name, query, method string
		mutate              func(*listTestAuth, *listTestPolicy, *listTestRepo)
		status, calls       int
	}{
		{"success", "", "GET", nil, 200, 1},
		{"wrong method", "", "POST", nil, 405, 0},
		{"unauthenticated", "", "GET", func(a *listTestAuth, _ *listTestPolicy, _ *listTestRepo) { a.err = errors.New("private auth") }, 401, 0},
		{"tenant query", "?tenant_id=evil", "GET", nil, 400, 0},
		{"policy denied", "", "GET", func(_ *listTestAuth, p *listTestPolicy, _ *listTestRepo) { p.err = errors.New("private policy") }, 403, 0},
		{"out of scope grant", "", "GET", func(_ *listTestAuth, p *listTestPolicy, _ *listTestRepo) { p.projects = []string{"evil"} }, 403, 0},
		{"bad cursor", "?cursor=bad", "GET", nil, 400, 0},
		{"foreign row", "", "GET", func(_ *listTestAuth, _ *listTestPolicy, r *listTestRepo) { r.page.Items[0].TenantID = "foreign" }, 500, 1},
		{"denied row", "", "GET", func(_ *listTestAuth, p *listTestPolicy, _ *listTestRepo) { p.denyItem = true }, 403, 1},
		{"repository error", "", "GET", func(_ *listTestAuth, _ *listTestPolicy, r *listTestRepo) { r.err = errors.New("private db") }, 500, 1},
		{"empty page", "", "GET", func(_ *listTestAuth, _ *listTestPolicy, r *listTestRepo) { r.page.Items = nil }, 200, 1},
		{"invalid next", "", "GET", func(_ *listTestAuth, _ *listTestPolicy, r *listTestRepo) {
			r.page.Next = &postgres.WorkloadListPosition{CreatedAt: now.Add(-time.Minute), WorkloadID: "a"}
		}, 500, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &listTestAuth{p: WorkloadPrincipal{TenantID: "t", Subject: "s", Service: "svc", ProjectIDs: []string{"p1", "p2"}}}
			p := &listTestPolicy{projects: []string{"p1"}}
			r := &listTestRepo{page: postgres.WorkloadListPage{Items: []postgres.WorkloadListItem{{WorkloadID: "a", TenantID: "t", ProjectID: "p1", DesiredGeneration: 1, Version: 9007199254740993, DesiredState: "ACTIVE", ObservedPhase: "ACCEPTED", CreatedAt: now.Add(-time.Minute), UpdatedAt: now}}}}
			if tc.mutate != nil {
				tc.mutate(a, p, r)
			}
			h, err := NewWorkloadListHandler(WorkloadListDependencies{Authenticator: a, Authorizer: p, Repository: r, CursorKey: bytes.Repeat([]byte{1}, 32)})
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(tc.method, "/api/v1/workloads"+tc.query, nil))
			if w.Code != tc.status || r.calls != tc.calls {
				t.Fatalf("status=%d calls=%d body=%s", w.Code, r.calls, w.Body.String())
			}
			if strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), "foreign") {
				t.Fatal("leaked internals")
			}
			if tc.status == 200 {
				if !reflect.DeepEqual(r.params.ProjectIDs, []string{"p1"}) || r.params.TenantID != "t" || w.Header().Get("Cache-Control") != "no-store" {
					t.Fatal("wrong scope or headers")
				}
				if tc.name == "empty page" {
					if !strings.Contains(w.Body.String(), `"items":[]`) {
						t.Fatal(w.Body.String())
					}
				} else {
					if !strings.Contains(w.Body.String(), `"latest_allocation_id":null`) || !strings.Contains(w.Body.String(), `9007199254740993`) {
						t.Fatal(w.Body.String())
					}
				}
				if !strings.Contains(w.Body.String(), `"next_cursor":null`) {
					t.Fatal(w.Body.String())
				}
			}
		})
	}
	t.Run("cursor binds effective grants and reauthorizes", func(t *testing.T) {
		a := &listTestAuth{p: WorkloadPrincipal{TenantID: "t", Subject: "s", Service: "svc", ProjectIDs: []string{"p1", "p2"}}}
		p := &listTestPolicy{projects: []string{"p1"}}
		r := &listTestRepo{page: postgres.WorkloadListPage{Items: []postgres.WorkloadListItem{{WorkloadID: "a", TenantID: "t", ProjectID: "p1", DesiredGeneration: 1, Version: 1, DesiredState: "ACTIVE", ObservedPhase: "ACCEPTED", CreatedAt: now.Add(-time.Minute), UpdatedAt: now}}, Next: &postgres.WorkloadListPosition{CreatedAt: now.Add(-time.Minute), WorkloadID: "a"}}}
		h, err := NewWorkloadListHandler(WorkloadListDependencies{Authenticator: a, Authorizer: p, Repository: r, CursorKey: bytes.Repeat([]byte{1}, 32)})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/workloads?limit=1", nil))
		var v struct {
			Next string `json:"next_cursor"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil || v.Next == "" {
			t.Fatalf("first: %d %s", w.Code, w.Body.String())
		}
		p.projects = []string{"p2"}
		w = httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/workloads?cursor="+url.QueryEscape(v.Next), nil))
		if w.Code != 400 || r.calls != 1 || p.calls < 2 {
			t.Fatalf("scope drift: %d %d %d", w.Code, r.calls, p.calls)
		}
	})
}
