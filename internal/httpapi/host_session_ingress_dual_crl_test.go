package httpapi

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/pgtest"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

type ingressDualCRLFixture struct {
	runtime         *hostidentity.HostRevocationRuntime
	primary         *postgres.HostCRLAuthority
	anchorPublisher *postgres.HostCRLAuthority
	anchorReader    *postgres.HostCRLReader
	current         hostidentity.HostRevocationCheckpointAnchor
	issuers         []*x509.Certificate
	anchorPaused    *atomic.Bool
}

func newIngressDualCRLFixture(t *testing.T, ctx context.Context, authority *hostCredentialAuthority, admin *sql.DB, network bool) *ingressDualCRLFixture {
	t.Helper()
	if os.Getenv("CCP_DISPOSABLE_HOST_CRL_TEST") != "1" {
		t.Fatal("explicit disposable authority fixture required")
	}
	primaryURL, err := url.Parse(os.Getenv("DATABASE_URL"))
	if err != nil || primaryURL.Hostname() != "127.0.0.1" || primaryURL.Port() != "5432" || primaryURL.Path != "/postgres" {
		t.Fatal("requires disposable loopback primary")
	}
	anchorURL, err := url.Parse(os.Getenv("CCP_HOST_CRL_ANCHOR_DSN"))
	if err != nil || anchorURL.Hostname() != "127.0.0.1" || anchorURL.Port() != "5433" || anchorURL.Path != "/postgres" {
		t.Fatal("requires separate disposable loopback authority")
	}
	external, err := sql.Open("pgx", anchorURL.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = external.Close() })
	var primarySystem, anchorSystem string
	if err := admin.QueryRowContext(ctx, "SELECT system_identifier::text FROM pg_catalog.pg_control_system()").Scan(&primarySystem); err != nil {
		t.Fatal(err)
	}
	if err := external.QueryRowContext(ctx, "SELECT system_identifier::text FROM pg_catalog.pg_control_system()").Scan(&anchorSystem); err != nil || anchorSystem == "" || anchorSystem == primarySystem {
		t.Fatalf("independent PostgreSQL cluster required: %v", err)
	}
	issuers := []*x509.Certificate{authority.ca}
	initial, err := hostidentity.BuildHostRevocationCheckpoint(1, [][]byte{authority.crlDER}, issuers, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	payload, err := hostidentity.EncodeHostRevocationCheckpoint(initial)
	if err != nil {
		t.Fatal(err)
	}
	ddl, err := os.ReadFile("../../migrations/candidates/host_crl_authority.sql")
	if err != nil {
		t.Fatal(err)
	}
	install := func(db *sql.DB, address *url.URL, password string) (*postgres.HostCRLAuthority, *postgres.HostCRLReader) {
		t.Helper()
		conn, release, err := pgtest.LockCatalogConn(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, string(ddl)); err != nil {
			t.Fatal(err)
		}
		for _, role := range []string{"ccp_host_crl_reader", "ccp_host_crl_publisher"} {
			if _, err := tx.ExecContext(ctx, "ALTER ROLE "+role+" LOGIN PASSWORD '"+password+"'"); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO ccp_host_crl.checkpoint(id,revision,digest,payload) VALUES (1,$1,$2,$3)", initial.Anchor.Revision, initial.Anchor.Digest[:], payload); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
			defer stop()
			for _, stmt := range []string{"DROP SCHEMA ccp_host_crl CASCADE", "DROP ROLE ccp_host_crl_reader", "DROP ROLE ccp_host_crl_publisher", "DROP ROLE ccp_host_crl_owner"} {
				if _, err := conn.ExecContext(cleanup, stmt); err != nil {
					t.Errorf("dual CRL fixture cleanup: %v", err)
				}
			}
		})
		login := func(role string) *sql.DB {
			t.Helper()
			u := *address
			u.User = url.UserPassword(role, password)
			db, err := sql.Open("pgx", u.String())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			var session, effective string
			if err := db.QueryRowContext(ctx, "SELECT session_user,current_user").Scan(&session, &effective); err != nil || session != role || effective != role {
				t.Fatalf("restricted CRL login %s: %v", role, err)
			}
			return db
		}
		publisherDB := login("ccp_host_crl_publisher")
		readerDB := login("ccp_host_crl_reader")
		for _, stmt := range []string{
			"SELECT payload FROM ccp_host_crl.checkpoint",
			"SET ROLE ccp_host_crl_publisher",
			"SET ROLE ccp_host_crl_owner",
		} {
			_, err := readerDB.ExecContext(ctx, stmt)
			var state interface{ SQLState() string }
			if !errors.As(err, &state) || state.SQLState() != "42501" {
				t.Fatalf("CRL reader privilege boundary: %q: %v", stmt, err)
			}
		}
		// Inspect effective EXECUTE privileges without invoking a write function.
		// Constant NULL arguments to STRICT functions are not an ACL probe.
		// The separate PostgreSQL authority contract retains its direct denial test.
		for _, login := range []struct {
			db        *sql.DB
			publisher bool
		}{
			{readerDB, false},
			{publisherDB, true},
		} {
			var canRead, canPublish bool
			if err := login.db.QueryRowContext(ctx, `SELECT
				pg_catalog.has_function_privilege(current_user, 'ccp_host_crl.load_checkpoint()', 'EXECUTE'),
				pg_catalog.has_function_privilege(current_user, 'ccp_host_crl.compare_and_swap(bigint,bytea,bigint,bytea,bytea)', 'EXECUTE')`).
				Scan(&canRead, &canPublish); err != nil || !canRead || canPublish != login.publisher {
				t.Fatalf("unexpected effective CRL function ACL: read=%t publish=%t expectedPublish=%t err=%v", canRead, canPublish, login.publisher, err)
			}
		}
		if _, err := postgres.NewCheckedHostCRLReader(ctx, publisherDB); err == nil {
			t.Fatal("startup accepted publisher as CRL reader")
		}
		if _, err := postgres.NewCheckedHostCRLAuthority(ctx, readerDB); err == nil {
			t.Fatal("startup accepted reader as publisher")
		}
		if _, err := postgres.NewCheckedHostCRLReader(ctx, db); err == nil {
			t.Fatal("startup accepted administrative CRL connection")
		}
		publisher, err := postgres.NewCheckedHostCRLAuthority(ctx, publisherDB)
		if err != nil {
			t.Fatal(err)
		}
		reader, err := postgres.NewCheckedHostCRLReader(ctx, readerDB)
		if err != nil {
			t.Fatal(err)
		}
		return publisher, reader
	}
	primary, primaryReader := install(admin, primaryURL, "ingress-primary-disposable-ci")
	publisher, anchorReader := install(external, anchorURL, "ingress-anchor-disposable-ci")
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const scope = "ccp-disposable-ingress-dual-crl"
	signer, err := hostidentity.NewHostRevocationAnchorSigner(anchorReader, key, scope, issuers, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	var source hostidentity.HostRevocationSignedAnchorSource = signer
	var paused *atomic.Bool
	if network {
		transportCA := newHostCredentialAuthority(t)
		clientCert := transportCA.issue(t, "spiffe://ccp.example/host/anchor-runtime-fixture", 21)
		handler, err := NewHostRevocationAnchorHandler(signer, scope, sha256.Sum256(clientCert.Certificate[0]), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		paused = &atomic.Bool{}
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if paused.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			handler.ServeHTTP(w, r)
		}))
		server.TLS = &tls.Config{
			MinVersion: tls.VersionTLS13,
			ClientAuth: tls.RequireAndVerifyClientCert,
			ClientCAs:  transportCA.roots,
		}
		server.StartTLS()
		t.Cleanup(server.Close)
		roots := x509.NewCertPool()
		roots.AddCert(server.Certificate())
		remote, err := NewHostRevocationAnchorHTTPS(server.URL, scope, roots, clientCert, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(remote.CloseIdleConnections)
		source = remote
	}
	runtime, err := hostidentity.NewHostRevocationRuntime(primaryReader, source, pub, scope, issuers, time.Minute, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return &ingressDualCRLFixture{runtime: runtime, primary: primary, anchorPublisher: publisher, anchorReader: anchorReader, current: initial.Anchor, issuers: issuers, anchorPaused: paused}
}

func (f *ingressDualCRLFixture) publish(t *testing.T, ctx context.Context, raw []byte) {
	t.Helper()
	f.publishOnly(t, ctx, raw)
	if err := f.runtime.Refresh(ctx); err == nil {
		t.Fatal("runtime accepted stale primary after independent publication")
	}
}

func (f *ingressDualCRLFixture) publishOnly(t *testing.T, ctx context.Context, raw []byte) {
	t.Helper()
	advanced, err := hostidentity.PublishHostRevocationCheckpoint(ctx, f.anchorPublisher, f.current, [][]byte{raw}, f.issuers, time.Now())
	if err != nil || advanced.Revision != f.current.Revision+1 {
		t.Fatalf("independent publication: %v", err)
	}
	f.current = advanced
}

func (f *ingressDualCRLFixture) recover(t *testing.T, ctx context.Context) {
	t.Helper()
	f.reconcileOnly(t, ctx)
	if err := f.runtime.Refresh(ctx); err != nil {
		t.Fatalf("runtime refresh after reconciliation: %v", err)
	}
}

func (f *ingressDualCRLFixture) reconcileOnly(t *testing.T, ctx context.Context) {
	t.Helper()
	// The expected anchor is the confirmed result of the trusted publisher
	// operation above, never taken from primary or an HTTP request.
	got, err := hostidentity.ReconcileHostRevocationCheckpoint(ctx, f.primary, f.anchorReader, f.current, f.issuers, time.Now())
	if err != nil || got != f.current {
		t.Fatalf("primary reconciliation: %v", err)
	}
}
