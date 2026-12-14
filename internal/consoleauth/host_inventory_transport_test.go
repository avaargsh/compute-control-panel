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

const fixtureHostBinding = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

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
		{"missing-binding", 200, `{}`, false},
		{"foreign-binding", 200, `{}`, false},
		{"duplicate-binding", 200, `{}`, false},
		{"combined-binding", 200, `{}`, false},
		{"uppercase-binding", 200, `{}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/host-inventory" || r.URL.RawQuery != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("X-CCP-CSRF") != "" || r.Header.Get("X-CCP-Host-Inventory-Binding") != "" || r.TLS.Version != tls.VersionTLS13 || len(r.TLS.VerifiedChains) == 0 {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				const header = "X-CCP-Host-Inventory-Binding"
				switch tc.name {
				case "missing-binding":
				case "foreign-binding":
					w.Header().Set(header, strings.Repeat("b", 64))
				case "duplicate-binding":
					w.Header().Add(header, fixtureHostBinding)
					w.Header().Add(header, fixtureHostBinding)
				case "combined-binding":
					w.Header().Set(header, fixtureHostBinding+","+fixtureHostBinding)
				case "uppercase-binding":
					w.Header().Set(header, strings.ToUpper(fixtureHostBinding))
				default:
					w.Header().Set(header, fixtureHostBinding)
				}
				if tc.status == 302 {
					w.Header().Set("Location", "/redirected")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			s.TLS = &tls.Config{Certificates: []tls.Certificate{server}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, MinVersion: tls.VersionTLS13}
			s.StartTLS()
			defer s.Close()
			c, err := newHostInventoryTransport(s.URL, roots, client, time.Second*5, fixtureHostBinding)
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
	for _, digest := range []string{"", strings.Repeat("a", 63), strings.Repeat("g", 64), strings.ToUpper(fixtureHostBinding), fixtureHostBinding + " "} {
		if _, err := newHostInventoryTransport("https://127.0.0.1", roots, client, time.Second, digest); err == nil {
			t.Fatal("invalid expected binding accepted")
		}
	}
	for _, origin := range []string{"http://127.0.0.1", "https://user:pass@127.0.0.1", "https://127.0.0.1/path", "https://127.0.0.1?x=1", "https://127.0.0.1#x", "https://127.0.0.1?"} {
		if _, err := newHostInventoryTransport(origin, roots, client, time.Second, fixtureHostBinding); err == nil {
			t.Errorf("accepted %s", origin)
		}
	}
	if _, err := newHostInventoryTransport("https://127.0.0.1", nil, client, time.Second, fixtureHostBinding); err == nil {
		t.Error("missing roots accepted")
	}
	if _, err := newHostInventoryTransport("https://127.0.0.1", roots, tls.Certificate{}, time.Second, fixtureHostBinding); err == nil {
		t.Error("missing client identity accepted")
	}
	if _, err := newHostInventoryTransport("https://127.0.0.1", roots, client, 31*time.Second, fixtureHostBinding); err == nil {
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
	c, err := newHostInventoryTransport(s.URL, wrongRoots, client, time.Second, fixtureHostBinding)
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
