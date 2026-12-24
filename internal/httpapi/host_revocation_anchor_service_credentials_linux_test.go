package httpapi

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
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

func TestHostRevocationAnchorServiceCredentialDirectory(t *testing.T) {
	hostCA := newHostCredentialAuthority(t)
	transportCA := newHostCredentialAuthority(t)
	client := transportCA.issue(t, "spiffe://ccp.example/host/anchor-directory", 51)
	clientLeaf := sha256.Sum256(client.Certificate[0])
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer fixture.Close()
	serverCert := fixture.TLS.Certificates[0]
	serverKeyDER, err := x509.MarshalPKCS8PrivateKey(serverCert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	_, anchorPrivate, err := ed25519.GenerateKey(rand.Reader)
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
	deps := HostRevocationAnchorServiceDependencies{
		CheckpointAuthority: &hostAnchorServiceAuthority{checkpoint: checkpoint},
		Now:                 time.Now,
	}
	cfg := HostRevocationAnchorServiceConfig{
		AnchorScope: "authority-directory-test",
		Listener: HostRevocationAnchorListenerOptions{
			Scope:           "authority-directory-test",
			AttemptTimeout:  time.Second,
			ShutdownTimeout: 2 * time.Second,
		},
	}
	setup := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		files := []struct {
			name string
			data []byte
			mode os.FileMode
		}{
			{"host-ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: hostCA.ca.Raw}), 0o644},
			{"anchor-private.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: anchorKeyDER}), 0o600},
			{"tls-cert.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverCert.Certificate[0]}), 0o644},
			{"tls-key.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: serverKeyDER}), 0o600},
			{"client-ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: transportCA.ca.Raw}), 0o644},
			{"client-leaf.sha256", []byte(hex.EncodeToString(clientLeaf[:]) + "\n"), 0o644},
		}
		for _, file := range files {
			if err := os.WriteFile(filepath.Join(dir, file.name), file.data, file.mode); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	dir := setup(t)
	service, err := NewHostRevocationAnchorServiceFromDirectory(dir, cfg, deps)
	if err != nil || service == nil {
		t.Fatalf("valid authority credential directory denied: %v", err)
	}
	w := httptest.NewRecorder()
	service.HealthHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/livez", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatal("unstarted authority service reported live")
	}
	for _, tc := range []struct {
		name   string
		mutate func(*testing.T, string, *HostRevocationAnchorServiceConfig) string
	}{
		{"private-signing-key-mode", func(t *testing.T, dir string, _ *HostRevocationAnchorServiceConfig) string {
			if err := os.Chmod(filepath.Join(dir, "anchor-private.pem"), 0o644); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"private-tls-key-mode", func(t *testing.T, dir string, _ *HostRevocationAnchorServiceConfig) string {
			if err := os.Chmod(filepath.Join(dir, "tls-key.pem"), 0o644); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"missing-client-ca", func(t *testing.T, dir string, _ *HostRevocationAnchorServiceConfig) string {
			if err := os.Remove(filepath.Join(dir, "client-ca.pem")); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"invalid-client-ca", func(t *testing.T, dir string, _ *HostRevocationAnchorServiceConfig) string {
			if err := os.WriteFile(filepath.Join(dir, "client-ca.pem"), []byte("not a CA"), 0o644); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"invalid-client-leaf", func(t *testing.T, dir string, _ *HostRevocationAnchorServiceConfig) string {
			if err := os.WriteFile(filepath.Join(dir, "client-leaf.sha256"), []byte("invalid\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"symlink-private-key", func(t *testing.T, dir string, _ *HostRevocationAnchorServiceConfig) string {
			path := filepath.Join(dir, "anchor-private.pem")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(t.TempDir(), "key.pem")
			if err := os.WriteFile(target, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: anchorKeyDER}), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"hardlink-private-key", func(t *testing.T, dir string, _ *HostRevocationAnchorServiceConfig) string {
			path := filepath.Join(dir, "anchor-private.pem")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(t.TempDir(), "key.pem")
			if err := os.WriteFile(target, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: anchorKeyDER}), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(target, path); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"fifo-private-key", func(t *testing.T, dir string, _ *HostRevocationAnchorServiceConfig) string {
			path := filepath.Join(dir, "anchor-private.pem")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := unix.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"writable-directory", func(t *testing.T, dir string, _ *HostRevocationAnchorServiceConfig) string {
			if err := os.Chmod(dir, 0o777); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"inline-material", func(_ *testing.T, dir string, c *HostRevocationAnchorServiceConfig) string {
			c.AnchorPrivateKeyPEM = []byte("inline key forbidden")
			return dir
		}},
		{"relative-directory", func(_ *testing.T, _ string, _ *HostRevocationAnchorServiceConfig) string {
			return "relative"
		}},
		{"symlink-directory", func(t *testing.T, dir string, _ *HostRevocationAnchorServiceConfig) string {
			link := filepath.Join(t.TempDir(), "credential-link")
			if err := os.Symlink(dir, link); err != nil {
				t.Fatal(err)
			}
			return link
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := cfg
			target := tc.mutate(t, setup(t), &c)
			if got, err := NewHostRevocationAnchorServiceFromDirectory(target, c, deps); got != nil || err == nil {
				t.Fatal("unsafe authority credential directory accepted")
			}
		})
	}
}
