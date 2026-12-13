package consoleauth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const hostTransportFixtureBinding = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func hostTransportTLS(t *testing.T) (*x509.CertPool, tls.Certificate, tls.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fixture CA"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	root, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(root)
	issue := func(serial int64, usage x509.ExtKeyUsage) tls.Certificate {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		c := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "fixture"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
		d, err := x509.CreateCertificate(rand.Reader, c, root, &k.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		return tls.Certificate{Certificate: [][]byte{d}, PrivateKey: k}
	}
	return pool, issue(2, x509.ExtKeyUsageServerAuth), issue(3, x509.ExtKeyUsageClientAuth)
}

func TestHostInventoryTransport(t *testing.T) {
	roots, server, client := hostTransportTLS(t)
	for _, tc := range []struct {
		name   string
		status int
		body   string
		wantOK bool
	}{
		{"positive", 200, `{"kind":"AUTHORIZED_HOST_LIVENESS_EVIDENCE","items":[]}`, true},
		{"redirect", 302, "", false},
		{"denied", 403, "secret backend detail", false},
		{"invalid-json", 200, "not json", false},
		{"oversize", 200, strings.Repeat("x", hostInventoryMaxBody+1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/host-inventory" || r.URL.RawQuery != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("X-CCP-CSRF") != "" || r.TLS.Version != tls.VersionTLS13 || len(r.TLS.VerifiedChains) == 0 {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set(hostInventoryBindingHeader, hostTransportFixtureBinding)
				if tc.status == 302 {
					w.Header().Set("Location", "/redirected")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			s.TLS = &tls.Config{Certificates: []tls.Certificate{server}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, MinVersion: tls.VersionTLS13}
			s.StartTLS()
			defer s.Close()
			c, err := newHostInventoryTransport(s.URL, roots, client, time.Second*5, hostTransportFixtureBinding)
			if err != nil {
				t.Fatal(err)
			}
			defer c.client.CloseIdleConnections()
			body, err := c.read(context.Background())
			if tc.wantOK {
				if err != nil || string(body) != tc.body {
					t.Fatalf("read=%q err=%v", body, err)
				}
			} else if err == nil || body != nil {
				t.Fatalf("unexpected result len=%d err=%v", len(body), err)
			}
			if calls.Load() != 1 {
				t.Fatalf("calls=%d", calls.Load())
			}
		})
	}
}

func TestHostInventoryTransportRejectsInvalidConfig(t *testing.T) {
	roots, _, client := hostTransportTLS(t)
	for _, origin := range []string{"http://127.0.0.1", "https://user:pass@127.0.0.1", "https://127.0.0.1/path", "https://127.0.0.1?x=1", "https://127.0.0.1#x", "https://127.0.0.1?"} {
		if _, err := newHostInventoryTransport(origin, roots, client, time.Second, hostTransportFixtureBinding); err == nil {
			t.Errorf("accepted %s", origin)
		}
	}
	if _, err := newHostInventoryTransport("https://127.0.0.1", nil, client, time.Second, hostTransportFixtureBinding); err == nil {
		t.Error("missing roots accepted")
	}
	if _, err := newHostInventoryTransport("https://127.0.0.1", roots, tls.Certificate{}, time.Second, hostTransportFixtureBinding); err == nil {
		t.Error("missing client identity accepted")
	}
	for _, invalid := range []string{"", "bad", strings.Repeat("g", 64), strings.ToUpper(hostTransportFixtureBinding)} {
		if _, err := newHostInventoryTransport("https://127.0.0.1", roots, client, time.Second, invalid); err == nil {
			t.Error("invalid expected binding accepted")
		}
	}
	if _, err := newHostInventoryTransport("https://127.0.0.1", roots, client, 31*time.Second, hostTransportFixtureBinding); err == nil {
		t.Error("unbounded timeout accepted")
	}
}

func TestHostInventoryTransportRejectsUntrustedPeerAndCancellation(t *testing.T) {
	roots, server, client := hostTransportTLS(t)
	wrongRoots, _, _ := hostTransportTLS(t)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") }))
	s.TLS = &tls.Config{Certificates: []tls.Certificate{server}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, MinVersion: tls.VersionTLS13}
	s.StartTLS()
	defer s.Close()
	c, err := newHostInventoryTransport(s.URL, wrongRoots, client, time.Second, hostTransportFixtureBinding)
	if err != nil {
		t.Fatal(err)
	}
	defer c.client.CloseIdleConnections()
	if b, err := c.read(context.Background()); err == nil || b != nil {
		t.Fatal("untrusted peer accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if b, err := c.read(ctx); err == nil || b != nil {
		t.Fatal("cancelled read accepted")
	}
}

func TestHostInventoryTransportBinding(t *testing.T) {
	roots, server, client := hostTransportTLS(t)
	const expected = hostTransportFixtureBinding
	const header = "X-CCP-Host-Inventory-Binding"
	for _, tc := range []struct {
		name   string
		values []string
		wantOK bool
	}{
		{"matched", []string{expected}, true},
		{"missing", nil, false},
		{"different", []string{strings.Repeat("a", 64)}, false},
		{"duplicate-identical", []string{expected, expected}, false},
		{"duplicate-conflicting", []string{expected, strings.Repeat("a", 64)}, false},
		{"comma-joined", []string{expected + ", " + expected}, false},
		{"uppercase", []string{strings.ToUpper(expected)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get(header) != "" {
					t.Error("binding supplied by caller")
				}
				for _, v := range tc.values {
					w.Header().Add(header, v)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"items":[]}`))
			}))
			s.TLS = &tls.Config{Certificates: []tls.Certificate{server}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, MinVersion: tls.VersionTLS13}
			s.StartTLS()
			defer s.Close()
			c, err := newHostInventoryTransport(s.URL, roots, client, time.Second, hostTransportFixtureBinding)
			if err != nil {
				t.Fatal(err)
			}
			defer c.client.CloseIdleConnections()
			body, err := c.read(context.Background())
			if tc.wantOK {
				if err != nil || string(body) != `{"items":[]}` {
					t.Fatalf("matched response rejected: %v", err)
				}
			} else if err == nil || body != nil {
				t.Fatal("unbound response accepted")
			}
		})
	}
}
