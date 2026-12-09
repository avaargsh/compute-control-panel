package httpapi

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"sync/atomic"
	"time"
)

// WorkloadMTLSOptions is explicitly provisioned by the deployment owner.
// ClientRoots must be dedicated to the authorized workload service identities.
type WorkloadMTLSOptions struct {
	CertificatePEM []byte
	PrivateKeyPEM  []byte
	ClientRoots    *x509.CertPool
	TrustDomain    string
}

// WorkloadMTLSDependencies reuses the existing Workload API contracts.
// Authenticators in the three route dependencies must be unset: the server
// constructs a single SPIFFE authenticator backed by IdentityResolver.
type WorkloadMTLSDependencies struct {
	IdentityResolver WorkloadIdentityResolver
	Create           WorkloadCreateDependencies
	Read             WorkloadReadDependencies
	Delete           WorkloadDeleteDependencies
}

// NewWorkloadMTLSServer prepares an explicitly configured HTTPS server, not
// a default listener. The composition owner must call ServeTLS, supervise the
// durable dependencies and worker lifecycle, set ready only when usable, and
// clear it before draining. A valid TLS certificate alone is not permission
// to create/read/delete a Workload; the existing authorizers remain required.
func NewWorkloadMTLSServer(ready *atomic.Bool, deps WorkloadMTLSDependencies, opts WorkloadMTLSOptions) (*http.Server, error) {
	if ready == nil || opts.ClientRoots == nil || opts.ClientRoots.Equal(x509.NewCertPool()) {
		return nil, errors.New("workload HTTPS requires readiness and explicit client trust roots")
	}
	if deps.Create.Authenticator != nil || deps.Read.Authenticator != nil || deps.Delete.Authenticator != nil {
		return nil, errors.New("workload HTTPS constructs its own SPIFFE authenticator")
	}
	for _, dependency := range []any{deps.IdentityResolver,
		deps.Create.Authorizer, deps.Create.ProviderSelector, deps.Create.Repository,
		deps.Read.Authorizer, deps.Read.Repository, deps.Delete.Authorizer, deps.Delete.Repository} {
		if missingProviderManagementDependency(dependency) {
			return nil, errors.New("workload HTTPS requires explicit identity, policy, provider and repository dependencies")
		}
	}
	cert, err := tls.X509KeyPair(opts.CertificatePEM, opts.PrivateKeyPEM)
	if err != nil {
		return nil, errors.New("invalid workload HTTPS server identity")
	}
	auth, err := NewSPIFFEWorkloadAuthenticator(opts.TrustDomain, deps.IdentityResolver)
	if err != nil {
		return nil, err
	}
	deps.Create.Authenticator = auth
	deps.Read.Authenticator = auth
	deps.Delete.Authenticator = auth
	api, err := NewWorkloadAPIHandler(deps.Create, deps.Read, deps.Delete)
	if err != nil {
		return nil, err
	}
	admit := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ready.Load() {
			writeWorkloadAPIError(w, http.StatusServiceUnavailable, "WORKLOAD_API_UNAVAILABLE", "The Workload API is not ready")
			return
		}
		api.ServeHTTP(w, r)
	})
	mux := http.NewServeMux()
	mux.Handle("/api/v1/workloads", admit)
	mux.Handle(workloadReadRoutePrefix, admit)
	mux.Handle("/", Handler(ready))
	return &http.Server{
		Handler: mux,
		TLSConfig: &tls.Config{
			MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert,
			ClientCAs: opts.ClientRoots.Clone(), Certificates: []tls.Certificate{cert},
		},
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 16,
	}, nil
}
