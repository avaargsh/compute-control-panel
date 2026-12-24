package httpapi

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

// HostSessionListenerOptions contains explicitly provisioned server identity
// and local lifecycle budgets. No default identity or static CRL fallback.
type HostSessionListenerOptions struct {
	CertificatePEM  []byte
	PrivateKeyPEM   []byte
	RefreshInterval time.Duration
	RefreshAttempt  time.Duration
	ShutdownTimeout time.Duration
}

// HostSessionListener is an isolated, single-use host-only HTTPS server.
// The caller must exclusively own the supplied runtime and bind a dedicated
// plain TCP listener. No main API routes or operator health routes are mounted.
type HostSessionListener struct {
	runtime *hostidentity.HostRevocationRuntime
	server  *http.Server
	opts    HostSessionListenerOptions
	started atomic.Bool
	serving atomic.Bool
}

func NewHostSessionListener(deps HostSessionIngressDependencies, opts HostSessionListenerOptions) (*HostSessionListener, error) {
	if deps.HostRevocationRuntime == nil || deps.HostRevocationRuntime.Ready() || deps.HostRevocationRuntime.Running() ||
		opts.RefreshInterval <= 0 || opts.RefreshAttempt <= 0 || opts.ShutdownTimeout <= 0 {
		return nil, errors.New("host listener requires exclusive initially unready runtime and positive lifecycle budgets")
	}
	handler, err := NewHostSessionIngressHandler(deps)
	if err != nil {
		return nil, err
	}
	cert, err := tls.X509KeyPair(opts.CertificatePEM, opts.PrivateKeyPEM)
	if err != nil {
		return nil, errors.New("invalid dedicated host listener TLS identity")
	}
	l := &HostSessionListener{
		runtime: deps.HostRevocationRuntime,
		opts: HostSessionListenerOptions{
			RefreshInterval: opts.RefreshInterval, RefreshAttempt: opts.RefreshAttempt, ShutdownTimeout: opts.ShutdownTimeout,
		},
	}
	l.server = &http.Server{
		TLSConfig: &tls.Config{
			MinVersion:   tls.VersionTLS13,
			ClientAuth:   tls.RequireAndVerifyClientCert,
			ClientCAs:    deps.HostTrustRoots.Clone(),
			Certificates: []tls.Certificate{cert},
		},
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    16 * 1024,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if (r.URL.Path == hostSessionStartPath || r.URL.Path == hostHeartbeatPath) && !l.ready() {
				w.Header().Set("Cache-Control", "no-store")
				writeWorkloadAPIError(w, http.StatusServiceUnavailable, "HOST_SESSION_UNAVAILABLE", "Host session authorization unavailable")
				return
			}
			handler.ServeHTTP(w, r)
		}),
	}
	return l, nil
}

func (l *HostSessionListener) ready() bool {
	return l != nil && l.serving.Load() && l.runtime.Running() && l.runtime.Ready()
}

// HealthHandler is for separately provisioned operator access only. It
// exposes no certificate, checkpoint, subject, or authority error details.
// Liveness here describes the supervised listener and refresh loop, not
// remote database health. Readiness additionally requires a usable CRL.
func (l *HostSessionListener) HealthHandler() http.Handler {
	mux := http.NewServeMux()
	status := func(w http.ResponseWriter, ok bool) {
		w.Header().Set("Cache-Control", "no-store")
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) {
		status(w, l != nil && l.serving.Load() && l.runtime.Running())
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		status(w, l.ready())
	})
	return mux
}

// Serve owns ln after successful admission, runs the refresh supervisor and
// HTTPS server together, and returns only after shutdown is confirmed or a
// bounded drain fails. This does not mount a production listener by itself.
func (l *HostSessionListener) Serve(ctx context.Context, ln net.Listener) error {
	if l == nil || ctx == nil || ctx.Err() != nil || ln == nil || l.runtime == nil ||
		l.runtime.Ready() || l.runtime.Running() || !l.started.CompareAndSwap(false, true) {
		return errors.New("invalid or already used host listener")
	}
	defer ln.Close()
	life, cancel := context.WithCancel(ctx)
	defer cancel()
	l.serving.Store(true)
	serveDone := make(chan error, 1)
	runDone := make(chan error, 1)
	go func() { serveDone <- l.server.ServeTLS(ln, "", "") }()
	go func() { runDone <- l.runtime.Run(life, l.opts.RefreshInterval, l.opts.RefreshAttempt) }()
	var serveErr, runErr error
	var serverExited, runtimeExited bool
	select {
	case <-ctx.Done():
	case serveErr = <-serveDone:
		serverExited = true
	case runErr = <-runDone:
		runtimeExited = true
	}

	l.serving.Store(false)
	cancel()
	drain, stop := context.WithTimeout(context.Background(), l.opts.ShutdownTimeout)
	defer stop()
	runtimeErr := l.runtime.Close(drain)
	shutdownErr := l.server.Shutdown(drain)
	if shutdownErr != nil {
		_ = l.server.Close()
	}
	if !serverExited {
		select {
		case serveErr = <-serveDone:
		case <-drain.Done():
			serveErr = drain.Err()
		}
	}
	if !runtimeExited {
		select {
		case runErr = <-runDone:
		case <-drain.Done():
			runErr = drain.Err()
		}
	}
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	return errors.Join(serveErr, runErr, runtimeErr, shutdownErr)
}
