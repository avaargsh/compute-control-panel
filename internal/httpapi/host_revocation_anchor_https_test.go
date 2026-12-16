package httpapi

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

func TestHostRevocationAnchorHTTPS(t *testing.T) {
	issuer := newHostCredentialAuthority(t)
	transportCA := newHostCredentialAuthority(t)
	cert := transportCA.issue(t, "spiffe://ccp.example/host/runtime-fixture", 17)
	other := transportCA.issue(t, "spiffe://ccp.example/host/other-fixture", 18)
	checkpoint, err := hostidentity.BuildHostRevocationCheckpoint(1, [][]byte{issuer.crlDER}, []*x509.Certificate{issuer.ca}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	reader := &ingressRuntimeReader{value: checkpoint}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const scope = "anchor-https-fixture"
	signer, err := hostidentity.NewHostRevocationAnchorSigner(reader, key, scope, []*x509.Certificate{issuer.ca}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := NewHostRevocationAnchorHandler(signer, scope, sha256.Sum256(cert.Certificate[0]), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{
		MinVersion: tls.VersionTLS13,
		ClientAuth: tls.RequireAndVerifyClientCert,
		ClientCAs:  transportCA.roots,
	}
	server.StartTLS()
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	makeSource := func(clientCert tls.Certificate) *HostRevocationAnchorHTTPS {
		t.Helper()
		source, err := NewHostRevocationAnchorHTTPS(server.URL, scope, roots, clientCert, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(source.CloseIdleConnections)
		return source
	}
	source := makeSource(cert)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var nonce [32]byte
	nonce[0] = 1
	proof, err := source.ReadAnchor(ctx, scope, nonce)
	if err != nil || proof.Anchor != checkpoint.Anchor {
		t.Fatalf("valid proof rejected: %v", err)
	}
	nonce[0] = 2
	next, err := source.ReadAnchor(ctx, scope, nonce)
	if err != nil || next.Anchor != checkpoint.Anchor || next.Signature == proof.Signature {
		t.Fatal("distinct challenge did not produce distinct proof")
	}
	runtime, err := hostidentity.NewHostRevocationRuntime(reader, source, pub, scope, []*x509.Certificate{issuer.ca}, time.Minute, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.Refresh(ctx); err != nil || !runtime.Ready() {
		t.Fatalf("network-backed runtime unavailable: %v", err)
	}
	if _, err := makeSource(other).ReadAnchor(ctx, scope, nonce); err == nil {
		t.Fatal("unregistered client certificate accepted")
	}
	if _, err := source.ReadAnchor(ctx, "wrong-scope", nonce); err == nil {
		t.Fatal("wrong scope accepted")
	}
	if _, err := source.ReadAnchor(ctx, scope, [32]byte{}); err == nil {
		t.Fatal("zero challenge accepted")
	}
	req := httptest.NewRequest(http.MethodPost, hostRevocationAnchorPath, bytes.NewReader(nonce[:]))
	req.Header.Set("Content-Type", "application/octet-stream")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatal("plaintext handler call accepted")
	}
	cancel()
	if _, err := source.ReadAnchor(ctx, scope, nonce); err == nil {
		t.Fatal("cancelled network read accepted")
	}
	t.Log("host_anchor_https=PASS tls=1.3 client=explicit leaf=bound challenge=verified runtime=ready production=false")
}
