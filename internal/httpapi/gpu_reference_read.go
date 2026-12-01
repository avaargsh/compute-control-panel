package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/gpuobservation"
)

const gpuReferenceReadPath = "/api/v1/gpu-references"

// GPUReferenceReader returns only scoped positive references, never capacity.
type GPUReferenceReader interface {
	Read(context.Context, string, []string, string) (gpuobservation.NodeReferenceSummary, error)
}

// All bindings are trusted deployment configuration, not request parameters.
type GPUReferenceReadDependencies struct {
	Authenticator                     WorkloadAuthenticator
	Authorizer                        ObservationReadAuthorizer
	Reader                            GPUReferenceReader
	TenantID, ProjectID, ResourceName string
}

// NewGPUReferenceReadHandler is deliberately unmounted. An operator must bind
// the Node, namespace and local kubelet independently before enabling a route.
func NewGPUReferenceReadHandler(d GPUReferenceReadDependencies) (http.Handler, error) {
	for _, v := range []any{d.Authenticator, d.Authorizer, d.Reader} {
		if v == nil {
			return nil, errors.New("GPU reference reader requires auth and source")
		}
		rv := reflect.ValueOf(v)
		switch rv.Kind() {
		case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
			if rv.IsNil() {
				return nil, errors.New("GPU reference reader requires auth and source")
			}
		}
	}
	for _, v := range []string{d.TenantID, d.ProjectID, d.ResourceName} {
		if v == "" || strings.TrimSpace(v) != v {
			return nil, errors.New("GPU reference reader requires fixed scope")
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.URL.Path != gpuReferenceReadPath {
			writeWorkloadAPIError(w, 404, "NOT_FOUND", "The endpoint was not found")
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeWorkloadAPIError(w, 405, "METHOD_NOT_ALLOWED", "Only GET is supported")
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			writeWorkloadAPIError(w, 400, "INVALID_QUERY", "Query parameters are not supported")
			return
		}
		authorize := func() (WorkloadPrincipal, bool) {
			p, err := d.Authenticator.Authenticate(r.Context(), r)
			if err != nil || !validWorkloadPrincipal(p) {
				writeWorkloadAPIError(w, 401, "UNAUTHENTICATED", "A valid service identity is required")
				return WorkloadPrincipal{}, false
			}
			if p.TenantID != d.TenantID || !projectAllowed(p, d.ProjectID) || d.Authorizer.AuthorizeObservationRead(r.Context(), p) != nil {
				writeWorkloadAPIError(w, 403, "OBSERVATION_READ_DENIED", "Observation access is denied")
				return WorkloadPrincipal{}, false
			}
			return p, true
		}
		before, ok := authorize()
		if !ok {
			return
		}
		summary, err := d.Reader.Read(r.Context(), d.TenantID, []string{d.ProjectID}, d.ResourceName)
		after, ok := authorize()
		if !ok {
			return
		}
		if before.Subject != after.Subject || before.Service != after.Service {
			writeWorkloadAPIError(w, 403, "OBSERVATION_READ_DENIED", "Observation access is denied")
			return
		}
		body, valid := gpuReferenceResponse(summary)
		if err != nil || r.Context().Err() != nil || !valid {
			writeWorkloadAPIError(w, 502, "OBSERVATION_SOURCE_FAILED", "The observation source cannot be verified")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}), nil
}

type gpuReferenceCounts struct {
	SameResourcePluginReferences int `json:"same_resource_plugin_references"`
	NamespaceClaimReferences     int `json:"namespace_claim_references"`
}

type gpuReferenceView struct {
	State  gpuobservation.ReferenceState `json:"state"`
	Counts *gpuReferenceCounts           `json:"counts,omitempty"`
}

func gpuReferenceResponse(s gpuobservation.NodeReferenceSummary) (gpuReferenceView, bool) {
	out := gpuReferenceView{State: s.State}
	switch s.State {
	case gpuobservation.ReferencesUnknown, gpuobservation.ReferencesStale, gpuobservation.ReferencesConflict:
		return out, s.Counts == nil
	case gpuobservation.ReferencesMatched:
		if s.Counts == nil {
			return out, false
		}
		a, b := s.Counts.SameResourcePluginReferences, s.Counts.NamespaceClaimReferences
		if a < 0 || b < 0 || (a == 0 && b == 0) || a > 65536 || b > 65536-a {
			return out, false
		}
		out.Counts = &gpuReferenceCounts{SameResourcePluginReferences: a, NamespaceClaimReferences: b}
		return out, true
	default:
		return out, false
	}
}
