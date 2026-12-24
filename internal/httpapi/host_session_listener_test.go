package httpapi

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

func TestHostSessionListenerLifecycle(t *testing.T) {
	authority := newHostCredentialAuthority(t)
	hostCert := authority.issue(t, hostSessionIngressSubject, 79)
	runtime, _ := newIngressRevocationRuntime(t, authority)
	now := time.Now().UTC()
	repo := &hostSessionIngressRepositoryStub{
		fence: hostidentity.SessionFence{
			Binding: hostidentity.Binding{HostID: "machine-001", ProviderID: "provider-001", ClusterScope: "cluster-001", NodeUID: "node-uid-001", Subject: hostSessionIngressSubject},
			Epoch:   1, SessionID: "hs_listener_fixture", IssuedAt: now, ExpiresAt: now.Add(time.Minute),
		},
	}
	// Reuse httptest's loopback server identity only as a disposable TLS
	// fixture. The listener under test must construct its own TLS policy.
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer fixture.Close()
	serverCert := fixture.TLS.Certificates[0]
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverCert.Certificate[0]})
	keyDER, err := x509.MarshalPKCS8PrivateKey(serverCert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	deps := HostSessionIngressDependencies{
		HostTrustRoots: authority.roots, HostTrustDomain: "ccp.example",
		HostRevocationRuntime: runtime, Now: time.Now, Repository: repo,
	}
	opts := HostSessionListenerOptions{
		CertificatePEM: certPEM, PrivateKeyPEM: keyPEM,
		RefreshInterval: 10 * time.Second, RefreshAttempt: time.Second, ShutdownTimeout: 2 * time.Second,
	}
	static := deps
	static.HostRevocationRuntime = nil
	static.HostRevocationCRLs = [][]byte{authority.crlDER}
	static.HostRevocationIssuerCertificates = []*x509.Certificate{authority.ca}
	if _, err := NewHostSessionListener(static, opts); err == nil {
		t.Fatal("managed listener accepted static CRL fallback")
	}
	listener, err := NewHostSessionListener(deps, opts)
	if err != nil {
		t.Fatal(err)
	}
	health := func(path string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		listener.HealthHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("health %s: got %d want %d", path, w.Code, want)
		}
	}
	health("/readyz", http.StatusServiceUnavailable)
	health("/livez", http.StatusServiceUnavailable)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- listener.Serve(ctx, ln) }()
	wait := time.NewTicker(5 * time.Millisecond)
	defer wait.Stop()
	for {
		w := httptest.NewRecorder()
		listener.HealthHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if w.Code == http.StatusNoContent {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("listener stopped before ready: %v", err)
		case <-ctx.Done():
			t.Fatal("listener did not become ready")
		case <-wait.C:
		}
	}
	health("/livez", http.StatusNoContent)
	health("/readyz", http.StatusNoContent)
	client := func(cert *tls.Certificate, version uint16) *http.Client {
		t.Helper()
		transport := fixture.Client().Transport.(*http.Transport).Clone()
		transport.TLSClientConfig = transport.TLSClientConfig.Clone()
		transport.TLSClientConfig.MinVersion = version
		transport.TLSClientConfig.MaxVersion = version
		if cert != nil {
			transport.TLSClientConfig.Certificates = []tls.Certificate{*cert}
		}
		t.Cleanup(transport.CloseIdleConnections)
		return &http.Client{Transport: transport, Timeout: time.Second}
	}
	base := "https://" + ln.Addr().String()
	start := func(c *http.Client) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+hostSessionStartPath, strings.NewReader(`{"expected_epoch":0,"ttl_seconds":60}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "listener-fixture")
		return c.Do(req)
	}
	for _, tc := range []*http.Client{client(nil, tls.VersionTLS13), client(&hostCert, tls.VersionTLS12)} {
		if resp, err := start(tc); err == nil {
			resp.Body.Close()
			t.Fatal("listener accepted missing client identity or legacy TLS")
		}
	}
	if calls, _ := repo.observedStart(); calls != 0 {
		t.Fatal("rejected transport reached repository")
	}
	trusted := client(&hostCert, tls.VersionTLS13)
	resp, err := start(trusted)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if calls, _ := repo.observedStart(); resp.StatusCode != http.StatusCreated || calls != 1 || resp.TLS == nil || resp.TLS.Version != tls.VersionTLS13 {
		t.Fatalf("valid host start status=%d calls=%d", resp.StatusCode, calls)
	}
	resp, err = trusted.Get(base + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatal("operator health mounted on host listener")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("listener failed to drain")
	}
	health("/readyz", http.StatusServiceUnavailable)
	health("/livez", http.StatusServiceUnavailable)
	if runtime.Ready() || runtime.Refresh(context.Background()) == nil {
		t.Fatal("stopped listener left runtime open")
	}
}
