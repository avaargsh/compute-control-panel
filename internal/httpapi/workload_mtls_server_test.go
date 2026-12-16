package httpapi

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

type p03MTLSResolver struct{ principal WorkloadPrincipal }

func (r *p03MTLSResolver) ResolveWorkloadPrincipal(_ context.Context, subject string) (WorkloadPrincipal, error) {
	if subject != r.principal.Subject {
		return WorkloadPrincipal{}, errors.New("unknown identity")
	}
	return r.principal, nil
}

type p03MTLSReadRepository struct{ calls atomic.Int32 }

func (r *p03MTLSReadRepository) GetWorkloadDetails(_ context.Context, tenant, id string) (postgres.WorkloadDetails, error) {
	r.calls.Add(1)
	return postgres.WorkloadDetails{Workload: postgres.Workload{TenantID: tenant, WorkloadID: id, ProjectID: "project-001", DesiredGeneration: 1, Version: 1, DesiredState: "ACTIVE", ObservedPhase: "ACCEPTED"}}, nil
}

type p03MTLSReadAuthorizer struct{}

func (p03MTLSReadAuthorizer) AuthorizeRead(context.Context, WorkloadPrincipal, postgres.Workload) error {
	return nil
}

type p03TestCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func p03NewTestCA(t *testing.T, name string) p03TestCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return p03TestCA{cert, key}
}
func (ca p03TestCA) leaf(t *testing.T, subject string, server bool) ([]byte, []byte, tls.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	if server {
		tmpl.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	} else if subject != "" {
		uri, e := url.Parse(subject)
		if e != nil {
			t.Fatal(e)
		}
		tmpl.URIs = []*url.URL{uri}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	k, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: k})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return certPEM, keyPEM, cert
}
func p03MTLSFixture(t *testing.T) (WorkloadMTLSOptions, WorkloadMTLSDependencies, *atomic.Bool, *p03MTLSReadRepository, p03TestCA) {
	t.Helper()
	ca := p03NewTestCA(t, "workload CA")
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	cert, key, _ := ca.leaf(t, "", true)
	principal, authorizer, selector, acceptance := newAcceptanceFixture()
	principal = WorkloadPrincipal{TenantID: "tenant-001", Subject: "spiffe://cluster.local/ns/agent-runtime/sa/runtime", Service: "agent-runtime", ProjectIDs: []string{"project-001"}}
	_, deleteAuthorizer, deleteRepo := newDeleteFixture()
	repo := &p03MTLSReadRepository{}
	return WorkloadMTLSOptions{CertificatePEM: cert, PrivateKeyPEM: key, ClientRoots: roots, TrustDomain: "cluster.local"}, WorkloadMTLSDependencies{IdentityResolver: &p03MTLSResolver{principal}, Create: WorkloadCreateDependencies{Authorizer: authorizer, ProviderSelector: selector, Repository: acceptance}, Read: WorkloadReadDependencies{Authorizer: p03MTLSReadAuthorizer{}, Repository: repo}, Delete: WorkloadDeleteDependencies{Authorizer: deleteAuthorizer, Repository: deleteRepo}}, &atomic.Bool{}, repo, ca
}
func TestP03WorkloadMTLSServerRejectsIncompleteConfiguration(t *testing.T) {
	cases := []struct {
		name   string
		change func(*WorkloadMTLSOptions, *WorkloadMTLSDependencies, **atomic.Bool)
	}{
		{"missing ready", func(_ *WorkloadMTLSOptions, _ *WorkloadMTLSDependencies, r **atomic.Bool) { *r = nil }},
		{"missing roots", func(o *WorkloadMTLSOptions, _ *WorkloadMTLSDependencies, _ **atomic.Bool) { o.ClientRoots = nil }},
		{"empty roots", func(o *WorkloadMTLSOptions, _ *WorkloadMTLSDependencies, _ **atomic.Bool) {
			o.ClientRoots = x509.NewCertPool()
		}},
		{"missing identity resolver", func(_ *WorkloadMTLSOptions, d *WorkloadMTLSDependencies, _ **atomic.Bool) { d.IdentityResolver = nil }},
		{"typed nil identity resolver", func(_ *WorkloadMTLSOptions, d *WorkloadMTLSDependencies, _ **atomic.Bool) {
			d.IdentityResolver = (*p03MTLSResolver)(nil)
		}},
		{"invalid certificate", func(o *WorkloadMTLSOptions, _ *WorkloadMTLSDependencies, _ **atomic.Bool) { o.CertificatePEM = nil }},
		{"missing create authorizer", func(_ *WorkloadMTLSOptions, d *WorkloadMTLSDependencies, _ **atomic.Bool) { d.Create.Authorizer = nil }},
		{"missing provider selector", func(_ *WorkloadMTLSOptions, d *WorkloadMTLSDependencies, _ **atomic.Bool) {
			d.Create.ProviderSelector = nil
		}},
		{"missing delete repository", func(_ *WorkloadMTLSOptions, d *WorkloadMTLSDependencies, _ **atomic.Bool) { d.Delete.Repository = nil }},
		{"external authenticator", func(_ *WorkloadMTLSOptions, d *WorkloadMTLSDependencies, _ **atomic.Bool) {
			d.Read.Authenticator = &SPIFFEWorkloadAuthenticator{}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o, d, r, _, _ := p03MTLSFixture(t)
			tc.change(&o, &d, &r)
			if srv, err := NewWorkloadMTLSServer(r, d, o); err == nil || srv != nil {
				t.Fatalf("invalid config accepted: %v", err)
			}
		})
	}
}
func TestP03WorkloadMTLSServerRealTLS(t *testing.T) {
	o, d, ready, repo, ca := p03MTLSFixture(t)
	srv, err := NewWorkloadMTLSServer(ready, d, o)
	if err != nil {
		t.Fatal(err)
	}
	if srv.TLSConfig.MinVersion != tls.VersionTLS13 || srv.TLSConfig.ClientAuth != tls.RequireAndVerifyClientCert {
		t.Fatal("mandatory mTLS missing")
	}
	other := p03NewTestCA(t, "other CA")
	o.ClientRoots.AddCert(other.cert) // server trust must be a snapshot
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.ServeTLS(ln, "", "") }()
	t.Cleanup(func() {
		_ = srv.Close()
		if e := <-done; !errors.Is(e, http.ErrServerClosed) {
			t.Errorf("serve: %v", e)
		}
	})
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	_, _, good := ca.leaf(t, "spiffe://cluster.local/ns/agent-runtime/sa/runtime", false)
	_, _, foreign := ca.leaf(t, "spiffe://foreign.local/ns/agent-runtime/sa/runtime", false)
	_, _, unknown := ca.leaf(t, "spiffe://cluster.local/ns/unknown/sa/runtime", false)
	_, _, untrusted := other.leaf(t, "spiffe://cluster.local/ns/agent-runtime/sa/runtime", false)
	cases := []struct {
		name, method, path string
		cert               *tls.Certificate
		ready              bool
		status             int
		read               bool
	}{
		{"no client certificate GET", "GET", "/api/v1/workloads/workload-001", nil, true, 0, false},
		{"no client certificate POST", "POST", "/api/v1/workloads", nil, true, 0, false},
		{"no client certificate DELETE", "DELETE", "/api/v1/workloads/workload-001", nil, true, 0, false},
		{"untrusted CA after caller pool mutation", "GET", "/api/v1/workloads/workload-001", &untrusted, true, 0, false},
		{"foreign SPIFFE domain", "GET", "/api/v1/workloads/workload-001", &foreign, true, 401, false},
		{"unknown directory identity", "GET", "/api/v1/workloads/workload-001", &unknown, true, 401, false},
		{"not ready workload", "GET", "/api/v1/workloads/workload-001", &good, false, 503, false},
		{"not ready POST", "POST", "/api/v1/workloads", &good, false, 503, false},
		{"not ready DELETE", "DELETE", "/api/v1/workloads/workload-001", &good, false, 503, false},
		{"not ready health", "GET", "/readyz", &good, false, 503, false},
		{"metadata", "GET", "/api/v1/meta", &good, true, 200, false},
		{"ready health", "GET", "/readyz", &good, true, 200, false},
		{"verified GET", "GET", "/api/v1/workloads/workload-001", &good, true, 200, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ready.Store(tc.ready)
			before := repo.calls.Load()
			cfg := &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}
			if tc.cert != nil {
				cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return tc.cert, nil }
			}
			tr := &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}
			defer tr.CloseIdleConnections()
			client := &http.Client{Transport: tr, Timeout: 3 * time.Second}
			req, err := http.NewRequest(tc.method, "https://"+ln.Addr().String()+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(req)
			if tc.status == 0 {
				if err == nil {
					resp.Body.Close()
					t.Fatal("TLS rejection expected")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				body, e := io.ReadAll(resp.Body)
				if e != nil {
					t.Fatal(e)
				}
				if resp.StatusCode != tc.status {
					t.Fatalf("status=%d want %d: %s", resp.StatusCode, tc.status, body)
				}
				if tc.read && !strings.Contains(string(body), `"observed_phase":"ACCEPTED"`) {
					t.Fatalf("missing status projection: %s", body)
				}
			}
			want := before
			if tc.read {
				want++
			}
			if repo.calls.Load() != want {
				t.Fatalf("unexpected read calls: %d want %d", repo.calls.Load(), want)
			}
		})
	}
}
