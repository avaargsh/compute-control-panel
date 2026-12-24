package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

const workloadReadRoutePrefix = "/api/v1/workloads/"

type WorkloadReadAuthorizer interface {
	AuthorizeRead(context.Context, WorkloadPrincipal, postgres.Workload) error
}

type WorkloadReadRepository interface {
	GetWorkloadDetails(context.Context, string, string) (postgres.WorkloadDetails, error)
}

// WorkloadReadObserver is opt-in for the native operator path. It must
// read only the already-authorized durable task and expose bounded status.
type WorkloadReadObserver interface {
	ObserveWorkload(context.Context, postgres.WorkloadDetails) (provider.NativeWorkloadObservation, error)
}

type WorkloadReadDependencies struct {
	Authenticator WorkloadAuthenticator
	Authorizer    WorkloadReadAuthorizer
	Repository    WorkloadReadRepository
	Observer      WorkloadReadObserver
}

type WorkloadReadHandler struct {
	deps WorkloadReadDependencies
}

type workloadReadResponse struct {
	Workload          workloadReadWorkloadResponse        `json:"workload"`
	Allocations       []workloadReadAllocationResponse    `json:"allocations"`
	Operations        []workloadReadOperationResponse     `json:"operations"`
	HistoryTruncated  bool                                `json:"history_truncated"`
	NativeObservation *provider.NativeWorkloadObservation `json:"native_observation,omitempty"`
}

type workloadReadWorkloadResponse struct {
	WorkloadID         string  `json:"workload_id"`
	ProjectID          string  `json:"project_id"`
	DesiredGeneration  int64   `json:"desired_generation"`
	Version            int64   `json:"version"`
	DesiredState       string  `json:"desired_state"`
	ObservedPhase      string  `json:"observed_phase"`
	LatestAllocationID *string `json:"latest_allocation_id,omitempty"`
	CreatedAt          string  `json:"created_at"`
	UpdatedAt          string  `json:"updated_at"`
}

type workloadReadAllocationResponse struct {
	AllocationID      string `json:"allocation_id"`
	ProviderID        string `json:"provider_id"`
	PoolID            string `json:"pool_id"`
	DesiredGeneration int64  `json:"desired_generation"`
	Phase             string `json:"phase"`
	Version           int64  `json:"version"`
}

type workloadReadOperationResponse struct {
	OperationID       string           `json:"compute_operation_id"`
	AllocationID      string           `json:"allocation_id,omitempty"`
	ProviderID        string           `json:"provider_id"`
	Kind              operation.Kind   `json:"operation_kind"`
	DesiredGeneration uint64           `json:"desired_generation"`
	Version           uint64           `json:"version"`
	Status            operation.Status `json:"status"`
	CleanupRequired   bool             `json:"cleanup_required,omitempty"`
	ReconcileRequired bool             `json:"reconcile_required,omitempty"`
}

func NewWorkloadReadHandler(deps WorkloadReadDependencies) (http.Handler, error) {
	if deps.Authenticator == nil || deps.Authorizer == nil || deps.Repository == nil || (deps.Observer != nil && missingProviderManagementDependency(deps.Observer)) {
		return nil, errors.New("workload read handler requires authentication, authorization and repository dependencies")
	}
	return &WorkloadReadHandler{deps: deps}, nil
}

// NewWorkloadAPIHandler composes the independently testable create/read/delete
// handlers. The returned mux is still not mounted by the default service main:
// deployments must first configure verified mTLS, identity resolution,
// authorization and a production Provider selector.
func NewWorkloadAPIHandler(create WorkloadCreateDependencies, read WorkloadReadDependencies, remove WorkloadDeleteDependencies) (http.Handler, error) {
	createHandler, err := NewWorkloadCreateHandler(create)
	if err != nil {
		return nil, err
	}
	readHandler, err := NewWorkloadReadHandler(read)
	if err != nil {
		return nil, err
	}
	deleteHandler, err := NewWorkloadDeleteHandler(remove)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("/api/v1/workloads", createHandler)
	mux.Handle(workloadReadRoutePrefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			readHandler.ServeHTTP(w, r)
		case http.MethodDelete:
			deleteHandler.ServeHTTP(w, r)
		default:
			w.Header().Set("Allow", "GET, DELETE")
			writeWorkloadAPIError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Only GET and DELETE are supported")
		}
	}))
	return mux, nil
}

func (h *WorkloadReadHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeWorkloadAPIError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Only GET is supported")
		return
	}
	workloadID, ok := workloadIDFromReadPath(r.URL.Path)
	if !ok {
		writeWorkloadAPIError(w, http.StatusNotFound, "WORKLOAD_NOT_FOUND", "The requested Workload was not found")
		return
	}

	principal, err := h.deps.Authenticator.Authenticate(r.Context(), r)
	if err != nil || !validWorkloadPrincipal(principal) {
		writeWorkloadAPIError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "A valid service identity is required")
		return
	}

	details, err := h.deps.Repository.GetWorkloadDetails(r.Context(), principal.TenantID, workloadID)
	if errors.Is(err, sql.ErrNoRows) {
		writeWorkloadAPIError(w, http.StatusNotFound, "WORKLOAD_NOT_FOUND", "The requested Workload was not found")
		return
	}
	if err != nil {
		writeWorkloadAPIError(w, http.StatusInternalServerError, "WORKLOAD_READ_FAILED", "The Workload state could not be read")
		return
	}

	// The repository is tenant-scoped, but verify the returned identity before
	// authorizing or projecting the snapshot. Hide out-of-scope Workloads.
	if details.Workload.TenantID != principal.TenantID || details.Workload.WorkloadID != workloadID ||
		!projectAllowed(principal, details.Workload.ProjectID) {
		writeWorkloadAPIError(w, http.StatusNotFound, "WORKLOAD_NOT_FOUND", "The requested Workload was not found")
		return
	}
	if err := h.deps.Authorizer.AuthorizeRead(r.Context(), principal, details.Workload); err != nil {
		writeWorkloadAPIError(w, http.StatusForbidden, "WORKLOAD_READ_DENIED", "The requested Workload is not authorized for this service")
		return
	}

	var observed *provider.NativeWorkloadObservation
	if h.deps.Observer != nil {
		// Validate every durable child before starting a live external read.
		if !workloadReadChildrenMatch(details, principal.TenantID, workloadID) {
			writeWorkloadAPIError(w, http.StatusInternalServerError, "WORKLOAD_READ_FAILED", "The Workload state could not be read")
			return
		}
		// Keep the comparison snapshot independent of repository/observer
		// aliases, including changes to an operation without Workload version.
		details = cloneWorkloadDetails(details)
		snapshot := cloneWorkloadDetails(details)
		observationCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		value, err := h.deps.Observer.ObserveWorkload(observationCtx, snapshot)
		timedOut := observationCtx.Err() != nil
		cancel()
		if err != nil || timedOut || !value.Valid() {
			value = provider.UnknownNativeWorkloadObservation()
		}

		// Live reads are separate from the journal transaction. Resolve the
		// identity directory again, check current scope and re-read the exact
		// durable snapshot. Discard an observation if state changed mid-read.
		fresh, err := h.deps.Authenticator.Authenticate(r.Context(), r)
		if err != nil || !validWorkloadPrincipal(fresh) || fresh.Subject != principal.Subject ||
			fresh.TenantID != principal.TenantID || fresh.Service != principal.Service {
			writeWorkloadAPIError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "A valid service identity is required")
			return
		}
		current, err := h.deps.Repository.GetWorkloadDetails(r.Context(), fresh.TenantID, workloadID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (current.Workload.TenantID != fresh.TenantID || current.Workload.WorkloadID != workloadID || !projectAllowed(fresh, current.Workload.ProjectID))) {
			writeWorkloadAPIError(w, http.StatusNotFound, "WORKLOAD_NOT_FOUND", "The requested Workload was not found")
			return
		}
		if err != nil || !workloadReadChildrenMatch(current, fresh.TenantID, workloadID) {
			writeWorkloadAPIError(w, http.StatusInternalServerError, "WORKLOAD_READ_FAILED", "The Workload state could not be read")
			return
		}
		if h.deps.Authorizer.AuthorizeRead(r.Context(), fresh, current.Workload) != nil {
			writeWorkloadAPIError(w, http.StatusForbidden, "WORKLOAD_READ_DENIED", "The requested Workload is not authorized for this service")
			return
		}
		if !reflect.DeepEqual(details, current) {
			value = provider.UnknownNativeWorkloadObservation()
		}
		details, principal, observed = current, fresh, &value
	}

	allocations := make([]workloadReadAllocationResponse, 0, len(details.Allocations))
	for _, allocation := range details.Allocations {
		if allocation.TenantID != principal.TenantID || allocation.WorkloadID != workloadID {
			writeWorkloadAPIError(w, http.StatusInternalServerError, "WORKLOAD_READ_FAILED", "The Workload state could not be read")
			return
		}
		allocations = append(allocations, workloadReadAllocationResponse{
			AllocationID:      allocation.AllocationID,
			ProviderID:        allocation.ProviderID,
			PoolID:            allocation.PoolID,
			DesiredGeneration: allocation.DesiredGeneration,
			Phase:             allocation.Phase,
			Version:           allocation.Version,
		})
	}
	operations := make([]workloadReadOperationResponse, 0, len(details.Operations))
	for _, item := range details.Operations {
		if item.TenantID != principal.TenantID || item.WorkloadID != workloadID {
			writeWorkloadAPIError(w, http.StatusInternalServerError, "WORKLOAD_READ_FAILED", "The Workload state could not be read")
			return
		}
		operations = append(operations, workloadReadOperationResponse{
			OperationID:       item.ID,
			AllocationID:      item.AllocationID,
			ProviderID:        item.ProviderID,
			Kind:              item.Kind,
			DesiredGeneration: item.Generation,
			Version:           item.Version,
			Status:            item.Status,
			CleanupRequired:   item.CleanupRequired,
			ReconcileRequired: item.ReconcileRequired,
		})
	}
	var latestAllocationID *string
	if details.Workload.LatestAllocationID.Valid {
		value := details.Workload.LatestAllocationID.String
		latestAllocationID = &value
	}
	response := workloadReadResponse{
		Workload: workloadReadWorkloadResponse{
			WorkloadID:         details.Workload.WorkloadID,
			ProjectID:          details.Workload.ProjectID,
			DesiredGeneration:  details.Workload.DesiredGeneration,
			Version:            details.Workload.Version,
			DesiredState:       details.Workload.DesiredState,
			ObservedPhase:      details.Workload.ObservedPhase,
			LatestAllocationID: latestAllocationID,
			CreatedAt:          details.Workload.CreatedAt.UTC().Format("2006-01-02T15:04:05.999999999Z07:00"),
			UpdatedAt:          details.Workload.UpdatedAt.UTC().Format("2006-01-02T15:04:05.999999999Z07:00"),
		},
		Allocations:       allocations,
		Operations:        operations,
		HistoryTruncated:  details.HistoryTruncated,
		NativeObservation: observed,
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(response)
}

func cloneWorkloadDetails(d postgres.WorkloadDetails) postgres.WorkloadDetails {
	if d.Allocations != nil {
		d.Allocations = append(make([]postgres.Allocation, 0, len(d.Allocations)), d.Allocations...)
	}
	if d.Operations != nil {
		d.Operations = append(make([]operation.Operation, 0, len(d.Operations)), d.Operations...)
	}
	return d
}

func workloadReadChildrenMatch(details postgres.WorkloadDetails, tenantID, workloadID string) bool {
	for _, a := range details.Allocations {
		if a.TenantID != tenantID || a.WorkloadID != workloadID {
			return false
		}
	}
	for _, o := range details.Operations {
		if o.TenantID != tenantID || o.WorkloadID != workloadID {
			return false
		}
	}
	return true
}

func workloadIDFromReadPath(path string) (string, bool) {
	if !strings.HasPrefix(path, workloadReadRoutePrefix) {
		return "", false
	}
	id := strings.TrimPrefix(path, workloadReadRoutePrefix)
	if id == "" || strings.Contains(id, "/") || strings.TrimSpace(id) != id || len(id) > 256 || id == "." || id == ".." {
		return "", false
	}
	return id, true
}
