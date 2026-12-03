package httpapi

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

func TestHostSessionServiceConfig(t *testing.T) {
	authority := newHostCredentialAuthority(t)
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer fixture.Close()
	cert := fixture.TLS.Certificates[0]
	keyDER, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	checkpoint, err := hostidentity.BuildHostRevocationCheckpoint(1, [][]byte{authority.crlDER}, []*x509.Certificate{authority.ca}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	reader := &ingressRuntimeReader{value: checkpoint}
	cfg := HostSessionServiceConfig{
		HostIssuerCAPEM:    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: authority.ca.Raw}),
		AnchorPublicKeyPEM: pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}),
		TrustDomain:        "ccp.example",
		AnchorScope:        "host-service-test",
		MaxObservationAge:  time.Minute,
		Listener: HostSessionListenerOptions{
			CertificatePEM:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}),
			PrivateKeyPEM:   pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
			RefreshInterval: 5 * time.Second,
			RefreshAttempt:  time.Second,
			ShutdownTimeout: 2 * time.Second,
		},
	}
	deps := HostSessionServiceDependencies{
		CheckpointReader: reader,
		AnchorSource:     ingressRuntimeSigner{reader, key},
		Repository:       &hostSessionIngressRepositoryStub{},
		Now:              time.Now,
	}
	svc, err := NewHostSessionService(cfg, deps)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	svc.HealthHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatal("assembly authorized before first independent refresh")
	}
	for _, tc := range []struct {
		name string
		edit func(*HostSessionServiceConfig, *HostSessionServiceDependencies)
	}{
		{"missing-ca", func(c *HostSessionServiceConfig, _ *HostSessionServiceDependencies) { c.HostIssuerCAPEM = nil }},
		{"trailing-ca-garbage", func(c *HostSessionServiceConfig, _ *HostSessionServiceDependencies) {
			c.HostIssuerCAPEM = append(append([]byte(nil), c.HostIssuerCAPEM...), []byte("unexpected")...)
		}},
		{"missing-anchor", func(c *HostSessionServiceConfig, _ *HostSessionServiceDependencies) { c.AnchorPublicKeyPEM = nil }},
		{"private-anchor", func(c *HostSessionServiceConfig, _ *HostSessionServiceDependencies) {
			c.AnchorPublicKeyPEM = c.Listener.PrivateKeyPEM
		}},
		{"unsafe-budget", func(c *HostSessionServiceConfig, _ *HostSessionServiceDependencies) {
			c.Listener.RefreshInterval = c.MaxObservationAge
		}},
		{"nil-reader", func(_ *HostSessionServiceConfig, d *HostSessionServiceDependencies) {
			d.CheckpointReader = (*ingressRuntimeReader)(nil)
		}},
		{"missing-source", func(_ *HostSessionServiceConfig, d *HostSessionServiceDependencies) { d.AnchorSource = nil }},
		{"missing-repository", func(_ *HostSessionServiceConfig, d *HostSessionServiceDependencies) { d.Repository = nil }},
		{"missing-clock", func(_ *HostSessionServiceConfig, d *HostSessionServiceDependencies) { d.Now = nil }},
		{"invalid-scope", func(c *HostSessionServiceConfig, _ *HostSessionServiceDependencies) { c.AnchorScope = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, d := cfg, deps
			tc.edit(&c, &d)
			if got, err := NewHostSessionService(c, d); got != nil || err == nil {
				t.Fatal("invalid startup configuration accepted")
			}
		})
	}
}
