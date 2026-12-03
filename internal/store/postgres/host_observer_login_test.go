package postgres

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/pgtest"
)

// Commit candidate DDL only on the explicitly disposable CI database so
// that an independent PostgreSQL LOGIN can exercise the real read boundary.
func TestHostObserverCandidateActualLogin(t *testing.T) {
	if os.Getenv("CCP_DISPOSABLE_HOST_OBSERVER_TEST") != "1" {
		t.Skip("requires disposable observer database")
	}
	parsed, err := url.Parse(os.Getenv("DATABASE_URL"))
	if err != nil || parsed.Hostname() != "127.0.0.1" || parsed.Path != "/postgres" {
		t.Fatal("observer acceptance requires disposable loopback PostgreSQL")
	}
	admin := openIntegrationDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	repo, binding := hostSessionFixture(t, admin)
	_, other := hostSessionFixture(t, admin)
	tenant := "tenant-observer-login-" + randomSuffix(t)
	provisionHostSessionSubjectGrant(t, admin, binding, tenant)
	provisionHostSessionSubjectGrant(t, admin, other, tenant+"-other")
	writer, err := hostSessionWriterDB(t)
	if err != nil {
		t.Fatal(err)
	}
	writerRepo, err := NewRepository(writer)
	if err != nil {
		t.Fatal(err)
	}
	conn, release, err := pgtest.LockCatalogConn(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var hadRegisteredAt bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_catalog.has_column_privilege(
		'ccp_host_session_guard_owner','public.compute_host_identity_subject_grants','registered_at','SELECT')`).Scan(&hadRegisteredAt); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile("../../../migrations/candidates/host_observer.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, string(body)); err != nil {
		t.Fatalf("apply observer DDL: %v", err)
	}
	const password = "observer-disposable-ci-only"
	if _, err := tx.ExecContext(ctx, "ALTER ROLE ccp_host_observer LOGIN PASSWORD '"+password+"'"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		statements := []string{
			"DROP FUNCTION public.compute_host_observer_snapshot(text,text,text,text,text,text)",
			"DROP OWNED BY ccp_host_observer",
			"DROP ROLE ccp_host_observer",
		}
		if !hadRegisteredAt {
			statements = append(statements, "REVOKE SELECT (registered_at) ON public.compute_host_identity_subject_grants FROM ccp_host_session_guard_owner")
		}
		for _, statement := range statements {
			if _, err := conn.ExecContext(cleanup, statement); err != nil {
				t.Errorf("observer catalog cleanup: %v", err)
			}
		}
	}()
	parsed.User = url.UserPassword("ccp_host_observer", password)
	connect := func() *sql.DB {
		t.Helper()
		db, err := sql.Open("pgx", parsed.String())
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		var sessionRole, effectiveRole string
		err = db.QueryRowContext(ctx, "SELECT session_user, current_user").Scan(&sessionRole, &effectiveRole)
		if err != nil || sessionRole != "ccp_host_observer" || effectiveRole != sessionRole {
			_ = db.Close()
			t.Fatalf("distinct LOGIN not verified: %v", err)
		}
		return db
	}
	observer := connect()
	defer func() { _ = observer.Close() }()
	read := func(want hostidentity.HeartbeatFreshnessState, reason string, epoch, sequence int64) hostHeartbeatObservation {
		t.Helper()
		got, err := readRestrictedHostHeartbeat(ctx, observer, tenant, binding, time.Minute)
		if err != nil || got.Freshness.State != want || got.Freshness.ReasonCode != reason || got.Epoch != epoch || got.Sequence != sequence {
			t.Fatalf("observer projection=%+v err=%v; want %s %s epoch=%d sequence=%d", got, err, want, reason, epoch, sequence)
		}
		return got
	}
	denied := func(scope string, b hostidentity.Binding) {
		t.Helper()
		got, err := readRestrictedHostHeartbeat(ctx, observer, scope, b, time.Minute)
		if !errors.Is(err, ErrHostSessionUnauthorized) || got != (hostHeartbeatObservation{}) {
			t.Fatalf("foreign or revoked scope leaked data: %+v err=%v", got, err)
		}
	}
	read(hostidentity.HeartbeatUnknown, "HOST_SESSION_MISSING", 0, 0)
	denied(tenant, other)
	denied(tenant+"-foreign", binding)
	for _, statement := range []string{
		"SELECT session_id FROM public.compute_host_sessions",
		"SELECT digest FROM public.compute_host_session_heartbeats",
		"SELECT subject FROM public.compute_host_identity_subject_grants",
		"SELECT provider_id FROM public.compute_providers",
		"DELETE FROM public.compute_host_session_heartbeats",
		"SET ROLE ccp_host_session_guard_owner",
		"SET ROLE ccp_host_session_writer",
		"SELECT * FROM public.compute_host_session_start_authenticated('forbidden',0,'forbidden',30)",
		"SELECT * FROM public.compute_host_identity_subject_resolve('forbidden')",
	} {
		if _, err := observer.ExecContext(ctx, statement); hostSessionSQLState(err) != "42501" {
			t.Fatalf("observer must deny %q: %v", statement, err)
		}
	}
	if _, err := writer.ExecContext(ctx, "SELECT * FROM public.compute_host_observer_snapshot('t','s','h','p','c','n')"); hostSessionSQLState(err) != "42501" {
		t.Fatalf("writer gained observer access: %v", err)
	}
	session, err := writerRepo.StartAuthenticatedHostSession(ctx, AuthenticatedHostSessionStartRequest{
		Subject: binding.Subject, ExpectedEpoch: 0, RequestID: "observer-login-" + randomSuffix(t), TTL: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	read(hostidentity.HeartbeatUnknown, "HOST_HEARTBEAT_MISSING", 1, 0)
	heartbeat := AuthenticatedHostHeartbeatRequest{
		Subject: binding.Subject, Epoch: session.Epoch, SessionID: session.SessionID,
		Sequence: 1, Digest: "sha256:" + strings.Repeat("a", 64),
	}
	disposition, recorded, err := writerRepo.RecordAuthenticatedHostHeartbeat(ctx, heartbeat)
	if err != nil || disposition != hostidentity.Accept {
		t.Fatalf("heartbeat=%s err=%v", disposition, err)
	}
	first := read(hostidentity.HeartbeatFresh, "", 1, 1)
	if !first.LastRecordedAt.Equal(recorded) {
		t.Fatal("observer receipt did not match durable heartbeat")
	}
	disposition, replayed, err := writerRepo.RecordAuthenticatedHostHeartbeat(ctx, heartbeat)
	if err != nil || disposition != hostidentity.Replay || !replayed.Equal(recorded) {
		t.Fatalf("heartbeat replay=%s err=%v", disposition, err)
	}
	if err := observer.Close(); err != nil {
		t.Fatal(err)
	}
	observer = connect()
	again := read(hostidentity.HeartbeatFresh, "", 1, 1)
	if !again.LastRecordedAt.Equal(first.LastRecordedAt) || !again.Freshness.ExpiresAt.Equal(first.Freshness.ExpiresAt) {
		t.Fatal("reconnect or replay extended receipt freshness")
	}
	heartbeat.Sequence = 2
	heartbeat.Digest = "sha256:" + strings.Repeat("b", 64)
	if disposition, _, err := writerRepo.RecordAuthenticatedHostHeartbeat(ctx, heartbeat); err != nil || disposition != hostidentity.Accept {
		t.Fatalf("successor heartbeat=%s err=%v", disposition, err)
	}
	read(hostidentity.HeartbeatFresh, "", 1, 2)
	if _, err := admin.ExecContext(ctx, "UPDATE public.compute_host_identity_subject_grants SET revoked_at=pg_catalog.clock_timestamp(), revocation_reason='OBSERVER_LOGIN_TEST' WHERE subject=$1", binding.Subject); err != nil {
		t.Fatal(err)
	}
	denied(tenant, binding)
	if _, err := repo.BeginProviderDrain(ctx, other.ProviderID, 1, "OBSERVER_LOGIN_TEST"); err != nil {
		t.Fatal(err)
	}
	denied(tenant+"-other", other)
	t.Log("host_observer_login=PASS postgres=real login=distinct reconnect=verified replay=verified latest=verified foreign=denied revoked=denied drain=denied raw_access=denied production=false")
}
