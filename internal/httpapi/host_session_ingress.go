package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
)

const (
	hostSessionStartPath = "/internal/v1/hosts/session/start"
	hostHeartbeatPath    = "/internal/v1/hosts/session/heartbeat"
	maxHostSessionBody   = 4096
)

type HostSessionIngressRepository interface {
	StartAuthenticatedHostSession(context.Context, postgres.AuthenticatedHostSessionStartRequest) (hostidentity.SessionFence, error)
	RecordAuthenticatedHostHeartbeat(context.Context, postgres.AuthenticatedHostHeartbeatRequest) (hostidentity.Disposition, time.Time, error)
}

type HostSessionIngressDependencies struct {
	HostTrustRoots                   *x509.CertPool
	HostTrustDomain                  string
	HostRevocationCRLs               [][]byte
	HostRevocationIssuerCertificates []*x509.Certificate
	HostRevocationListStore          *hostidentity.HostCredentialRevocationListStore
	HostRevocationRuntime            *hostidentity.HostRevocationRuntime
	Now                              func() time.Time
	Repository                       HostSessionIngressRepository
}

type hostSessionIngressHandler struct {
	roots           *x509.CertPool
	trustDomain     string
	revocationStore *hostidentity.HostCredentialRevocationListStore
	runtime         *hostidentity.HostRevocationRuntime
	now             func() time.Time
	repo            HostSessionIngressRepository
}

// NewHostSessionIngressHandler constructs a standalone, unmounted host-only
// handler. The serving listener must separately require and verify mTLS using
// the same narrowly scoped host CA bundle.
func NewHostSessionIngressHandler(deps HostSessionIngressDependencies) (http.Handler, error) {
	if deps.HostTrustRoots == nil || strings.TrimSpace(deps.HostTrustDomain) == "" ||
		strings.TrimSpace(deps.HostTrustDomain) != deps.HostTrustDomain ||
		len(deps.HostTrustDomain) > 253 || deps.Now == nil ||
		missingProviderManagementDependency(deps.Repository) {
		return nil, errors.New("host session ingress requires dedicated trust roots, trust domain, current CRLs, clock and repository")
	}
	revocationStore := deps.HostRevocationListStore
	if deps.HostRevocationRuntime != nil {
		if revocationStore != nil || len(deps.HostRevocationCRLs) != 0 || len(deps.HostRevocationIssuerCertificates) != 0 {
			return nil, errors.New("host session ingress requires exactly one revocation source")
		}
	} else if revocationStore != nil {
		if len(deps.HostRevocationCRLs) != 0 || len(deps.HostRevocationIssuerCertificates) != 0 || revocationStore.ValidateCurrent(deps.Now()) != nil {
			return nil, errors.New("host session ingress requires one initialized, current issuer CRL source")
		}
	} else {
		var err error
		revocationStore, err = hostidentity.NewHostCredentialRevocationListStore(deps.HostRevocationCRLs, deps.HostRevocationIssuerCertificates, deps.Now())
		if err != nil {
			return nil, errors.New("host session ingress requires a valid explicit issuer CRL bundle")
		}
	}
	h := &hostSessionIngressHandler{
		roots: deps.HostTrustRoots.Clone(), trustDomain: deps.HostTrustDomain,
		revocationStore: revocationStore, runtime: deps.HostRevocationRuntime, now: deps.Now, repo: deps.Repository,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+hostSessionStartPath, h.start)
	mux.HandleFunc("POST "+hostHeartbeatPath, h.heartbeat)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	}), nil
}

type hostSessionStartBody struct {
	ExpectedEpoch int64 `json:"expected_epoch"`
	TTLSeconds    int64 `json:"ttl_seconds"`
}

type hostHeartbeatBody struct {
	Epoch        int64  `json:"epoch"`
	SessionID    string `json:"session_id"`
	Sequence     int64  `json:"sequence"`
	AgentVersion string `json:"agent_version"`
}

func validHostIngressText(value string, limit int) bool {
	return value != "" && len(value) <= limit && utf8.ValidString(value) &&
		strings.TrimSpace(value) == value && strings.IndexFunc(value, unicode.IsControl) < 0
}

func exactHostIngressJSONFields(raw []byte, expected ...string) bool {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || len(fields) != len(expected) {
		return false
	}
	for _, key := range expected {
		if _, ok := fields[key]; !ok {
			return false
		}
	}
	return true
}

func readHostIngressBody(w http.ResponseWriter, r *http.Request, dst any, fields ...string) bool {
	values := r.Header.Values("Content-Type")
	if len(values) != 1 {
		writeWorkloadAPIError(w, http.StatusUnsupportedMediaType, "INVALID_CONTENT_TYPE", "Exactly one application/json Content-Type is required")
		return false
	}
	media, _, err := mime.ParseMediaType(values[0])
	if err != nil || media != "application/json" {
		writeWorkloadAPIError(w, http.StatusUnsupportedMediaType, "INVALID_CONTENT_TYPE", "Expected application/json")
		return false
	}
	if r.Body != nil {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHostSessionBody))
		if err == nil && len(raw) > 0 && utf8.Valid(raw) &&
			workloadintent.ValidateJSONTokens(raw) == nil &&
			exactHostIngressJSONFields(raw, fields...) &&
			json.Unmarshal(raw, dst) == nil {
			return true
		}
	}
	writeWorkloadAPIError(w, http.StatusBadRequest, "INVALID_HOST_REQUEST", "Invalid, ambiguous or oversized host request")
	return false
}

func verifiedHostClientTLS(r *http.Request) bool {
	if r == nil || r.TLS == nil || r.TLS.Version < tls.VersionTLS13 || len(r.TLS.PeerCertificates) == 0 || len(r.TLS.VerifiedChains) == 0 {
		return false
	}
	leaf := r.TLS.PeerCertificates[0]
	if leaf == nil || len(leaf.Raw) == 0 {
		return false
	}
	for _, chain := range r.TLS.VerifiedChains {
		if len(chain) > 0 && chain[0] != nil && bytes.Equal(chain[0].Raw, leaf.Raw) {
			return true
		}
	}
	return false
}

type hostIngressCredential struct {
	subject string
	chain   [][]byte
	anchor  hostidentity.HostRevocationCheckpointAnchor
}

func (h *hostSessionIngressHandler) subject(w http.ResponseWriter, r *http.Request) (hostIngressCredential, bool) {
	var credential hostIngressCredential
	if !verifiedHostClientTLS(r) {
		writeWorkloadAPIError(w, http.StatusUnauthorized, "HOST_UNAUTHENTICATED", "Verified host client TLS required")
		return credential, false
	}
	chain := make([][]byte, 0, len(r.TLS.PeerCertificates))
	for _, cert := range r.TLS.PeerCertificates {
		if cert == nil || len(cert.Raw) == 0 {
			writeWorkloadAPIError(w, http.StatusUnauthorized, "HOST_UNAUTHENTICATED", "Invalid host certificate chain")
			return credential, false
		}
		chain = append(chain, cert.Raw)
	}
	var err error
	if h.runtime != nil {
		credential.subject, credential.anchor, err = h.runtime.VerifyHostCredential(chain, h.roots, h.trustDomain)
	} else {
		credential.subject, err = h.revocationStore.VerifyHostCredential(chain, h.roots, h.trustDomain, h.now())
	}
	if err != nil {
		writeWorkloadAPIError(w, http.StatusUnauthorized, "HOST_UNAUTHENTICATED", "Dedicated host credential required")
		return hostIngressCredential{}, false
	}
	credential.chain = chain
	return credential, true
}

// executeCredentialEffect is the only repository entry point for both host
// endpoints. Runtime mode cannot fall back to the legacy static verifier.
// Recheck after body parsing; return the actual repository error if invoked.
func (h *hostSessionIngressHandler) executeCredentialEffect(w http.ResponseWriter, r *http.Request, credential hostIngressCredential, effect func(context.Context, string) error) bool {
	if h.runtime == nil {
		if err := effect(r.Context(), credential.subject); err != nil {
			hostIngressError(w, err)
			return false
		}
		return true
	}
	invoked := false
	err := h.runtime.ExecuteHostCredentialEffect(r.Context(), credential.anchor, credential.chain, h.roots, h.trustDomain,
		func(ctx context.Context, subject string, _ hostidentity.HostRevocationCheckpointAnchor) error {
			if subject != credential.subject {
				return hostidentity.ErrHostCredential
			}
			invoked = true
			return effect(ctx, subject)
		})
	if err == nil && invoked {
		return true
	}
	if invoked {
		hostIngressError(w, err)
	} else if errors.Is(err, hostidentity.ErrHostCredential) {
		writeWorkloadAPIError(w, http.StatusUnauthorized, "HOST_UNAUTHENTICATED", "Dedicated host credential required")
	} else {
		writeWorkloadAPIError(w, http.StatusServiceUnavailable, "HOST_SESSION_UNAVAILABLE", "Host session authorization unavailable")
	}
	return false
}

func hostIngressError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, postgres.ErrHostSessionUnauthorized):
		writeWorkloadAPIError(w, http.StatusForbidden, "HOST_DENIED", "Host authorization rejected")
	case errors.Is(err, postgres.ErrHostSessionInvalid):
		writeWorkloadAPIError(w, http.StatusBadRequest, "INVALID_HOST_REQUEST", "Invalid host session request")
	case errors.Is(err, postgres.ErrHostSessionRejected):
		writeWorkloadAPIError(w, http.StatusConflict, "HOST_SESSION_CONFLICT", "Session fence rejected request")
	default:
		writeWorkloadAPIError(w, http.StatusServiceUnavailable, "HOST_SESSION_UNAVAILABLE", "Host session repository unavailable")
	}
}

func (h *hostSessionIngressHandler) start(w http.ResponseWriter, r *http.Request) {
	credential, ok := h.subject(w, r)
	if !ok {
		return
	}
	var body hostSessionStartBody
	if !readHostIngressBody(w, r, &body, "expected_epoch", "ttl_seconds") {
		return
	}
	requestID, err := readIdempotencyKey(r)
	if err != nil || body.ExpectedEpoch < 0 || body.ExpectedEpoch == math.MaxInt64 ||
		body.TTLSeconds < 1 || body.TTLSeconds > 86400 {
		hostIngressError(w, postgres.ErrHostSessionInvalid)
		return
	}
	var fence hostidentity.SessionFence
	if !h.executeCredentialEffect(w, r, credential, func(ctx context.Context, subject string) error {
		var err error
		fence, err = h.repo.StartAuthenticatedHostSession(ctx, postgres.AuthenticatedHostSessionStartRequest{
			Subject: subject, ExpectedEpoch: body.ExpectedEpoch,
			RequestID: requestID, TTL: time.Duration(body.TTLSeconds) * time.Second,
		})
		return err
	}) {
		return
	}
	if fence.Binding.Subject != credential.subject || fence.Epoch != body.ExpectedEpoch+1 ||
		!strings.HasPrefix(fence.SessionID, "hs_") || !validHostIngressText(fence.SessionID, 256) ||
		fence.IssuedAt.IsZero() || !fence.IssuedAt.Before(fence.ExpiresAt) ||
		fence.ExpiresAt.Sub(fence.IssuedAt) > time.Duration(body.TTLSeconds)*time.Second {
		hostIngressError(w, postgres.ErrHostSessionRejected)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(struct {
		Epoch     int64     `json:"epoch"`
		SessionID string    `json:"session_id"`
		IssuedAt  time.Time `json:"issued_at"`
		ExpiresAt time.Time `json:"expires_at"`
	}{fence.Epoch, fence.SessionID, fence.IssuedAt, fence.ExpiresAt})
}

func (h *hostSessionIngressHandler) heartbeat(w http.ResponseWriter, r *http.Request) {
	credential, ok := h.subject(w, r)
	if !ok {
		return
	}
	var body hostHeartbeatBody
	if !readHostIngressBody(w, r, &body, "epoch", "session_id", "sequence", "agent_version") {
		return
	}
	if body.Epoch <= 0 || body.Sequence <= 0 ||
		!strings.HasPrefix(body.SessionID, "hs_") || !validHostIngressText(body.SessionID, 256) ||
		!validHostIngressText(body.AgentVersion, 128) {
		hostIngressError(w, postgres.ErrHostSessionInvalid)
		return
	}
	canonical, err := json.Marshal(body)
	if err != nil {
		hostIngressError(w, postgres.ErrHostSessionInvalid)
		return
	}
	sum := sha256.Sum256(append([]byte("ccp:host-heartbeat:v1\x00"), canonical...))
	var disposition hostidentity.Disposition
	var recordedAt time.Time
	if !h.executeCredentialEffect(w, r, credential, func(ctx context.Context, subject string) error {
		var err error
		disposition, recordedAt, err = h.repo.RecordAuthenticatedHostHeartbeat(ctx, postgres.AuthenticatedHostHeartbeatRequest{
			Subject: subject, Epoch: body.Epoch, SessionID: body.SessionID,
			Sequence: body.Sequence, Digest: "sha256:" + hex.EncodeToString(sum[:]),
		})
		return err
	}) {
		return
	}
	status := http.StatusAccepted
	if disposition == hostidentity.Replay {
		status = http.StatusOK
	} else if disposition != hostidentity.Accept {
		hostIngressError(w, postgres.ErrHostSessionRejected)
		return
	}
	if recordedAt.IsZero() {
		hostIngressError(w, postgres.ErrHostSessionRejected)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Disposition hostidentity.Disposition `json:"disposition"`
		RecordedAt  time.Time                `json:"recorded_at"`
	}{disposition, recordedAt})
}

var _ HostSessionIngressRepository = (*postgres.Repository)(nil)
