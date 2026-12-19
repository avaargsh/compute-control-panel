package httpapi

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"golang.org/x/sys/unix"
)

func TestHostSessionCredentialDirectory(t *testing.T) {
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
	deps := HostSessionServiceDependencies{
		CheckpointReader: reader,
		AnchorSource:     ingressRuntimeSigner{reader, key},
		Repository:       &hostSessionIngressRepositoryStub{},
		Now:              time.Now,
	}
	cfg := HostSessionServiceConfig{
		TrustDomain:       "ccp.example",
		AnchorScope:       "host-directory-test",
		MaxObservationAge: time.Minute,
		Listener: HostSessionListenerOptions{
			RefreshInterval: 5 * time.Second,
			RefreshAttempt:  time.Second,
			ShutdownTimeout: 2 * time.Second,
		},
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	setup := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		for _, file := range []struct {
			name string
			data []byte
			mode os.FileMode
		}{
			{"host-ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: authority.ca.Raw}), 0o644},
			{"anchor-public.pem", pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}), 0o644},
			{"tls-cert.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0o644},
			{"tls-key.pem", keyPEM, 0o600},
		} {
			if err := os.WriteFile(filepath.Join(dir, file.name), file.data, file.mode); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	svc, err := NewHostSessionServiceFromDirectory(setup(t), cfg, deps)
	if err != nil || svc == nil {
		t.Fatalf("valid credential directory denied: %v", err)
	}
	w := httptest.NewRecorder()
	svc.HealthHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatal("file loading authorized before trusted observation")
	}
	for _, name := range []string{"public-key", "writable-ca", "missing", "symlink", "hardlink", "fifo", "oversize", "empty", "directory-mode", "mixed"} {
		t.Run(name, func(t *testing.T) {
			dir := setup(t)
			path := filepath.Join(dir, "tls-key.pem")
			c := cfg
			switch name {
			case "public-key":
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatal(err)
				}
			case "writable-ca":
				if err := os.Chmod(filepath.Join(dir, "host-ca.pem"), 0o666); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "symlink", "hardlink", "fifo":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if name == "fifo" {
					if err := unix.Mkfifo(path, 0o600); err != nil {
						t.Fatal(err)
					}
				} else {
					target := filepath.Join(t.TempDir(), "fixture.pem")
					if err := os.WriteFile(target, keyPEM, 0o600); err != nil {
						t.Fatal(err)
					}
					if name == "symlink" {
						err = os.Symlink(target, path)
					} else {
						err = os.Link(target, path)
					}
					if err != nil {
						t.Fatal(err)
					}
				}
			case "oversize", "empty":
				size := 0
				if name == "oversize" {
					size = 65537
				}
				if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
					t.Fatal(err)
				}
			case "directory-mode":
				if err := os.Chmod(dir, 0o777); err != nil {
					t.Fatal(err)
				}
			case "mixed":
				c.Listener.PrivateKeyPEM = keyPEM
			}
			if svc, err := NewHostSessionServiceFromDirectory(dir, c, deps); svc != nil || err == nil {
				t.Fatal("unsafe credential directory accepted")
			}
		})
	}
}
