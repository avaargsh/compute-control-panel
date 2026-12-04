package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/httpapi"
)

type blockingAnchorAuthority struct {
	started chan struct{}
	once    sync.Once
}

func (a *blockingAnchorAuthority) Load(ctx context.Context) (hostidentity.HostRevocationCheckpoint, error) {
	a.once.Do(func() { close(a.started) })
	<-ctx.Done()
	return hostidentity.HostRevocationCheckpoint{}, ctx.Err()
}

func (a *blockingAnchorAuthority) CompareAndSwap(context.Context, hostidentity.HostRevocationCheckpointAnchor, hostidentity.HostRevocationCheckpoint) (bool, error) {
	return false, hostidentity.ErrHostRevocationCheckpointAuthority
}

var _ hostidentity.HostRevocationCheckpointAuthority = (*blockingAnchorAuthority)(nil)

func TestServeAuthorityListenersLifecycle(t *testing.T) {
	_, _, hostCAPEM, _ := newAnchorProcessTestCA(t, "host issuer")
	clientCA, clientCAKey, _, clientRoots := newAnchorProcessTestCA(t, "runtime client")
	clientCert := newAnchorProcessTestClient(t, clientCA, clientCAKey, 2)

	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	serverCert := fixture.TLS.Certificates[0]
	serverRoots := x509.NewCertPool()
	serverRoots.AddCert(fixture.Certificate())
	serverKeyDER, err := x509.MarshalPKCS8PrivateKey(serverCert.PrivateKey)
	fixture.Close()
	if err != nil {
		t.Fatal(err)
	}
	_, anchorKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	anchorKeyDER, err := x509.MarshalPKCS8PrivateKey(anchorKey)
	if err != nil {
		t.Fatal(err)
	}

	const scope = "standalone-authority-lifecycle-test"
	authority := &blockingAnchorAuthority{started: make(chan struct{})}
	service, err := httpapi.NewHostRevocationAnchorService(
		httpapi.HostRevocationAnchorServiceConfig{
			HostIssuerCAPEM:     hostCAPEM,
			AnchorPrivateKeyPEM: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: anchorKeyDER}),
			AnchorScope:         scope,
			Listener: httpapi.HostRevocationAnchorListenerOptions{
				CertificatePEM:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverCert.Certificate[0]}),
				PrivateKeyPEM:   pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: serverKeyDER}),
				ClientRoots:     clientRoots,
				ClientLeaf:      sha256.Sum256(clientCert.Certificate[0]),
				Scope:           scope,
				AttemptTimeout:  5 * time.Second,
				ShutdownTimeout: 2 * time.Second,
			},
		},
		httpapi.HostRevocationAnchorServiceDependencies{
			CheckpointAuthority: authority,
			Now:                 time.Now,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	signingListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	healthListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = signingListener.Close()
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serveAuthorityListeners(ctx, service, signingListener, healthListener)
	}()

	healthClient := &http.Client{Timeout: time.Second}
	healthURL := "http://" + healthListener.Addr().String() + "/livez"
	healthDeadline := time.Now().Add(2 * time.Second)
	for {
		resp, requestErr := healthClient.Get(healthURL)
		if requestErr == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusNoContent {
				break
			}
			if resp.StatusCode != http.StatusServiceUnavailable {
				cancel()
				t.Fatalf("unexpected health status before admission: %d", resp.StatusCode)
			}
		}
		if time.Now().After(healthDeadline) {
			cancel()
			t.Fatal("authority health listener did not become live")
		}
		time.Sleep(10 * time.Millisecond)
	}

	transport := &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion:   tls.VersionTLS13,
		RootCAs:      serverRoots,
		Certificates: []tls.Certificate{clientCert},
	}}
	defer transport.CloseIdleConnections()
	signingClient := &http.Client{Transport: transport, Timeout: 6 * time.Second}
	var nonce [32]byte
	nonce[0] = 1
	request, err := http.NewRequest(http.MethodPost,
		"https://"+signingListener.Addr().String()+"/internal/v1/host-revocation/anchor",
		bytes.NewReader(nonce[:]))
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/octet-stream")
	type requestResult struct {
		status int
		err    error
	}
	requestDone := make(chan requestResult, 1)
	go func() {
		resp, requestErr := signingClient.Do(request)
		result := requestResult{err: requestErr}
		if resp != nil {
			result.status = resp.StatusCode
			_ = resp.Body.Close()
		}
		requestDone <- result
	}()
	select {
	case <-authority.started:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("mTLS request did not reach the authority reader")
	}

	cancel()
	select {
	case result := <-requestDone:
		if result.err == nil && result.status != http.StatusServiceUnavailable {
			t.Fatalf("cancelled authority read did not fail closed: status=%d", result.status)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight signing request outlived cancellation")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("authority listeners did not shut down cleanly: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("authority listeners exceeded bounded shutdown")
	}
	if resp, err := healthClient.Get(healthURL); err == nil {
		_ = resp.Body.Close()
		t.Fatal("health listener remained reachable after shutdown")
	}
	t.Log("host_anchor_process_lifecycle=PASS health=loopback mTLS=verified inflight=cancelled shutdown=bounded")
}

func newAnchorProcessTestCA(t *testing.T, commonName string) (*x509.Certificate, ed25519.PrivateKey, []byte, *x509.CertPool) {
	t.Helper()
	now := time.Now().UTC()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		SubjectKeyId:          []byte{1, 2, 3, 4},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, publicKey, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	return cert, privateKey, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), roots
}

func newAnchorProcessTestClient(t *testing.T, ca *x509.Certificate, caKey ed25519.PrivateKey, serial int64) tls.Certificate {
	t.Helper()
	now := time.Now().UTC()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	uri, err := url.Parse("spiffe://ccp.example/host/anchor-process-test")
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		URIs:         []*url.URL{uri},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca, publicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der, ca.Raw}, PrivateKey: privateKey, Leaf: leaf}
}
