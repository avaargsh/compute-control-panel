package postgres

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/pgtest"
)

func TestHostObserverCandidateRestrictedRead(t *testing.T) {
	admin := openIntegrationDB(t)
	_, binding := hostSessionFixture(t, admin)
	tenant := "tenant-observer-" + randomSuffix(t)
	provisionHostSessionSubjectGrant(t, admin, binding, tenant)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, release, err := pgtest.LockCatalogConn(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	// Candidate DDL is deliberately outside the numbered migration directory.
	// Roll back all catalog changes; this test does not provision production access.
	body, err := os.ReadFile("../../../migrations/candidates/host_observer.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, string(body)); err != nil {
		t.Fatalf("apply candidate observer DDL: %v", err)
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL ROLE ccp_host_observer"); err != nil {
		t.Fatal(err)
	}
	const query = `SELECT epoch, sequence, observed_at FROM public.compute_host_observer_snapshot($1,$2,$3,$4,$5,$6)`
	var epoch, seq int64
	var observed time.Time
	if err := tx.QueryRowContext(ctx, query, tenant, binding.Subject, binding.HostID, binding.ProviderID, binding.ClusterScope, binding.NodeUID).Scan(&epoch, &seq, &observed); err != nil || epoch != 0 || seq != 0 || observed.IsZero() {
		t.Fatalf("missing session projection: epoch=%d seq=%d observed=%v err=%v", epoch, seq, observed, err)
	}
	projected, err := readRestrictedHostHeartbeat(ctx, tx, tenant, binding, time.Minute)
	if err != nil || projected.Epoch != 0 || projected.Freshness.ReasonCode != "HOST_SESSION_MISSING" {
		t.Fatalf("sanitized missing-session projection: %+v err=%v", projected, err)
	}
	deny := func(statement string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, "SAVEPOINT observer_denied"); err != nil {
			t.Fatal(err)
		}
		_, err := tx.ExecContext(ctx, statement, args...)
		if err == nil || hostSessionSQLState(err) != "42501" {
			t.Fatalf("observer privilege not denied: %v", err)
		}
		if _, err := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT observer_denied"); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, "RELEASE SAVEPOINT observer_denied"); err != nil {
			t.Fatal(err)
		}
	}
	deny("SELECT session_id FROM public.compute_host_sessions")
	deny("SELECT digest FROM public.compute_host_session_heartbeats")
	deny("SELECT subject FROM public.compute_host_identity_subject_grants")
	deny("DELETE FROM public.compute_host_session_heartbeats")
	deny("SELECT * FROM public.compute_host_session_start_authenticated($1,0,'forbidden',30)", binding.Subject)
	deny("SELECT * FROM public.compute_host_identity_subject_resolve($1)", binding.Subject)
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM public.compute_host_observer_snapshot($1,$2,$3,$4,$5,$6)", tenant+"-foreign", binding.Subject, binding.HostID, binding.ProviderID, binding.ClusterScope, binding.NodeUID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("foreign tenant returned rows=%d err=%v", count, err)
	}
	if _, err := tx.ExecContext(ctx, "RESET ROLE"); err != nil {
		t.Fatal(err)
	}
	// Use the actual existing authenticated write functions in the same fixture
	// transaction; no test-only receipt format or second session store.
	var sessionID string
	if err := tx.QueryRowContext(ctx, "SELECT session_id FROM public.compute_host_session_start_authenticated($1,0,$2,60)", binding.Subject, "observer-start-"+randomSuffix(t)).Scan(&sessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "SELECT * FROM public.compute_host_session_heartbeat_authenticated($1,1,$2,1,$3)", binding.Subject, sessionID, "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL ROLE ccp_host_observer"); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(ctx, query, tenant, binding.Subject, binding.HostID, binding.ProviderID, binding.ClusterScope, binding.NodeUID).Scan(&epoch, &seq, &observed); err != nil || epoch != 1 || seq != 1 {
		t.Fatalf("latest receipt projection: epoch=%d seq=%d err=%v", epoch, seq, err)
	}
	projected, err = readRestrictedHostHeartbeat(ctx, tx, tenant, binding, time.Minute)
	if err != nil || projected.Epoch != 1 || projected.Sequence != 1 || projected.Freshness.State != hostidentity.HeartbeatFresh || projected.LastRecordedAt.IsZero() {
		t.Fatalf("sanitized fresh projection: %+v err=%v", projected, err)
	}
	if got, err := readRestrictedHostHeartbeat(ctx, tx, tenant+"-foreign", binding, time.Minute); !errors.Is(err, ErrHostSessionUnauthorized) || got != (hostHeartbeatObservation{}) {
		t.Fatalf("foreign sanitized query: %+v err=%v", got, err)
	}
	if _, err := tx.ExecContext(ctx, "RESET ROLE"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE public.compute_host_identity_subject_grants SET revoked_at=pg_catalog.clock_timestamp(), revocation_reason='OBSERVER_TEST' WHERE subject=$1", binding.Subject); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL ROLE ccp_host_observer"); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM public.compute_host_observer_snapshot($1,$2,$3,$4,$5,$6)", tenant, binding.Subject, binding.HostID, binding.ProviderID, binding.ClusterScope, binding.NodeUID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("revoked grant returned rows=%d err=%v", count, err)
	}
	if got, err := readRestrictedHostHeartbeat(ctx, tx, tenant, binding, time.Minute); !errors.Is(err, ErrHostSessionUnauthorized) || got != (hostHeartbeatObservation{}) {
		t.Fatalf("revoked sanitized query: %+v err=%v", got, err)
	}
}
