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

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

// HostRevocationAnchorListenerOptions contains only the dedicated authority
// server TLS identity, authorized client leaf and explicit time budgets.
type HostRevocationAnchorListenerOptions struct {
	CertificatePEM  []byte
	PrivateKeyPEM   []byte
	ClientRoots     *x509.CertPool
	ClientLeaf      [32]byte
	Scope           string
	AttemptTimeout  time.Duration
	ShutdownTimeout time.Duration
}

// HostRevocationAnchorListener is a single-use dedicated signing listener.
// The caller provisions its independent signer and an exclusive plain TCP
// listener. No business API, publication API or operator health is mounted.
type HostRevocationAnchorListener struct {
	server   *http.Server
	handler  http.Handler
	shutdown time.Duration
	started  atomic.Bool
	serving  atomic.Bool
}

func NewHostRevocationAnchorListener(signer *hostidentity.HostRevocationAnchorSigner, opts HostRevocationAnchorListenerOptions) (*HostRevocationAnchorListener, error) {
	if opts.ClientRoots == nil || opts.ShutdownTimeout <= 0 || opts.ShutdownTimeout > 30*time.Second {
		return nil, errors.New("invalid dedicated anchor listener configuration")
	}
	handler, err := NewHostRevocationAnchorHandler(signer, opts.Scope, opts.ClientLeaf, opts.AttemptTimeout)
	if err != nil {
		return nil, err
	}
	cert, err := tls.X509KeyPair(opts.CertificatePEM, opts.PrivateKeyPEM)
	if err != nil {
		return nil, errors.New("invalid dedicated anchor listener TLS identity")
	}
	l := &HostRevocationAnchorListener{handler: handler, shutdown: opts.ShutdownTimeout}
	l.server = &http.Server{
		TLSConfig: &tls.Config{
			MinVersion:   tls.VersionTLS13,
			ClientAuth:   tls.RequireAndVerifyClientCert,
			ClientCAs:    opts.ClientRoots.Clone(),
			Certificates: []tls.Certificate{cert},
		},
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      5*time.Second + opts.AttemptTimeout,
		IdleTimeout:       15 * time.Second,
		MaxHeaderBytes:    8 * 1024,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !l.serving.Load() {
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			l.handler.ServeHTTP(w, r)
		}),
	}
	return l, nil
}

// HealthHandler exposes local lifecycle liveness, not database readiness
// or a signed statement of authority health. It is not on the signing port.
func (l *HostRevocationAnchorListener) HealthHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if l == nil || !l.serving.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

// Serve takes ownership of ln on successful admission. Closing admission
// also cancels active request contexts before the bounded HTTP drain.
// A failed drain is returned as an error, not claimed as clean shutdown.
func (l *HostRevocationAnchorListener) Serve(ctx context.Context, ln net.Listener) error {
	if l == nil || l.server == nil || ctx == nil || ctx.Err() != nil || ln == nil ||
		!l.started.CompareAndSwap(false, true) {
		return errors.New("invalid or already used anchor listener")
	}
	defer ln.Close()
	life, cancel := context.WithCancel(ctx)
	defer cancel()
	l.server.BaseContext = func(net.Listener) context.Context { return life }
	l.serving.Store(true)
	done := make(chan error, 1)
	go func() { done <- l.server.ServeTLS(ln, "", "") }()
	var serveErr error
	exited := false
	select {
	case <-ctx.Done():
	case serveErr = <-done:
		exited = true
	}
	l.serving.Store(false)
	cancel()
	drain, stop := context.WithTimeout(context.Background(), l.shutdown)
	defer stop()
	shutdownErr := l.server.Shutdown(drain)
	if shutdownErr != nil {
		_ = l.server.Close()
	}
	if !exited {
		select {
		case serveErr = <-done:
		case <-drain.Done():
			serveErr = drain.Err()
		}
	}
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	return errors.Join(serveErr, shutdownErr)
}
