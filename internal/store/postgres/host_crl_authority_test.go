package postgres

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"errors"
	"math/big"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/pgtest"
)

func TestHostCRLAuthorityPostgresCAS(t *testing.T) {
	if os.Getenv("CCP_DISPOSABLE_HOST_CRL_TEST") != "1" {
		t.Skip("requires disposable CRL authority database")
	}
	parsed, err := url.Parse(os.Getenv("DATABASE_URL"))
	if err != nil || parsed.Hostname() != "127.0.0.1" || parsed.Path != "/postgres" {
		t.Fatal("requires disposable loopback PostgreSQL")
	}
	admin := openIntegrationDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	conn, release, err := pgtest.LockCatalogConn(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	body, err := os.ReadFile("../../../migrations/candidates/host_crl_authority.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, string(body)); err != nil {
		t.Fatalf("candidate installation: %v", err)
	}
	const password = "host-crl-disposable-ci-only"
	if _, err := tx.ExecContext(ctx, "ALTER ROLE ccp_host_crl_publisher LOGIN PASSWORD '"+password+"'"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "ALTER ROLE ccp_host_crl_reader LOGIN PASSWORD '"+password+"'"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		for _, stmt := range []string{
			"DROP SCHEMA ccp_host_crl CASCADE",
			"DROP ROLE ccp_host_crl_reader",
			"DROP ROLE ccp_host_crl_publisher",
			"DROP ROLE ccp_host_crl_owner",
		} {
			if _, err := conn.ExecContext(cleanup, stmt); err != nil {
				t.Errorf("CRL fixture cleanup: %v", err)
			}
		}
	}()
	now := time.Now().UTC().Truncate(time.Second)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "disposable CRL authority CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		BasicConstraintsValid: true, IsCA: true,
		KeyUsage:     x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		SubjectKeyId: []byte{1, 2, 3, 4},
	}
	cert, err := x509.CreateCertificate(rand.Reader, ca, ca, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := x509.ParseCertificate(cert)
	if err != nil {
		t.Fatal(err)
	}
	issuers := []*x509.Certificate{issuer}
	crl := func(number int64) []byte {
		t.Helper()
		raw, err := x509.CreateRevocationList(rand.Reader, &x509.RevocationList{
			Number: big.NewInt(number), ThisUpdate: now.Add(-time.Minute), NextUpdate: now.Add(time.Hour),
			RevokedCertificateEntries: []x509.RevocationListEntry{{SerialNumber: big.NewInt(42), RevocationTime: now.Add(-time.Minute)}},
		}, issuer, key)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	initial, err := hostidentity.BuildHostRevocationCheckpoint(1, [][]byte{crl(1)}, issuers, now)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := hostidentity.EncodeHostRevocationCheckpoint(initial)
	if err != nil {
		t.Fatal(err)
	}
	parsed.User = url.UserPassword("ccp_host_crl_publisher", password)
	connect := func() (*sql.DB, *HostCRLAuthority) {
		t.Helper()
		db, err := sql.Open("pgx", parsed.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		var session, effective string
		if err := db.QueryRowContext(ctx, "SELECT session_user,current_user").Scan(&session, &effective); err != nil || session != "ccp_host_crl_publisher" || effective != session {
			t.Fatalf("independent publisher login: %v", err)
		}
		a, err := NewHostCRLAuthority(db)
		if err != nil {
			t.Fatal(err)
		}
		return db, a
	}
	db1, a1 := connect()
	defer db1.Close()
	db2, a2 := connect()
	defer db2.Close()
	if _, err := a1.Load(ctx); err == nil {
		t.Fatal("missing state silently bootstrapped")
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO ccp_host_crl.checkpoint(id,revision,digest,payload) VALUES (1,$1,$2,$3)", initial.Anchor.Revision, initial.Anchor.Digest[:], payload); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		"SELECT payload FROM ccp_host_crl.checkpoint",
		"UPDATE ccp_host_crl.checkpoint SET revision=99",
		"DELETE FROM ccp_host_crl.checkpoint",
		"SET ROLE ccp_host_crl_owner",
		"CREATE TABLE ccp_host_crl.forbidden(id int)",
	} {
		if _, err := db1.ExecContext(ctx, stmt); hostSessionSQLState(err) != "42501" {
			t.Fatalf("publisher unexpectedly permitted %q: %v", stmt, err)
		}
	}
	first, err := a1.Load(ctx)
	if err != nil || first.Anchor != initial.Anchor {
		t.Fatalf("load initial checkpoint: %v", err)
	}
	raw2, raw3 := crl(2), crl(3)
	type result struct {
		anchor hostidentity.HostRevocationCheckpointAnchor
		err    error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	for i, a := range []*HostCRLAuthority{a1, a2} {
		raw := [][]byte{raw2, raw3}[i]
		go func() {
			<-start
			anchor, err := hostidentity.PublishHostRevocationCheckpoint(ctx, a, initial.Anchor, [][]byte{raw}, issuers, now)
			results <- result{anchor, err}
		}()
	}
	close(start)
	winners := 0
	var winner hostidentity.HostRevocationCheckpointAnchor
	for i := 0; i < 2; i++ {
		got := <-results
		if got.err == nil {
			winners++
			winner = got.anchor
		} else if !errors.Is(got.err, hostidentity.ErrHostRevocationCheckpointConflict) {
			t.Fatalf("unexpected CAS error: %v", got.err)
		}
	}
	if winners != 1 || winner.Revision != 2 {
		t.Fatalf("expected single committed winner, got %d", winners)
	}
	if err := db1.Close(); err != nil {
		t.Fatal(err)
	}
	reconnected, a3 := connect()
	defer reconnected.Close()
	got, err := a3.Load(ctx)
	if err != nil || got.Anchor != winner {
		t.Fatalf("reconnect lost checkpoint: %v", err)
	}
	next, err := hostidentity.BuildHostRevocationCheckpoint(3, [][]byte{crl(4)}, issuers, now)
	if err != nil {
		t.Fatal(err)
	}
	nextPayload, err := hostidentity.EncodeHostRevocationCheckpoint(next)
	if err != nil {
		t.Fatal(err)
	}
	// A real uncommitted update must disappear after rollback.
	rollback, err := reconnected.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rollback.Rollback()
	var applied bool
	if err := rollback.QueryRowContext(ctx, "SELECT ccp_host_crl.compare_and_swap($1,$2,$3,$4,$5)", winner.Revision, winner.Digest[:], next.Anchor.Revision, next.Anchor.Digest[:], nextPayload).Scan(&applied); err != nil || !applied {
		t.Fatalf("transaction fixture CAS: %v", err)
	}
	if err := rollback.Rollback(); err != nil {
		t.Fatal(err)
	}
	still, err := a2.Load(ctx)
	if err != nil || still.Anchor != winner {
		t.Fatal("rolled-back CAS became visible")
	}
	bad := next.Anchor.Digest
	bad[0] ^= 1
	if err := db2.QueryRowContext(ctx, "SELECT ccp_host_crl.compare_and_swap($1,$2,$3,$4,$5)", winner.Revision, winner.Digest[:], next.Anchor.Revision, bad[:], nextPayload).Scan(&applied); err != nil || applied {
		t.Fatalf("mismatched payload digest accepted: %v", err)
	}
	confirmed, err := a3.CompareAndSwap(ctx, winner, next)
	if err != nil || !confirmed {
		t.Fatalf("confirmed CAS failed: %v", err)
	}
	final, err := a2.Load(ctx)
	if err != nil || final.Anchor != next.Anchor {
		t.Fatal("committed checkpoint not visible to independent connection")
	}
	if confirmed, err := a2.CompareAndSwap(ctx, winner, next); err != nil || confirmed {
		t.Fatalf("stale CAS unexpectedly succeeded: %v", err)
	}
	cancelled, stop := context.WithCancel(ctx)
	stop()
	if confirmed, err := a2.CompareAndSwap(cancelled, next.Anchor, next); err == nil || confirmed {
		t.Fatal("cancelled transaction returned success")
	}
	// Runtime readers have their own LOGIN, and receive no CAS authority.
	parsed.User = url.UserPassword("ccp_host_crl_reader", password)
	readerDB, err := sql.Open("pgx", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	defer readerDB.Close()
	var login, effective string
	if err := readerDB.QueryRowContext(ctx, "SELECT session_user,current_user").Scan(&login, &effective); err != nil || login != "ccp_host_crl_reader" || effective != login {
		t.Fatalf("reader login not independent: %v", err)
	}
	reader, err := NewCheckedHostCRLReader(ctx, readerDB)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		"SELECT payload FROM ccp_host_crl.checkpoint",
		"UPDATE ccp_host_crl.checkpoint SET revision=99",
		"SET ROLE ccp_host_crl_publisher",
		"SET ROLE ccp_host_crl_owner",
	} {
		if _, err := readerDB.ExecContext(ctx, stmt); hostSessionSQLState(err) != "42501" {
			t.Fatalf("reader unexpectedly permitted %q: %v", stmt, err)
		}
	}
	if err := readerDB.QueryRowContext(ctx, "SELECT ccp_host_crl.compare_and_swap($1,$2,$3,$4,$5)", winner.Revision, winner.Digest[:], next.Anchor.Revision, next.Anchor.Digest[:], nextPayload).Scan(&applied); hostSessionSQLState(err) != "42501" {
		t.Fatalf("reader unexpectedly allowed CAS: %v", err)
	}
	store, err := hostidentity.LoadHostRevocationCheckpointStore(ctx, reader, next.Anchor, issuers, now)
	if err != nil || store == nil || store.ValidateCurrent(now) != nil {
		t.Fatalf("trusted latest anchor rejected: %v", err)
	}
	if store, err := hostidentity.LoadHostRevocationCheckpointStore(ctx, reader, winner, issuers, now); err == nil || store != nil {
		t.Fatal("stale independently pinned anchor accepted")
	}
	// Simulate an administrator restoring the earlier valid, signed payload
	// while the independently trusted expected anchor remains at revision 3.
	if _, err := conn.ExecContext(ctx, "UPDATE ccp_host_crl.checkpoint SET revision=$1,digest=$2,payload=$3 WHERE id=1", initial.Anchor.Revision, initial.Anchor.Digest[:], payload); err != nil {
		t.Fatal(err)
	}
	if store, err := hostidentity.LoadHostRevocationCheckpointStore(ctx, reader, next.Anchor, issuers, now); err == nil || store != nil {
		t.Fatal("restored older signed checkpoint accepted against trusted latest anchor")
	}
	// Install the already-tested authority schema in a separate PostgreSQL
	// service with independent credentials. The primary row was restored
	// above; the external authority never reads that primary database.
	externalURL, err := url.Parse(os.Getenv("CCP_HOST_CRL_ANCHOR_DSN"))
	if err != nil || externalURL.Hostname() != "127.0.0.1" || externalURL.Port() != "5433" || externalURL.Path != "/postgres" {
		t.Fatal("requires separate disposable anchor PostgreSQL service")
	}
	external, err := sql.Open("pgx", externalURL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer external.Close()
	var primarySystem, anchorSystem string
	if err := conn.QueryRowContext(ctx, "SELECT system_identifier::text FROM pg_catalog.pg_control_system()").Scan(&primarySystem); err != nil {
		t.Fatal(err)
	}
	if err := external.QueryRowContext(ctx, "SELECT system_identifier::text FROM pg_catalog.pg_control_system()").Scan(&anchorSystem); err != nil || anchorSystem == primarySystem || anchorSystem == "" {
		t.Fatalf("anchor database is not a separate cluster: %v", err)
	}
	extTx, err := external.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer extTx.Rollback()
	if _, err := extTx.ExecContext(ctx, string(body)); err != nil {
		t.Fatal(err)
	}
	const externalPassword = "anchor-disposable-ci-only"
	for _, role := range []string{"ccp_host_crl_reader", "ccp_host_crl_publisher"} {
		if _, err := extTx.ExecContext(ctx, "ALTER ROLE "+role+" LOGIN PASSWORD '"+externalPassword+"'"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := extTx.ExecContext(ctx, "INSERT INTO ccp_host_crl.checkpoint(id,revision,digest,payload) VALUES (1,$1,$2,$3)", next.Anchor.Revision, next.Anchor.Digest[:], nextPayload); err != nil {
		t.Fatal(err)
	}
	if err := extTx.Commit(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		for _, stmt := range []string{"DROP SCHEMA ccp_host_crl CASCADE", "DROP ROLE ccp_host_crl_reader", "DROP ROLE ccp_host_crl_publisher", "DROP ROLE ccp_host_crl_owner"} {
			if _, err := external.ExecContext(cleanup, stmt); err != nil {
				t.Errorf("anchor cleanup: %v", err)
			}
		}
	}()
	externalURL.User = url.UserPassword("ccp_host_crl_reader", externalPassword)
	anchorDB, err := sql.Open("pgx", externalURL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer anchorDB.Close()
	anchorReader, err := NewCheckedHostCRLReader(ctx, anchorDB)
	if err != nil {
		t.Fatal(err)
	}
	anchorPub, anchorKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const scope = "ccp-disposable-host-crl"
	signer, err := hostidentity.NewHostRevocationAnchorSigner(anchorReader, anchorKey, scope, issuers, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	loadSigned := func(want bool) {
		t.Helper()
		store, err := hostidentity.LoadHostRevocationStoreFromSignedAnchor(ctx, reader, signer, anchorPub, scope, issuers, now)
		if want && (err != nil || store == nil || store.ValidateCurrent(now) != nil) {
			t.Fatalf("current independently signed checkpoint rejected: %v", err)
		}
		if !want && (err == nil || store != nil) {
			t.Fatal("mismatching primary checkpoint accepted")
		}
	}
	loadSigned(false)
	if _, err := conn.ExecContext(ctx, "UPDATE ccp_host_crl.checkpoint SET revision=$1,digest=$2,payload=$3 WHERE id=1", next.Anchor.Revision, next.Anchor.Digest[:], nextPayload); err != nil {
		t.Fatal(err)
	}
	loadSigned(true)
	// Publication advances the independent authority first. Until primary
	// catches up, fresh startup must reject rather than trust the old row.
	externalURL.User = url.UserPassword("ccp_host_crl_publisher", externalPassword)
	anchorPublisherDB, err := sql.Open("pgx", externalURL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer anchorPublisherDB.Close()
	anchorPublisher, err := NewHostCRLAuthority(anchorPublisherDB)
	if err != nil {
		t.Fatal(err)
	}
	raw5 := crl(5)
	advanced, err := hostidentity.PublishHostRevocationCheckpoint(ctx, anchorPublisher, next.Anchor, [][]byte{raw5}, issuers, now)
	if err != nil || advanced.Revision != next.Anchor.Revision+1 {
		t.Fatalf("independent publication: %v", err)
	}
	loadSigned(false)
	replicated, err := hostidentity.ReconcileHostRevocationCheckpoint(ctx, a2, anchorReader, advanced, issuers, now)
	if err != nil || replicated != advanced {
		t.Fatalf("primary checkpoint catch-up: %v", err)
	}
	loadSigned(true)
	replayed, err := hostidentity.ReconcileHostRevocationCheckpoint(ctx, a2, anchorReader, advanced, issuers, now)
	if err != nil || replayed != advanced {
		t.Fatalf("reconciliation replay: %v", err)
	}
	t.Log("host_crl_reconcile=PASS postgres=real clusters=2 authority_first=verified stale_primary=denied recovery=verified replay=noop production=false")
	// Reconnect the anchor reader and rebuild the signer from committed
	// state; the latest revision must survive the adapter lifecycle.
	if err := anchorDB.Close(); err != nil {
		t.Fatal(err)
	}
	externalURL.User = url.UserPassword("ccp_host_crl_reader", externalPassword)
	anchorDB2, err := sql.Open("pgx", externalURL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer anchorDB2.Close()
	anchorReader2, err := NewCheckedHostCRLReader(ctx, anchorDB2)
	if err != nil {
		t.Fatal(err)
	}
	signer, err = hostidentity.NewHostRevocationAnchorSigner(anchorReader2, anchorKey, scope, issuers, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	loadSigned(true)
	t.Log("host_crl_independent_anchor=PASS postgres=real clusters=2 signer=committed rollback=denied mismatch=denied catchup=verified reconnect=verified production=false")
	t.Log("host_crl_reader_anchor=PASS postgres=real login=distinct cas=denied raw_access=denied pinned=verified stale_anchor=denied restored_payload=denied production=false")
	t.Log("host_crl_postgres_cas=PASS postgres=real login=distinct missing=denied raw_access=denied concurrent=single_winner reconnect=verified rollback=verified digest=denied stale=denied production=false")
}
