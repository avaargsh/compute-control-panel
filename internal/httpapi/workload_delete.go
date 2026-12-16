package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

const maxWorkloadDeleteBody = 16 << 10

// WorkloadDeleteRequest is assembled by the server. Only Authorization
// may be supplied by the client; other fields come from durable state.
type WorkloadDeleteRequest struct {
	APIVersion        string                        `json:"api_version"`
	TenantID          string                        `json:"tenant_id"`
	ProjectID         string                        `json:"project_id"`
	OwnerRef          WorkloadOwnerRef              `json:"owner_ref"`
	WorkloadID        string                        `json:"workload_id"`
	DesiredGeneration uint64                        `json:"desired_generation"`
	Kind              operation.Kind                `json:"operation_kind"`
	Authorization     *WorkloadAuthorizationRequest `json:"authorization,omitempty"`
}

type WorkloadDeleteAuthorizer interface {
	// Enforce owner policy and any required Guard Permit for the canonical
	// DELETE request digest, including on every exact retry.
	// WorkloadAuthorizationCorrelation(ctx) exposes the stable CCP acceptance
	// correlation for a future recovery-aware Guard adapter.
	AuthorizeDelete(context.Context, WorkloadPrincipal, WorkloadDeleteRequest, string) error
}

type WorkloadDeleteRepository interface {
	GetWorkloadDeleteTarget(context.Context, string, string) (postgres.WorkloadDeleteTarget, error)
	AcceptWorkloadDelete(context.Context, postgres.AcceptWorkloadDeleteParams) (operation.Operation, bool, error)
}

type WorkloadDeleteDependencies struct {
	Authenticator WorkloadAuthenticator
	Authorizer    WorkloadDeleteAuthorizer
	Repository    WorkloadDeleteRepository
	IDs           WorkloadIDGenerator
}

type workloadDeleteHandler struct {
	deps WorkloadDeleteDependencies
}

func NewWorkloadDeleteHandler(deps WorkloadDeleteDependencies) (http.Handler, error) {
	if deps.Authenticator == nil || deps.Authorizer == nil || deps.Repository == nil {
		return nil, errors.New("workload delete handler requires authentication, authorization and repository dependencies")
	}
	if deps.IDs == nil {
		deps.IDs = cryptoWorkloadIDGenerator{}
	}
	return &workloadDeleteHandler{deps: deps}, nil
}

type workloadDeleteBody struct {
	Authorization *WorkloadAuthorizationRequest `json:"authorization,omitempty"`
}

func readWorkloadDeleteBody(w http.ResponseWriter, r *http.Request) (workloadDeleteBody, error) {
	if r.Body == nil {
		return workloadDeleteBody{}, nil
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWorkloadDeleteBody))
	if err != nil {
		return workloadDeleteBody{}, err
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return workloadDeleteBody{}, nil
	}
	if err := validateWorkloadJSONTokens(body); err != nil {
		return workloadDeleteBody{}, err
	}
	if err := validateExactWorkloadAuthorizationKeys(body); err != nil {
		return workloadDeleteBody{}, err
	}
	var request workloadDeleteBody
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return workloadDeleteBody{}, err
	}
	if err := validateWorkloadAuthorization(request.Authorization); err != nil {
		return workloadDeleteBody{}, err
	}
	return request, nil
}

func deleteRequestDigest(request WorkloadDeleteRequest) (string, error) {
	request.Authorization = nil
	normalized, err := json.Marshal(request)
	if err != nil {
		return "", err
	}
	return postgres.DigestRequest(normalized)
}

func deleteProviderDigest(requestDigest string, create operation.Operation) (string, error) {
	wire, err := json.Marshal(struct {
		RequestDigest     string         `json:"request_digest"`
		Generation        uint64         `json:"generation"`
		Kind              operation.Kind `json:"operation_kind"`
		CreateID          string         `json:"create_operation_id"`
		ProviderID        string         `json:"provider_id"`
		TargetResourceID  string         `json:"target_resource_id"`
		TargetResourceUID string         `json:"target_resource_uid"`
	}{requestDigest, create.Generation + 1, operation.Delete, create.ID, create.ProviderID,
		create.ProviderResourceID, create.ProviderResourceUID})
	if err != nil {
		return "", err
	}
	return postgres.DigestRequest(wire)
}

func stableDeleteOperationIdempotencyKey(tenantID, requestKey string) string {
	sum := sha256.Sum256([]byte(tenantID + "\x00" + requestKey + "\x00DELETE"))
	return "workload-delete:" + hex.EncodeToString(sum[:])
}

func (h *workloadDeleteHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		w.Header().Set("Allow", http.MethodDelete)
		writeWorkloadAPIError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Only DELETE is supported")
		return
	}
	principal, err := h.deps.Authenticator.Authenticate(r.Context(), r)
	if err != nil || !validWorkloadPrincipal(principal) {
		writeWorkloadAPIError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "A valid service identity is required")
		return
	}
	workloadID, ok := workloadIDFromReadPath(r.URL.Path)
	if !ok || strings.ContainsRune(workloadID, 0) {
		writeWorkloadDeleteNotFound(w)
		return
	}
	key, err := readIdempotencyKey(r)
	if err != nil {
		writeWorkloadAPIError(w, http.StatusBadRequest, "INVALID_IDEMPOTENCY_KEY", "A single non-empty Idempotency-Key header is required")
		return
	}
	body, err := readWorkloadDeleteBody(w, r)
	if err != nil {
		writeWorkloadAPIError(w, http.StatusBadRequest, "INVALID_WORKLOAD_DELETE", "Only an optional valid authorization object is supported")
		return
	}
	target, err := h.deps.Repository.GetWorkloadDeleteTarget(r.Context(), principal.TenantID, workloadID)
	if errors.Is(err, sql.ErrNoRows) {
		writeWorkloadDeleteNotFound(w)
		return
	}
	if err != nil {
		writeWorkloadAPIError(w, http.StatusInternalServerError, "WORKLOAD_READ_FAILED", "The Workload state could not be read")
		return
	}
	owner := WorkloadOwnerRef{Service: target.Scope.OwnerService, ResourceType: target.Scope.OwnerResourceType, ResourceID: target.Scope.OwnerResourceID}
	if target.TenantID != principal.TenantID || target.WorkloadID != workloadID ||
		!projectAllowed(principal, target.Scope.ProjectID) || !ownerMatchesPrincipal(principal, owner) {
		writeWorkloadDeleteNotFound(w)
		return
	}
	if target.SourceGeneration <= 0 || target.SourceGeneration == math.MaxInt64 || owner.ResourceID == "" {
		writeWorkloadAPIError(w, http.StatusConflict, "WORKLOAD_DELETE_CONFLICT", "The Workload has no eligible delete generation")
		return
	}
	request := WorkloadDeleteRequest{
		APIVersion: workloadCreateAPIVersion, TenantID: principal.TenantID, ProjectID: target.Scope.ProjectID,
		OwnerRef: owner, WorkloadID: workloadID, DesiredGeneration: uint64(target.SourceGeneration + 1),
		Kind: operation.Delete, Authorization: body.Authorization,
	}
	digest, err := deleteRequestDigest(request)
	if err != nil {
		writeWorkloadDeleteFailure(w)
		return
	}
	authCtx := withWorkloadAuthorizationCorrelation(r.Context(), stableDeleteOperationIdempotencyKey(principal.TenantID, key))
	if err := h.deps.Authorizer.AuthorizeDelete(authCtx, cloneWorkloadIntentPrincipal(principal), cloneWorkloadDeleteIntent(request), digest); err != nil {
		writeWorkloadAPIError(w, http.StatusForbidden, "WORKLOAD_DELETE_DENIED", "The requested Workload deletion is not authorized")
		return
	}
	create := target.Create
	if create.Validate() != nil || create.Kind != operation.Create || create.Status != operation.Succeeded ||
		create.TenantID != principal.TenantID || create.WorkloadID != workloadID || create.AllocationID == "" ||
		create.Generation != uint64(target.SourceGeneration) || strings.HasPrefix(create.ID, "pd-operation-") {
		writeWorkloadAPIError(w, http.StatusConflict, "WORKLOAD_DELETE_CONFLICT", "The Workload has no unique reconciled CREATE target")
		return
	}
	// The authorization scope and exact provider target are rechecked by
	// AcceptWorkloadDelete. Guard references never enter durable payloads.
	params, err := h.deleteParams(target, digest, key)
	if err != nil {
		writeWorkloadDeleteFailure(w)
		return
	}
	got, _, err := h.deps.Repository.AcceptWorkloadDelete(r.Context(), params)
	switch {
	case errors.Is(err, postgres.ErrDeleteScopeChanged), errors.Is(err, sql.ErrNoRows):
		writeWorkloadDeleteNotFound(w)
		return
	case errors.Is(err, postgres.ErrIdempotencyConflict):
		writeWorkloadAPIError(w, http.StatusConflict, "IDEMPOTENCY_KEY_REUSED", "The Idempotency-Key is already bound to a different Workload deletion")
		return
	case errors.Is(err, operation.ErrStale), errors.Is(err, operation.ErrObservation), errors.Is(err, operation.ErrInvalid):
		writeWorkloadAPIError(w, http.StatusConflict, "WORKLOAD_DELETE_CONFLICT", "The Workload cannot accept this delete generation")
		return
	case err != nil:
		writeWorkloadDeleteFailure(w)
		return
	}
	o := params.Operation
	if got.Validate() != nil || got.Kind != operation.Delete || got.TenantID != o.TenantID ||
		got.WorkloadID != o.WorkloadID || got.ProviderID != o.ProviderID || got.AllocationID != "" ||
		got.Generation != o.Generation || got.IdempotencyKey != o.IdempotencyKey ||
		got.RequestDigest != o.RequestDigest || got.TargetResourceID != o.TargetResourceID ||
		got.TargetResourceUID != o.TargetResourceUID {
		writeWorkloadDeleteFailure(w)
		return
	}
	statusURL := workloadReadRoutePrefix + url.PathEscape(workloadID)
	w.Header().Set("Location", statusURL)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(workloadDeleteAcceptedResponse{
		WorkloadID: workloadID, DesiredGeneration: got.Generation, DesiredState: "DELETE_REQUESTED",
		ComputeOperationID: got.ID, StatusURL: statusURL,
	})
}

func (h *workloadDeleteHandler) deleteParams(target postgres.WorkloadDeleteTarget, digest, key string) (postgres.AcceptWorkloadDeleteParams, error) {
	create := target.Create
	providerDigest, err := deleteProviderDigest(digest, create)
	if err != nil {
		return postgres.AcceptWorkloadDeleteParams{}, err
	}
	var p postgres.AcceptWorkloadDeleteParams
	p.Scope = target.Scope
	p.CreateOperationID = create.ID
	p.Operation = operation.Operation{
		TenantID: target.TenantID, WorkloadID: target.WorkloadID, ProviderID: create.ProviderID,
		IdempotencyKey: stableDeleteOperationIdempotencyKey(target.TenantID, key),
		RequestDigest:  providerDigest, Generation: create.Generation + 1, Version: 1, Status: operation.Pending, Kind: operation.Delete,
		TargetResourceID: create.ProviderResourceID, TargetResourceUID: create.ProviderResourceUID,
	}
	for _, item := range []struct {
		prefix string
		dest   *string
	}{
		{"operation", &p.Operation.ID}, {"event", &p.WorkloadEventID},
		{"event", &p.OperationEventID}, {"correlation", &p.CorrelationID},
	} {
		id, err := h.deps.IDs.NewID(item.prefix)
		if err != nil {
			return postgres.AcceptWorkloadDeleteParams{}, err
		}
		*item.dest = id
	}
	return p, nil
}

type workloadDeleteAcceptedResponse struct {
	WorkloadID         string `json:"workload_id"`
	DesiredGeneration  uint64 `json:"desired_generation"`
	DesiredState       string `json:"desired_state"`
	ComputeOperationID string `json:"compute_operation_id"`
	StatusURL          string `json:"status_url"`
}

func writeWorkloadDeleteNotFound(w http.ResponseWriter) {
	writeWorkloadAPIError(w, http.StatusNotFound, "WORKLOAD_NOT_FOUND", "The requested Workload was not found")
}

func writeWorkloadDeleteFailure(w http.ResponseWriter) {
	writeWorkloadAPIError(w, http.StatusInternalServerError, "WORKLOAD_DELETE_FAILED", "The Workload delete intent could not be accepted")
}

var _ WorkloadDeleteRepository = (*postgres.Repository)(nil)
