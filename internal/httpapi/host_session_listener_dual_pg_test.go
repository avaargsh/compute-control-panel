package httpapi

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type managedDualHostSessionListener struct {
	listener  *HostSessionListener
	base      string
	transport *http.Transport
	cancel    context.CancelFunc
	done      chan struct{}
	err       error
}

func startManagedDualHostSessionListener(t *testing.T, ctx context.Context, deps HostSessionIngressDependencies) *managedDualHostSessionListener {
	t.Helper()
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(fixture.Close)
	cert := fixture.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	opts := HostSessionListenerOptions{
		CertificatePEM:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}),
		PrivateKeyPEM:   pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}),
		RefreshInterval: 3 * time.Second,
		RefreshAttempt:  time.Second,
		ShutdownTimeout: 3 * time.Second,
	}
	listener, err := NewHostSessionListener(deps, opts)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(ctx)
	l := &managedDualHostSessionListener{
		listener: listener, base: "https://" + ln.Addr().String(),
		transport: fixture.Client().Transport.(*http.Transport).Clone(),
		cancel:    cancel, done: make(chan struct{}),
	}
	t.Cleanup(func() { l.close(t) })
	go func() {
		defer close(l.done)
		defer ln.Close()
		l.err = listener.Serve(life, ln)
	}()
	return l
}

func (l *managedDualHostSessionListener) client(t *testing.T, cert tls.Certificate) *http.Client {
	t.Helper()
	tr := l.transport.Clone()
	tr.TLSClientConfig = tr.TLSClientConfig.Clone()
	tr.TLSClientConfig.MinVersion = tls.VersionTLS13
	tr.TLSClientConfig.MaxVersion = tls.VersionTLS13
	tr.TLSClientConfig.Certificates = []tls.Certificate{cert}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 2 * time.Second}
}

func (l *managedDualHostSessionListener) status(path string) int {
	w := httptest.NewRecorder()
	l.listener.HealthHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w.Code
}

func (l *managedDualHostSessionListener) waitReady(t *testing.T, ctx context.Context, ready bool) {
	t.Helper()
	want := http.StatusServiceUnavailable
	if ready {
		want = http.StatusNoContent
	}
	budget, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if l.status("/readyz") == want {
			return
		}
		select {
		case <-l.done:
			t.Fatalf("managed listener stopped unexpectedly: %v", l.err)
		case <-budget.Done():
			t.Fatalf("managed listener readiness did not become %t", ready)
		case <-tick.C:
		}
	}
}

func (l *managedDualHostSessionListener) requireLive(t *testing.T) {
	t.Helper()
	if l.status("/livez") != http.StatusNoContent {
		t.Fatal("authority mismatch incorrectly killed the local listener")
	}
}

func (l *managedDualHostSessionListener) close(t *testing.T) {
	t.Helper()
	l.cancel()
	select {
	case <-l.done:
		if l.err != nil {
			t.Errorf("managed listener drain: %v", l.err)
		}
	case <-time.After(5 * time.Second):
		t.Error("managed listener did not drain")
	}
	if l.status("/readyz") != http.StatusServiceUnavailable || l.status("/livez") != http.StatusServiceUnavailable {
		t.Error("stopped listener still reports healthy")
	}
}
