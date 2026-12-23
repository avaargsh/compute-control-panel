package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/identity"
	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
)

type WorkloadPrincipal = identity.WorkloadPrincipal

type WorkloadAuthenticator interface {
	Authenticate(context.Context, *http.Request) (WorkloadPrincipal, error)
}

type WorkloadCreateAuthorizer interface {
	// AuthorizeCreate must enforce service policy and, for protected Agent-originated
	// actions, verify the Guard Permit against audience and the normalized request
	// digest. It is called before provider selection or repository mutation.
	// WorkloadAuthorizationCorrelation(ctx) exposes the stable CCP acceptance
	// correlation for a future recovery-aware Guard adapter.
	AuthorizeCreate(context.Context, WorkloadPrincipal, workloadintent.WorkloadCreateRequest, string) error
}

type WorkloadProviderSelector interface {
	// SelectProvider resolves Provider and Pool server-side. The request body never
	// supplies provider identities or provider-native resource references.
	SelectProvider(context.Context, WorkloadPrincipal, workloadintent.WorkloadCreateRequest) (WorkloadProviderSelection, error)
}

type WorkloadAcceptanceRepository interface {
	GetAcceptanceByIdempotency(context.Context, postgres.AcceptanceLookup) (postgres.WorkloadAcceptance, bool, error)
	AcceptWorkload(context.Context, postgres.AcceptWorkloadParams) (postgres.WorkloadAcceptance, bool, error)
}

type WorkloadIDGenerator interface {
	NewID(prefix string) (string, error)
}

type WorkloadProviderSelection struct {
	ProviderID string
	PoolID     string
}

type WorkloadCreateDependencies struct {
	Authenticator    WorkloadAuthenticator
	Authorizer       WorkloadCreateAuthorizer
	ProviderSelector WorkloadProviderSelector
	Repository       WorkloadAcceptanceRepository
	IDs              WorkloadIDGenerator
}

type WorkloadCreateHandler struct {
	deps WorkloadCreateDependencies
}

type workloadAcceptedResponse struct {
	WorkloadID         string `json:"workload_id"`
	DesiredGeneration  int64  `json:"desired_generation"`
	DesiredState       string `json:"desired_state"`
	ObservedPhase      string `json:"observed_phase"`
	AllocationID       string `json:"allocation_id"`
	AllocationPhase    string `json:"allocation_phase"`
	ComputeOperationID string `json:"compute_operation_id"`
	StatusURL          string `json:"status_url"`
}

type workloadAPIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type cryptoWorkloadIDGenerator struct{}

func (cryptoWorkloadIDGenerator) NewID(prefix string) (string, error) {
	if strings.TrimSpace(prefix) == "" {
		return "", errors.New("ID prefix is required")
	}
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", fmt.Errorf("generate workload identity: %w", err)
	}
	return prefix + "_" + hex.EncodeToString(entropy[:]), nil
}

func NewWorkloadCreateHandler(deps WorkloadCreateDependencies) (http.Handler, error) {
	if deps.Authenticator == nil || deps.Authorizer == nil || deps.ProviderSelector == nil || deps.Repository == nil {
		return nil, errors.New("workload create handler requires authentication, authorization, provider selection and repository dependencies")
	}
	if deps.IDs == nil {
		deps.IDs = cryptoWorkloadIDGenerator{}
	}
	return &WorkloadCreateHandler{deps: deps}, nil
}

func (h *WorkloadCreateHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeWorkloadAPIError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Only POST is supported")
		return
	}

	principal, err := h.deps.Authenticator.Authenticate(r.Context(), r)
	if err != nil || !validWorkloadPrincipal(principal) {
		writeWorkloadAPIError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "A valid service identity is required")
		return
	}

	idempotencyKey, err := readIdempotencyKey(r)
	if err != nil {
		writeWorkloadAPIError(w, http.StatusBadRequest, "INVALID_IDEMPOTENCY_KEY", "A single non-empty Idempotency-Key header is required")
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, workloadintent.MaxCreateBody))
	if err != nil {
		writeWorkloadAPIError(w, http.StatusBadRequest, "INVALID_BODY", "Request body is invalid or exceeds the size limit")
		return
	}

	request, normalized, requestDigest, err := postgres.DecodeWorkloadCreate(body)
	if errors.Is(err, workloadintent.ErrInvalidJSON) {
		writeWorkloadAPIError(w, http.StatusBadRequest, "INVALID_JSON", "Request JSON is malformed, contains duplicate object keys or an unsupported null value")
		return
	}
	if err != nil {
		writeWorkloadAPIError(w, http.StatusBadRequest, "INVALID_WORKLOAD_REQUEST", "Request does not match the Workload v1 contract")
		return
	}
	if !projectAllowed(principal, request.ProjectID) || !ownerMatchesPrincipal(principal, request.OwnerRef) {
		writeWorkloadAPIError(w, http.StatusForbidden, "WORKLOAD_SCOPE_DENIED", "The authenticated service identity is not authorized for this project or owner reference")
		return
	}

	// Authorization (including Guard Permit/action digest binding) precedes
	// either replay lookup or provider resolution.
	authCtx := withWorkloadAuthorizationCorrelation(r.Context(), postgres.CreateOperationIdempotencyKey(principal.TenantID, idempotencyKey))
	if err := h.deps.Authorizer.AuthorizeCreate(authCtx, cloneWorkloadIntentPrincipal(principal), cloneWorkloadCreateIntent(request), requestDigest); err != nil {
		writeWorkloadAPIError(w, http.StatusForbidden, "WORKLOAD_CREATE_DENIED", "The requested Workload is not authorized")
		return
	}

	lookup, err := buildAcceptanceLookup(principal, request, requestDigest, idempotencyKey)
	if err != nil {
		writeWorkloadAPIError(w, http.StatusInternalServerError, "WORKLOAD_ACCEPTANCE_FAILED", "The Workload acceptance lookup could not be prepared")
		return
	}
	existing, found, err := h.deps.Repository.GetAcceptanceByIdempotency(r.Context(), lookup)
	if err != nil {
		if errors.Is(err, postgres.ErrIdempotencyConflict) {
			writeWorkloadAPIError(w, http.StatusConflict, "IDEMPOTENCY_KEY_REUSED", "The Idempotency-Key is already bound to a different Workload request")
		} else {
			writeWorkloadAPIError(w, http.StatusInternalServerError, "WORKLOAD_ACCEPTANCE_FAILED", "The Workload acceptance lookup could not be completed")
		}
		return
	}
	if found {
		writeWorkloadAccepted(w, existing)
		return
	}

	// Authorization references are consumed by the Authorizer only. Do not
	// pass PermitRef/Guard metadata into Provider capacity-selection code.
	providerRequest := cloneWorkloadCreateIntent(request)
	providerRequest.Authorization = nil
	selection, err := h.deps.ProviderSelector.SelectProvider(r.Context(), cloneWorkloadIntentPrincipal(principal), providerRequest)
	if err != nil || strings.TrimSpace(selection.ProviderID) == "" || strings.TrimSpace(selection.PoolID) == "" {
		writeWorkloadAPIError(w, http.StatusServiceUnavailable, "NO_ELIGIBLE_PROVIDER", "No eligible Provider and Pool are currently available")
		return
	}

	acceptance, created, err := h.accept(r.Context(), principal, request, normalized, requestDigest, idempotencyKey, selection)
	if err != nil {
		switch {
		case errors.Is(err, postgres.ErrIdempotencyConflict):
			writeWorkloadAPIError(w, http.StatusConflict, "IDEMPOTENCY_KEY_REUSED", "The Idempotency-Key is already bound to a different Workload request")
		case errors.Is(err, postgres.ErrProviderDraining), errors.Is(err, postgres.ErrProviderNotRegistered):
			// Selection is advisory until acceptance locks the Provider row.
			// Missing registration or a concurrent Drain is ordinary unavailability.
			writeWorkloadAPIError(w, http.StatusServiceUnavailable, "NO_ELIGIBLE_PROVIDER", "No eligible Provider and Pool are currently available")
		case errors.Is(err, postgres.ErrInvalidRequest), errors.Is(err, operation.ErrInvalid):
			writeWorkloadAPIError(w, http.StatusUnprocessableEntity, "INVALID_WORKLOAD_REQUEST", "The Workload request failed domain validation")
		default:
			writeWorkloadAPIError(w, http.StatusInternalServerError, "WORKLOAD_ACCEPTANCE_FAILED", "The Workload acceptance transaction could not be completed")
		}
		return
	}

	_ = created // The response shape is intentionally identical for a first accept and an exact idempotent replay.
	writeWorkloadAccepted(w, acceptance)
}

func buildAcceptanceLookup(principal WorkloadPrincipal, request workloadintent.WorkloadCreateRequest, requestDigest, idempotencyKey string) (postgres.AcceptanceLookup, error) {
	operationDigest, err := postgres.CreateOperationIntentDigest(requestDigest)
	if err != nil {
		return postgres.AcceptanceLookup{}, err
	}
	profileID, profileRevision := "", ""
	if request.ComputeProfileRef != nil {
		profileID = request.ComputeProfileRef.ID
		profileRevision = request.ComputeProfileRef.Revision
	}
	return postgres.AcceptanceLookup{
		TenantID:                principal.TenantID,
		IdempotencyKey:          idempotencyKey,
		RequestDigest:           requestDigest,
		ProjectID:               request.ProjectID,
		OwnerService:            request.OwnerRef.Service,
		OwnerResourceType:       request.OwnerRef.ResourceType,
		OwnerResourceID:         request.OwnerRef.ResourceID,
		ComputeProfileID:        profileID,
		ComputeProfileRevision:  profileRevision,
		OperationIdempotencyKey: postgres.CreateOperationIdempotencyKey(principal.TenantID, idempotencyKey),
		OperationRequestDigest:  operationDigest,
	}, nil
}

func writeWorkloadAccepted(w http.ResponseWriter, acceptance postgres.WorkloadAcceptance) {
	statusURL := workloadReadRoutePrefix + acceptance.Workload.WorkloadID
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Location", statusURL)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(workloadAcceptedResponse{
		WorkloadID:         acceptance.Workload.WorkloadID,
		DesiredGeneration:  acceptance.Workload.DesiredGeneration,
		DesiredState:       acceptance.Workload.DesiredState,
		ObservedPhase:      acceptance.Workload.ObservedPhase,
		AllocationID:       acceptance.Allocation.AllocationID,
		AllocationPhase:    acceptance.Allocation.Phase,
		ComputeOperationID: acceptance.Operation.ID,
		StatusURL:          statusURL,
	})
}

func (h *WorkloadCreateHandler) accept(
	ctx context.Context,
	principal WorkloadPrincipal,
	request workloadintent.WorkloadCreateRequest,
	normalized []byte,
	requestDigest string,
	idempotencyKey string,
	selection WorkloadProviderSelection,
) (postgres.WorkloadAcceptance, bool, error) {
	workloadID, err := h.deps.IDs.NewID("workload")
	if err != nil {
		return postgres.WorkloadAcceptance{}, false, err
	}
	allocationID, err := h.deps.IDs.NewID("allocation")
	if err != nil {
		return postgres.WorkloadAcceptance{}, false, err
	}
	operationID, err := h.deps.IDs.NewID("operation")
	if err != nil {
		return postgres.WorkloadAcceptance{}, false, err
	}
	workloadEventID, err := h.deps.IDs.NewID("event")
	if err != nil {
		return postgres.WorkloadAcceptance{}, false, err
	}
	operationEventID, err := h.deps.IDs.NewID("event")
	if err != nil {
		return postgres.WorkloadAcceptance{}, false, err
	}
	correlationID, err := h.deps.IDs.NewID("correlation")
	if err != nil {
		return postgres.WorkloadAcceptance{}, false, err
	}

	operationKey := postgres.CreateOperationIdempotencyKey(principal.TenantID, idempotencyKey)
	providerDigest, err := postgres.CreateOperationIntentDigest(requestDigest)
	if err != nil {
		return postgres.WorkloadAcceptance{}, false, err
	}

	profileID, profileRevision := "", ""
	if request.ComputeProfileRef != nil {
		profileID = request.ComputeProfileRef.ID
		profileRevision = request.ComputeProfileRef.Revision
	}
	op := operation.Operation{
		ID:             operationID,
		TenantID:       principal.TenantID,
		WorkloadID:     workloadID,
		AllocationID:   allocationID,
		ProviderID:     selection.ProviderID,
		IdempotencyKey: operationKey,
		RequestDigest:  providerDigest,
		Generation:     1,
		Version:        1,
		Kind:           operation.Create,
		Status:         operation.Pending,
	}
	params := postgres.AcceptWorkloadParams{
		Caller: postgres.AcceptedCaller{Subject: principal.Subject, RequestDigest: requestDigest},
		Workload: postgres.CreateWorkloadParams{
			WorkloadID:             workloadID,
			TenantID:               principal.TenantID,
			ProjectID:              request.ProjectID,
			OwnerService:           request.OwnerRef.Service,
			OwnerResourceType:      request.OwnerRef.ResourceType,
			OwnerResourceID:        request.OwnerRef.ResourceID,
			ComputeProfileID:       profileID,
			ComputeProfileRevision: profileRevision,
			NormalizedRequest:      json.RawMessage(normalized),
			RequestDigest:          requestDigest,
			IdempotencyKey:         idempotencyKey,
			EventID:                workloadEventID,
			CorrelationID:          correlationID,
		},
		AllocationID:     allocationID,
		ProviderID:       selection.ProviderID,
		PoolID:           selection.PoolID,
		Operation:        op,
		OperationEventID: operationEventID,
	}
	return h.deps.Repository.AcceptWorkload(ctx, params)
}

func validWorkloadPrincipal(principal WorkloadPrincipal) bool {
	return strings.TrimSpace(principal.TenantID) != "" &&
		strings.TrimSpace(principal.Subject) != "" &&
		strings.TrimSpace(principal.Service) != ""
}

func projectAllowed(principal WorkloadPrincipal, projectID string) bool {
	for _, allowed := range principal.ProjectIDs {
		if allowed == projectID {
			return true
		}
	}
	return false
}

func ownerMatchesPrincipal(principal WorkloadPrincipal, owner workloadintent.WorkloadOwnerRef) bool {
	if principal.Service != owner.Service {
		return false
	}
	switch owner.Service {
	case "agent-runtime":
		return owner.ResourceType == "run"
	case "sandbox-provider":
		return owner.ResourceType == "sandbox-claim"
	case identity.NativeBatchService:
		return owner.ResourceType == identity.NativeBatchResourceType
	default:
		return false
	}
}

func readIdempotencyKey(r *http.Request) (string, error) {
	values := r.Header.Values("Idempotency-Key")
	if len(values) != 1 {
		return "", errors.New("exactly one Idempotency-Key header is required")
	}
	value := strings.TrimSpace(values[0])
	if value == "" || len(value) > 256 || strings.ContainsAny(value, "\r\n") {
		return "", errors.New("invalid Idempotency-Key")
	}
	return value, nil
}

func writeWorkloadAPIError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(workloadAPIError{Code: code, Message: message})
}

// Ensure compile-time interface assignments remain visible and intentional.
var _ WorkloadAcceptanceRepository = (*postgres.Repository)(nil)
