package httpapi

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

type hostAnchorServiceAuthority struct {
	checkpoint hostidentity.HostRevocationCheckpoint
}

func (p *hostAnchorServiceAuthority) Load(ctx context.Context) (hostidentity.HostRevocationCheckpoint, error) {
	if p == nil || ctx == nil || ctx.Err() != nil {
		return hostidentity.HostRevocationCheckpoint{}, hostidentity.ErrHostRevocationCheckpointAuthority
	}
	return p.checkpoint, nil
}

// These composition tests do not publish checkpoints. Any unexpected
// write must fail rather than simulate a successful authority commit.
func (p *hostAnchorServiceAuthority) CompareAndSwap(context.Context, hostidentity.HostRevocationCheckpointAnchor, hostidentity.HostRevocationCheckpoint) (bool, error) {
	return false, hostidentity.ErrHostRevocationCheckpointAuthority
}

var _ hostidentity.HostRevocationCheckpointAuthority = (*hostAnchorServiceAuthority)(nil)

func TestHostRevocationAnchorServiceConfig(t *testing.T) {
	hostCA := newHostCredentialAuthority(t)
	transportCA := newHostCredentialAuthority(t)
	client := transportCA.issue(t, "spiffe://ccp.example/host/anchor-runtime", 44)
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer fixture.Close()
	serverCert := fixture.TLS.Certificates[0]
	serverKeyDER, err := x509.MarshalPKCS8PrivateKey(serverCert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	anchorPublic, anchorPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	anchorKeyDER, err := x509.MarshalPKCS8PrivateKey(anchorPrivate)
	if err != nil {
		t.Fatal(err)
	}
	checkpoint, err := hostidentity.BuildHostRevocationCheckpoint(1, [][]byte{hostCA.crlDER}, []*x509.Certificate{hostCA.ca}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	reader := &hostAnchorServiceAuthority{checkpoint: checkpoint}
	cfg := HostRevocationAnchorServiceConfig{
		HostIssuerCAPEM:     pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: hostCA.ca.Raw}),
		AnchorPrivateKeyPEM: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: anchorKeyDER}),
		AnchorScope:         "authority-service-test",
		Listener: HostRevocationAnchorListenerOptions{
			CertificatePEM:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverCert.Certificate[0]}),
			PrivateKeyPEM:   pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: serverKeyDER}),
			ClientRoots:     transportCA.roots,
			ClientLeaf:      sha256.Sum256(client.Certificate[0]),
			Scope:           "authority-service-test",
			AttemptTimeout:  time.Second,
			ShutdownTimeout: 2 * time.Second,
		},
	}
	deps := HostRevocationAnchorServiceDependencies{CheckpointAuthority: reader, Now: time.Now}
	service, err := NewHostRevocationAnchorService(cfg, deps)
	if err != nil || service == nil {
		t.Fatalf("valid authority service configuration denied: %v", err)
	}
	w := httptest.NewRecorder()
	service.HealthHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/livez", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatal("unstarted authority service reported live")
	}
	for _, tc := range []struct {
		name string
		edit func(*HostRevocationAnchorServiceConfig, *HostRevocationAnchorServiceDependencies)
	}{
		{"missing-issuer", func(c *HostRevocationAnchorServiceConfig, _ *HostRevocationAnchorServiceDependencies) {
			c.HostIssuerCAPEM = nil
		}},
		{"issuer-trailing-data", func(c *HostRevocationAnchorServiceConfig, _ *HostRevocationAnchorServiceDependencies) {
			c.HostIssuerCAPEM = append(append([]byte(nil), c.HostIssuerCAPEM...), []byte("unexpected")...)
		}},
		{"missing-signing-key", func(c *HostRevocationAnchorServiceConfig, _ *HostRevocationAnchorServiceDependencies) {
			c.AnchorPrivateKeyPEM = nil
		}},
		{"public-signing-key", func(c *HostRevocationAnchorServiceConfig, _ *HostRevocationAnchorServiceDependencies) {
			c.AnchorPrivateKeyPEM = pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: mustMarshalPKIX(t, anchorPublic)})
		}},
		{"host-ca-key-reuse", func(c *HostRevocationAnchorServiceConfig, _ *HostRevocationAnchorServiceDependencies) {
			caDER, e := x509.MarshalPKCS8PrivateKey(hostCA.key)
			if e != nil {
				t.Fatal(e)
			}
			c.AnchorPrivateKeyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: caDER})
		}},
		{"missing-scope", func(c *HostRevocationAnchorServiceConfig, _ *HostRevocationAnchorServiceDependencies) {
			c.AnchorScope = ""
		}},
		{"missing-client-roots", func(c *HostRevocationAnchorServiceConfig, _ *HostRevocationAnchorServiceDependencies) {
			c.Listener.ClientRoots = nil
		}},
		{"missing-client-leaf", func(c *HostRevocationAnchorServiceConfig, _ *HostRevocationAnchorServiceDependencies) {
			c.Listener.ClientLeaf = [32]byte{}
		}},
		{"missing-tls-key", func(c *HostRevocationAnchorServiceConfig, _ *HostRevocationAnchorServiceDependencies) {
			c.Listener.PrivateKeyPEM = nil
		}},
		{"nil-authority", func(_ *HostRevocationAnchorServiceConfig, d *HostRevocationAnchorServiceDependencies) {
			d.CheckpointAuthority = nil
		}},
		{"typed-nil-authority", func(_ *HostRevocationAnchorServiceConfig, d *HostRevocationAnchorServiceDependencies) {
			d.CheckpointAuthority = (*hostAnchorServiceAuthority)(nil)
		}},
		{"nil-clock", func(_ *HostRevocationAnchorServiceConfig, d *HostRevocationAnchorServiceDependencies) { d.Now = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, d := cfg, deps
			tc.edit(&c, &d)
			if got, err := NewHostRevocationAnchorService(c, d); got != nil || err == nil {
				t.Fatal("invalid authority service configuration accepted")
			}
		})
	}
}

func mustMarshalPKIX(t *testing.T, key ed25519.PublicKey) []byte {
	t.Helper()
	raw, err := x509.MarshalPKIXPublicKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
