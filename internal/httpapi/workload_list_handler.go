package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

// WorkloadListAuthorizer must consult the current policy authority for every
// page and item. A directory grant or a cursor alone is never authorization.
type WorkloadListAuthorizer interface {
	AuthorizeListProjects(context.Context, WorkloadPrincipal) ([]string, error)
	AuthorizeListItem(context.Context, WorkloadPrincipal, postgres.WorkloadListItem) error
}
type WorkloadListRepository interface {
	ListWorkloads(context.Context, postgres.WorkloadListParams) (postgres.WorkloadListPage, error)
}
type WorkloadListDependencies struct {
	Authenticator WorkloadAuthenticator
	Authorizer    WorkloadListAuthorizer
	Repository    WorkloadListRepository
	CursorKey     []byte
}

type workloadListHandler struct {
	auth   WorkloadAuthenticator
	policy WorkloadListAuthorizer
	repo   WorkloadListRepository
	codec  *workloadListCursorCodec
}
type workloadListItemResponse struct {
	WorkloadID         string    `json:"workload_id"`
	ProjectID          string    `json:"project_id"`
	DesiredGeneration  int64     `json:"desired_generation"`
	Version            int64     `json:"version"`
	DesiredState       string    `json:"desired_state"`
	ObservedPhase      string    `json:"observed_phase"`
	LatestAllocationID *string   `json:"latest_allocation_id"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// NewWorkloadListHandler prepares an independent, unmounted read-only handler.
// Its caller must supply a dedicated deployment-managed cursor key and policy.
func NewWorkloadListHandler(deps WorkloadListDependencies) (http.Handler, error) {
	for _, d := range []any{deps.Authenticator, deps.Authorizer, deps.Repository} {
		if missingProviderManagementDependency(d) {
			return nil, errors.New("Workload list requires explicit authentication, policy and repository")
		}
	}
	codec, err := newWorkloadListCursorCodec(deps.CursorKey)
	if err != nil {
		return nil, err
	}
	return &workloadListHandler{auth: deps.Authenticator, policy: deps.Authorizer, repo: deps.Repository, codec: codec}, nil
}
func copyListPrincipal(p WorkloadPrincipal) WorkloadPrincipal {
	p.ProjectIDs = append([]string(nil), p.ProjectIDs...)
	return p
}
func (h *workloadListHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fail := func(status int, code, msg string) { writeWorkloadAPIError(w, status, code, msg) }
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		fail(405, "METHOD_NOT_ALLOWED", "Only GET is supported")
		return
	}
	if r.URL.Path != "/api/v1/workloads" {
		fail(404, "WORKLOAD_NOT_FOUND", "The requested resource was not found")
		return
	}
	principal, err := h.auth.Authenticate(r.Context(), r)
	if err != nil || !validWorkloadListCursorID(principal.TenantID) || !validWorkloadListCursorID(principal.Subject) || !validWorkloadListCursorID(principal.Service) {
		fail(401, "UNAUTHENTICATED", "A valid service identity is required")
		return
	}
	query, err := parseWorkloadListQuery(r.URL.RawQuery)
	if err != nil {
		fail(400, "INVALID_LIST_QUERY", "The Workload list query is invalid")
		return
	}
	projects, err := h.policy.AuthorizeListProjects(r.Context(), copyListPrincipal(principal))
	if err != nil {
		fail(403, "WORKLOAD_LIST_DENIED", "The Workload list is not authorized")
		return
	}
	effective, err := effectiveWorkloadListPrincipal(principal, projects)
	if err != nil {
		fail(403, "WORKLOAD_LIST_DENIED", "The Workload list is not authorized")
		return
	}
	now := time.Now().UTC()
	params := postgres.WorkloadListParams{TenantID: effective.TenantID, ProjectIDs: append([]string(nil), effective.ProjectIDs...), Limit: query.Limit}
	if query.Cursor != "" {
		pos, err := h.codec.decode(effective, query.Cursor, now)
		if err != nil {
			fail(400, "INVALID_LIST_CURSOR", "The Workload list cursor is invalid")
			return
		}
		params.After = &postgres.WorkloadListPosition{CreatedAt: pos.CreatedAt, WorkloadID: pos.WorkloadID}
	}
	page, err := h.repo.ListWorkloads(r.Context(), params)
	bad := func() { fail(500, "WORKLOAD_LIST_FAILED", "The Workload list could not be read") }
	if err != nil || len(page.Items) > query.Limit {
		bad()
		return
	}
	items := make([]workloadListItemResponse, 0, len(page.Items))
	seen := make(map[string]bool, len(page.Items))
	allowed := make(map[string]bool, len(effective.ProjectIDs))
	for _, p := range effective.ProjectIDs {
		allowed[p] = true
	}
	var previous *postgres.WorkloadListPosition
	if params.After != nil {
		v := *params.After
		previous = &v
	}
	for _, item := range page.Items {
		pos := workloadListPosition{CreatedAt: item.CreatedAt, WorkloadID: item.WorkloadID}
		if item.TenantID != effective.TenantID || !allowed[item.ProjectID] || seen[item.WorkloadID] || !validWorkloadListPosition(pos, now) || item.UpdatedAt.IsZero() || item.DesiredGeneration < 1 || item.Version < 1 || (previous != nil && !(item.CreatedAt.Before(previous.CreatedAt) || (item.CreatedAt.Equal(previous.CreatedAt) && item.WorkloadID > previous.WorkloadID))) {
			bad()
			return
		}
		if err := h.policy.AuthorizeListItem(r.Context(), copyListPrincipal(effective), item); err != nil {
			fail(403, "WORKLOAD_LIST_DENIED", "The Workload list is not authorized")
			return
		}
		seen[item.WorkloadID] = true
		previous = &postgres.WorkloadListPosition{CreatedAt: item.CreatedAt, WorkloadID: item.WorkloadID}
		var allocation *string
		if item.LatestAllocationID.Valid {
			v := item.LatestAllocationID.String
			allocation = &v
		}
		items = append(items, workloadListItemResponse{WorkloadID: item.WorkloadID, ProjectID: item.ProjectID, DesiredGeneration: item.DesiredGeneration, Version: item.Version, DesiredState: item.DesiredState, ObservedPhase: item.ObservedPhase, LatestAllocationID: allocation, CreatedAt: item.CreatedAt.UTC(), UpdatedAt: item.UpdatedAt.UTC()})
	}
	var next *string
	if page.Next != nil {
		if len(items) != query.Limit || previous == nil || page.Next.WorkloadID != previous.WorkloadID || !page.Next.CreatedAt.Equal(previous.CreatedAt) {
			bad()
			return
		}
		token, err := h.codec.encode(effective, workloadListPosition{CreatedAt: page.Next.CreatedAt, WorkloadID: page.Next.WorkloadID}, time.Now().UTC())
		if err != nil {
			bad()
			return
		}
		next = &token
	}
	if r.Context().Err() != nil {
		bad()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(struct {
		Items []workloadListItemResponse `json:"items"`
		Next  *string                    `json:"next_cursor"`
	}{Items: items, Next: next})
}
