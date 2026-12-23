package httpapi

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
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
// Authenticators in all route dependencies must be unset: the server
// constructs a single SPIFFE authenticator backed by IdentityResolver.
type WorkloadMTLSDependencies struct {
	IdentityResolver WorkloadIdentityResolver
	Create           WorkloadCreateDependencies
	Read             WorkloadReadDependencies
	Delete           WorkloadDeleteDependencies
	// List is opt-in; nil retains the existing collection POST-only API.
	List *WorkloadListDependencies
	// Optional local candidate, isolated by exact Guard identity and tenant.
	ProtectedComputeBindingCandidate *ProtectedComputeBindingCandidateOptions
}

// NewWorkloadMTLSServer prepares an explicitly configured HTTPS server, not
// a default listener. The composition owner may use ServeWorkloadMTLS, supervise the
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
	if deps.List != nil {
		list := *deps.List
		if list.Authenticator != nil {
			return nil, errors.New("workload HTTPS constructs its own SPIFFE authenticator")
		}
		list.Authenticator = auth
		listHandler, err := NewWorkloadListHandler(list)
		if err != nil {
			return nil, err
		}
		api = withWorkloadListRoute(api, listHandler)
	}
	admit := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ready.Load() {
			writeWorkloadAPIError(w, http.StatusServiceUnavailable, "WORKLOAD_API_UNAVAILABLE", "The Workload API is not ready")
			return
		}
		api.ServeHTTP(w, r)
	})
	mux := http.NewServeMux()
	if deps.ProtectedComputeBindingCandidate != nil {
		binding, err := NewProtectedComputeBindingCandidateHandler(*deps.ProtectedComputeBindingCandidate)
		if err != nil {
			return nil, err
		}
		mux.Handle(ProtectedComputeBindingCandidatePath, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !ready.Load() {
				writeWorkloadAPIError(w, http.StatusServiceUnavailable, "AUTHORITY_UNAVAILABLE", "Workload API is not ready")
				return
			}
			binding.ServeHTTP(w, r)
		}))
	}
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

// ServeWorkloadMTLS owns the supplied listener until return and supervises the
// existing HTTPS server. The caller controls readiness based on durable
// dependency and worker health; this function never grants readiness itself.
// On shutdown or startup failure it clears readiness and closes the listener.
func ServeWorkloadMTLS(ctx context.Context, listener net.Listener, ready *atomic.Bool, deps WorkloadMTLSDependencies, opts WorkloadMTLSOptions) error {
	if ready != nil {
		defer ready.Store(false)
	}
	if listener == nil {
		return errors.New("workload HTTPS requires a listener")
	}
	defer listener.Close()
	if ctx == nil {
		return errors.New("workload HTTPS requires a lifecycle context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	server, err := NewWorkloadMTLSServer(ready, deps, opts)
	if err != nil {
		return err
	}
	stopped := make(chan error, 1)
	go func() { stopped <- server.ServeTLS(listener, "", "") }()
	var serveErr error
	serving := true
	select {
	case serveErr = <-stopped:
		serving = false
	case <-ctx.Done():
	}
	ready.Store(false)
	drain, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	shutdownErr := server.Shutdown(drain)
	if shutdownErr != nil {
		_ = server.Close()
	}
	if serving {
		serveErr = <-stopped
	}
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	return errors.Join(serveErr, shutdownErr)
}
