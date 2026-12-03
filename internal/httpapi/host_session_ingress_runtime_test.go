package httpapi

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

type ingressRuntimeReader struct {
	value hostidentity.HostRevocationCheckpoint
}

func (r *ingressRuntimeReader) Load(context.Context) (hostidentity.HostRevocationCheckpoint, error) {
	return r.value, nil
}

type ingressRuntimeSigner struct {
	reader *ingressRuntimeReader
	key    ed25519.PrivateKey
}

func (s ingressRuntimeSigner) ReadAnchor(_ context.Context, scope string, nonce [32]byte) (hostidentity.HostRevocationAnchorProof, error) {
	return hostidentity.SignHostRevocationAnchorProof(s.key, scope, nonce, s.reader.value.Anchor)
}

// Fixture-only persistence and signer; actual CRL validation and runtime
// publication are exercised. The real PostgreSQL writer is tested separately.
func newIngressRevocationRuntime(t *testing.T, authority *hostCredentialAuthority) (*hostidentity.HostRevocationRuntime, *ingressRuntimeReader) {
	t.Helper()
	issuers := []*x509.Certificate{authority.ca}
	initial, err := hostidentity.BuildHostRevocationCheckpoint(1, [][]byte{authority.crlDER}, issuers, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	reader := &ingressRuntimeReader{value: initial}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := hostidentity.NewHostRevocationRuntime(reader, ingressRuntimeSigner{reader, key}, pub, "host-ingress-test", issuers, time.Minute, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return runtime, reader
}

func advanceIngressRevocationRuntime(t *testing.T, authority *hostCredentialAuthority, runtime *hostidentity.HostRevocationRuntime, reader *ingressRuntimeReader, serial int64) {
	t.Helper()
	now := time.Now()
	raw := authority.revocationList(t, now.Add(-time.Minute), now.Add(time.Hour), serial)
	next, err := hostidentity.BuildHostRevocationCheckpoint(2, [][]byte{raw}, []*x509.Certificate{authority.ca}, now)
	if err != nil {
		t.Fatal(err)
	}
	reader.value = next
	if err := runtime.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
}

type refreshBeforeBodyRead struct {
	io.Reader
	refresh func()
}

func (b *refreshBeforeBodyRead) Read(p []byte) (int, error) {
	if b.refresh != nil {
		f := b.refresh
		b.refresh = nil
		f()
	}
	return b.Reader.Read(p)
}

func (*refreshBeforeBodyRead) Close() error { return nil }

func TestHostSessionIngressRuntimeRejectsStaleRequestBeforeEffect(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		body string
	}{
		{"start", hostSessionStartPath, "{\"expected_epoch\":0,\"ttl_seconds\":30}"},
		{"heartbeat", hostHeartbeatPath, "{\"epoch\":1,\"session_id\":\"hs_fixture\",\"sequence\":1,\"agent_version\":\"v1\"}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			authority := newHostCredentialAuthority(t)
			cert := authority.issue(t, hostSessionIngressSubject, 79)
			repo := &hostSessionIngressRepositoryStub{}
			runtime, reader := newIngressRevocationRuntime(t, authority)
			deps := HostSessionIngressDependencies{
				HostTrustRoots: authority.roots, HostTrustDomain: "ccp.example",
				HostRevocationRuntime: runtime, Now: time.Now, Repository: repo,
			}
			mixed := deps
			mixed.HostRevocationCRLs = [][]byte{authority.crlDER}
			if _, err := NewHostSessionIngressHandler(mixed); err == nil {
				t.Fatal("mixed runtime and static CRLs accepted")
			}
			handler, err := NewHostSessionIngressHandler(deps)
			if err != nil {
				t.Fatal(err)
			}
			request := func(body io.ReadCloser) *http.Request {
				r := httptest.NewRequest(http.MethodPost, tc.path, body)
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Idempotency-Key", "stale-runtime-fixture")
				r.TLS = &tls.ConnectionState{
					Version: tls.VersionTLS13, PeerCertificates: []*x509.Certificate{cert.Leaf, authority.ca},
					VerifiedChains: [][]*x509.Certificate{{cert.Leaf, authority.ca}},
				}
				return r
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request(io.NopCloser(strings.NewReader(tc.body))))
			if response.Code != http.StatusUnauthorized {
				t.Fatalf("uninitialized runtime returned %d", response.Code)
			}
			if err := runtime.Refresh(context.Background()); err != nil {
				t.Fatal(err)
			}
			refreshed := false
			body := &refreshBeforeBodyRead{Reader: strings.NewReader(tc.body), refresh: func() {
				advanceIngressRevocationRuntime(t, authority, runtime, reader, 79)
				refreshed = true
			}}
			response = httptest.NewRecorder()
			handler.ServeHTTP(response, request(body))
			starts, _ := repo.observedStart()
			heartbeats, _ := repo.observedHeartbeat()
			if !refreshed || response.Code != http.StatusServiceUnavailable || starts != 0 || heartbeats != 0 {
				t.Fatalf("stale request reached effect: refreshed=%t status=%d calls=%d/%d", refreshed, response.Code, starts, heartbeats)
			}
			response = httptest.NewRecorder()
			handler.ServeHTTP(response, request(io.NopCloser(strings.NewReader(tc.body))))
			if response.Code != http.StatusUnauthorized {
				t.Fatalf("revoked credential returned %d", response.Code)
			}
		})
	}
}
