package httpapi

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
)

const ProtectedComputeBindingCandidatePath = "/internal/v1/protected-compute-bindings/"
const ProtectedComputeBindingCandidateSchema = "ccp.protected-compute-binding.v1"

// ProtectedComputeBindingCandidateOptions is a deployment/test supplied pin,
// not an HTTP input. The reader and directory use separate trusted
// repositories. This opt-in handler is not mounted on the default product
// listener, and does not issue authorization or permit an effect.
type ProtectedComputeBindingCandidateOptions struct {
	Reader    *postgres.Repository
	Directory *postgres.Repository
	GuardPeer string
	TenantID  string
}

type protectedComputeBindingReceipt struct {
	SchemaVersion string                                    `json:"schema_version"`
	TenantID      string                                    `json:"tenant_id"`
	RunSelector   string                                    `json:"run_selector"`
	Arguments     postgres.ProtectedComputeBindingArguments `json:"arguments"`
}

func NewProtectedComputeBindingCandidateHandler(opts ProtectedComputeBindingCandidateOptions) (http.Handler, error) {
	u, err := url.Parse(opts.GuardPeer)
	if opts.Reader == nil || opts.Directory == nil || opts.Reader == opts.Directory || opts.TenantID == "" || len(opts.TenantID) > 255 || strings.TrimSpace(opts.TenantID) != opts.TenantID || err != nil || u.Scheme != "spiffe" || u.Host == "" || u.String() != opts.GuardPeer {
		return nil, errors.New("explicit Guard peer, tenant, and independent binding readers required")
	}
	id, err := uniqueSPIFFEID([]*url.URL{u}, u.Host)
	if err != nil || id != opts.GuardPeer {
		return nil, errors.New("invalid Guard peer")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fail := func(status int, code string) {
			writeWorkloadAPIError(w, status, code, "Protected compute binding unavailable or denied")
		}
		if !verifiedHostClientTLS(r) || r.TLS.Version != tls.VersionTLS13 {
			fail(http.StatusUnauthorized, "UNAUTHENTICATED")
			return
		}
		leaf := r.TLS.PeerCertificates[0]
		now := time.Now()
		hasClientEKU := false
		for _, eku := range leaf.ExtKeyUsage {
			hasClientEKU = hasClientEKU || eku == x509.ExtKeyUsageClientAuth
		}
		peer, err := uniqueSPIFFEID(leaf.URIs, u.Host)
		if err != nil || peer != opts.GuardPeer || leaf.IsCA || now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) || leaf.KeyUsage&x509.KeyUsageDigitalSignature == 0 || !hasClientEKU {
			fail(http.StatusUnauthorized, "UNAUTHENTICATED")
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			fail(http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED")
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.RawPath != "" || r.ContentLength != 0 || len(r.TransferEncoding) != 0 || !strings.HasPrefix(r.URL.Path, ProtectedComputeBindingCandidatePath) {
			fail(http.StatusBadRequest, "INVALID_REQUEST")
			return
		}
		correlation := strings.TrimPrefix(r.URL.Path, ProtectedComputeBindingCandidatePath)
		var kind operation.Kind
		var prefix string
		switch {
		case strings.HasPrefix(correlation, "workload-create:"):
			kind, prefix = operation.Create, "workload-create:"
		case strings.HasPrefix(correlation, "workload-delete:"):
			kind, prefix = operation.Delete, "workload-delete:"
		default:
			fail(http.StatusBadRequest, "INVALID_REQUEST")
			return
		}
		if !workloadintent.ValidDigest("sha256:" + strings.TrimPrefix(correlation, prefix)) {
			fail(http.StatusBadRequest, "INVALID_REQUEST")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		got, err := opts.Reader.ReadAcceptedComputeBindingByCorrelationCandidate(ctx, opts.Directory, opts.TenantID, correlation, kind)
		if ctx.Err() != nil {
			fail(http.StatusServiceUnavailable, "AUTHORITY_UNAVAILABLE")
			return
		}
		if errors.Is(err, postgres.ErrProtectedComputeBindingDenied) || errors.Is(err, postgres.ErrAcceptedCallerMissing) || errors.Is(err, postgres.ErrAcceptanceIncomplete) || errors.Is(err, postgres.ErrWorkloadIdentityNotFound) || errors.Is(err, operation.ErrStale) || errors.Is(err, sql.ErrNoRows) {
			fail(http.StatusForbidden, "BINDING_DENIED")
			return
		}
		if err != nil || got.TenantID != opts.TenantID || got.Arguments.OperationCorrelation != correlation {
			fail(http.StatusServiceUnavailable, "AUTHORITY_UNAVAILABLE")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(protectedComputeBindingReceipt{SchemaVersion: ProtectedComputeBindingCandidateSchema, TenantID: got.TenantID, RunSelector: got.RunSelector, Arguments: got.Arguments})
	}), nil
}
