package httpapi

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

func TestHostRevocationAnchorListenerLifecycle(t *testing.T) {
	issuer := newHostCredentialAuthority(t)
	transportCA := newHostCredentialAuthority(t)
	client := transportCA.issue(t, "spiffe://ccp.example/host/runtime-listener", 21)
	foreign := transportCA.issue(t, "spiffe://ccp.example/host/foreign-listener", 22)
	checkpoint, err := hostidentity.BuildHostRevocationCheckpoint(1, [][]byte{issuer.crlDER}, []*x509.Certificate{issuer.ca}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	reader := &ingressRuntimeReader{value: checkpoint}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const scope = "anchor-listener-fixture"
	signer, err := hostidentity.NewHostRevocationAnchorSigner(reader, key, scope, []*x509.Certificate{issuer.ca}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer fixture.Close()
	serverCert := fixture.TLS.Certificates[0]
	keyDER, err := x509.MarshalPKCS8PrivateKey(serverCert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	opts := HostRevocationAnchorListenerOptions{
		CertificatePEM:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverCert.Certificate[0]}),
		PrivateKeyPEM:   pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
		ClientRoots:     transportCA.roots,
		ClientLeaf:      sha256.Sum256(client.Certificate[0]),
		Scope:           scope,
		AttemptTimeout:  time.Second,
		ShutdownTimeout: 2 * time.Second,
	}
	invalid := opts
	invalid.ClientRoots = nil
	if got, err := NewHostRevocationAnchorListener(signer, invalid); got != nil || err == nil {
		t.Fatal("listener accepted missing explicit client roots")
	}
	invalid = opts
	invalid.PrivateKeyPEM = nil
	if got, err := NewHostRevocationAnchorListener(signer, invalid); got != nil || err == nil {
		t.Fatal("listener accepted missing TLS key")
	}
	l, err := NewHostRevocationAnchorListener(signer, opts)
	if err != nil {
		t.Fatal(err)
	}
	status := func() int {
		w := httptest.NewRecorder()
		l.HealthHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/livez", nil))
		return w.Code
	}
	if status() != http.StatusServiceUnavailable {
		t.Fatal("unstarted listener reported live")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- l.Serve(ctx, ln) }()
	roots := x509.NewCertPool()
	roots.AddCert(fixture.Certificate())
	base := "https://" + ln.Addr().String()
	source, err := NewHostRevocationAnchorHTTPS(base, scope, roots, client, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer source.CloseIdleConnections()
	runtime, err := hostidentity.NewHostRevocationRuntime(reader, source, pub, scope, []*x509.Certificate{issuer.ca}, time.Minute, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close(context.Background())
	if err := runtime.Refresh(ctx); err != nil || !runtime.Ready() || status() != http.StatusNoContent {
		t.Fatalf("listener failed actual network verification: %v", err)
	}
	var nonce [32]byte
	nonce[0] = 1
	other, err := NewHostRevocationAnchorHTTPS(base, scope, roots, foreign, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer other.CloseIdleConnections()
	if _, err := other.ReadAnchor(ctx, scope, nonce); err == nil {
		t.Fatal("listener accepted foreign leaf")
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{client},
	}}
	defer tr.CloseIdleConnections()
	hc := &http.Client{Transport: tr, Timeout: time.Second}
	resp, err := hc.Get(base + "/livez")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatal("operator health route exposed on authority port")
	}
	trNoCert := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots}}
	defer trNoCert.CloseIdleConnections()
	anonymous := &http.Client{Transport: trNoCert, Timeout: time.Second}
	if resp, err := anonymous.Post(base+hostRevocationAnchorPath, "application/octet-stream", bytes.NewReader(nonce[:])); err == nil {
		_ = resp.Body.Close()
		t.Fatal("TLS connection accepted without client certificate")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("authority shutdown did not finish")
	}
	if status() != http.StatusServiceUnavailable {
		t.Fatal("closed listener reported live")
	}
	if _, err := source.ReadAnchor(context.Background(), scope, nonce); err == nil {
		t.Fatal("closed listener returned a proof")
	}
	second, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if err := l.Serve(context.Background(), second); err == nil {
		t.Fatal("closed listener reopened")
	}
	t.Log("host_anchor_listener=PASS tls=1.3 pinned_leaf=true anonymous=denied health=isolated shutdown=closed production=false")
}
