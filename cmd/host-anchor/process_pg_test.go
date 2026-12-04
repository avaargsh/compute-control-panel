package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/httpapi"
)

// This fixture runs the already built command, not a test server or an
// in-process composition root. The CI job owns an isolated TLS PG service.
func TestHostAnchorExecutablePostgres(t *testing.T) {
	if os.Getenv("CCP_DISPOSABLE_HOST_ANCHOR_PROCESS_TEST") != "1" {
		t.Skip("requires a dedicated disposable TLS PostgreSQL service")
	}
	dsn, err := url.Parse(os.Getenv("CCP_HOST_ANCHOR_PROCESS_TEST_DSN"))
	if err != nil || dsn.Scheme != "postgres" || dsn.Host != "127.0.0.1:5433" ||
		dsn.Path != "/postgres" || dsn.User == nil || dsn.User.Username() != "postgres" ||
		dsn.Query().Get("sslmode") != "verify-full" || !filepath.IsAbs(dsn.Query().Get("sslrootcert")) {
		t.Fatal("requires dedicated loopback TLS PostgreSQL fixture")
	}
	binary := os.Getenv("CCP_HOST_ANCHOR_TEST_BINARY")
	if !filepath.IsAbs(binary) {
		t.Fatal("requires an absolute prebuilt host-anchor executable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	admin, err := sql.Open("pgx", dsn.String())
	if err != nil {
		t.Fatal("failed to open disposable database")
	}
	defer admin.Close()
	var ssl bool
	if err := admin.QueryRowContext(ctx, "SELECT ssl FROM pg_catalog.pg_stat_ssl WHERE pid=pg_catalog.pg_backend_pid()").Scan(&ssl); err != nil || !ssl {
		t.Fatal("disposable admin connection did not negotiate TLS")
	}

	now := time.Now().UTC().Truncate(time.Second)
	issuer, issuerKey, hostCAPEM, _ := newAnchorProcessTestCA(t, "host issuer")
	// Use the same CA for both the authorized and unauthorized client leaves.
	clientCA, clientCAKey, clientCAPEM, _ := newAnchorProcessTestCA(t, "runtime client")
	clientCert := newAnchorProcessTestClient(t, clientCA, clientCAKey, 2)
	otherCert := newAnchorProcessTestClient(t, clientCA, clientCAKey, 3)
	_, anchorKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	crl, err := x509.CreateRevocationList(rand.Reader, &x509.RevocationList{
		Number:     big.NewInt(1),
		ThisUpdate: now.Add(-time.Minute),
		NextUpdate: now.Add(time.Hour),
	}, issuer, issuerKey)
	if err != nil {
		t.Fatal(err)
	}
	checkpoint, err := hostidentity.BuildHostRevocationCheckpoint(1, [][]byte{crl}, []*x509.Certificate{issuer}, now)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := hostidentity.EncodeHostRevocationCheckpoint(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile("../../migrations/candidates/host_crl_authority.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := admin.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, string(schema)); err != nil {
		t.Fatal("candidate schema installation failed")
	}
	const password = "host-anchor-process-ci-only"
	if _, err := tx.ExecContext(ctx, "ALTER ROLE ccp_host_crl_publisher LOGIN PASSWORD '"+password+"'"); err != nil {
		t.Fatal("publisher login fixture creation failed")
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO ccp_host_crl.checkpoint(id,revision,digest,payload) VALUES (1,$1,$2,$3)", checkpoint.Anchor.Revision, checkpoint.Anchor.Digest[:], payload); err != nil {
		t.Fatal("checkpoint fixture creation failed")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	serverCert := fixture.TLS.Certificates[0]
	serverRoots := x509.NewCertPool()
	serverRoots.AddCert(fixture.Certificate())
	fixture.Close()
	write := func(name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	keyPEM := func(key any) []byte {
		t.Helper()
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	}
	write("host-ca.pem", hostCAPEM)
	write("anchor-private.pem", keyPEM(anchorKey))
	write("tls-cert.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverCert.Certificate[0]}))
	write("tls-key.pem", keyPEM(serverCert.PrivateKey))
	write("client-ca.pem", clientCAPEM)
	pin := sha256.Sum256(clientCert.Certificate[0])
	write("client-leaf.sha256", []byte(hex.EncodeToString(pin[:])))

	first, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	second, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = first.Close()
		t.Fatal(err)
	}
	listen, health := first.Addr().String(), second.Addr().String()
	_ = first.Close()
	_ = second.Close()
	const scope = "disposable-host-anchor-process"
	publisher := *dsn
	publisher.User = url.UserPassword("ccp_host_crl_publisher", password)
	env := []string{
		"CCP_HOST_ANCHOR_DATABASE_URL=" + publisher.String(),
		"CCP_HOST_ANCHOR_CREDENTIAL_DIR=" + dir,
		"CCP_HOST_ANCHOR_SCOPE=" + scope,
		"CCP_HOST_ANCHOR_LISTEN_ADDR=" + listen,
		"CCP_HOST_ANCHOR_HEALTH_ADDR=" + health,
	}
	process := exec.CommandContext(ctx, binary)
	process.Env = env
	if err := process.Start(); err != nil {
		t.Fatal("standalone process failed to start")
	}
	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = process.Wait()
		close(done)
	}()
	defer func() {
		select {
		case <-done:
		default:
			_ = process.Process.Kill()
			<-done
		}
	}()
	healthClient := &http.Client{Transport: &http.Transport{}, Timeout: time.Second}
	defer healthClient.CloseIdleConnections()
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := healthClient.Get("http://" + health + "/livez")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusNoContent {
				break
			}
		}
		select {
		case <-done:
			t.Fatal("standalone process exited before liveness")
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("standalone process did not become live")
		}
		time.Sleep(20 * time.Millisecond)
	}
	source, err := httpapi.NewHostRevocationAnchorHTTPS("https://"+listen, scope, serverRoots, clientCert, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer source.CloseIdleConnections()
	var nonce [32]byte
	nonce[0] = 1
	got, err := source.ReadAnchor(ctx, scope, nonce)
	expected, signErr := hostidentity.SignHostRevocationAnchorProof(anchorKey, scope, nonce, checkpoint.Anchor)
	if err != nil || signErr != nil || got != expected {
		t.Fatal("standalone signer did not return the exact committed checkpoint proof")
	}
	nonce[0] = 2
	got, err = source.ReadAnchor(ctx, scope, nonce)
	expected, signErr = hostidentity.SignHostRevocationAnchorProof(anchorKey, scope, nonce, checkpoint.Anchor)
	if err != nil || signErr != nil || got != expected {
		t.Fatal("standalone signer did not bind the fresh challenge")
	}
	unauthorized, err := httpapi.NewHostRevocationAnchorHTTPS("https://"+listen, scope, serverRoots, otherCert, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer unauthorized.CloseIdleConnections()
	if _, err := unauthorized.ReadAnchor(ctx, scope, nonce); err == nil {
		t.Fatal("standalone signer accepted an unpinned client certificate")
	}
	if err := process.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		if waitErr != nil {
			t.Fatal("standalone process did not exit cleanly")
		}
	case <-time.After(8 * time.Second):
		t.Fatal("standalone process shutdown exceeded deadline")
	}
	if resp, err := healthClient.Get("http://" + health + "/livez"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("standalone liveness remained reachable after SIGTERM")
	}
	if _, err := source.ReadAnchor(ctx, scope, nonce); err == nil {
		t.Fatal("standalone signing remained reachable after SIGTERM")
	}

	// A valid-shaped DSN with the wrong TLS trust root must not connect or bind.
	bad := publisher
	query := bad.Query()
	query.Set("sslrootcert", filepath.Join(dir, "host-ca.pem"))
	bad.RawQuery = query.Encode()
	rejectCtx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	reject := exec.CommandContext(rejectCtx, binary)
	reject.Env = append([]string{"CCP_HOST_ANCHOR_DATABASE_URL=" + bad.String()}, env[1:]...)
	output, err := reject.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(output), "authority database unavailable") || strings.Contains(string(output), password) {
		t.Fatal("standalone process failed to reject an untrusted PostgreSQL TLS certificate safely")
	}
	t.Log("host_anchor_executable=PASS postgres=tls-verify-full login=restricted process=independent proof=committed challenge=bound unpinned=denied bad_pg_ca=denied sigterm=clean production=false")
}
