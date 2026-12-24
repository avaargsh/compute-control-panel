package postgres

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// The schema is committed only in a fresh CI-only database. Exercise the
// write seam, not a scheduler or a production writer. Closing and reconnecting
// models application restart, not a database crash or a network-level lost ACK.
func TestKueueCapacityEvidenceCommittedRecovery(t *testing.T) {
	dsn := os.Getenv("CCP_KUEUE_CAPACITY_CI_DSN")
	if dsn == "" {
		t.Skip("requires dedicated disposable capacity evidence database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ccp_kueue_capacity_ci" {
		t.Fatal("expected disposable loopback capacity evidence database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	connect := func(dsn string) *sql.DB {
		t.Helper()
		db, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		var name string
		if err := db.QueryRowContext(ctx, "SELECT current_database()").Scan(&name); err != nil || name != "ccp_kueue_capacity_ci" {
			t.Fatalf("wrong disposable database: %q %v", name, err)
		}
		return db
	}
	db := connect(dsn)
	req, ns, name, uid, allocation := kueueCapacityCreateFixture(t, ctx, db)
	source, mapping := kueueCapacityEvidenceFixture(req, ns, name, uid)
	record := func(tx *sql.Tx, s provider.KueueV1Beta2QueueBindingCandidate, seq uint64) (provider.KueuePinnedCapacityReservation, bool, error) {
		return RecordKueueCapacityEvidenceCandidate(ctx, tx, ns, allocation, req, s, mapping, seq)
	}
	check := func(reader *sql.DB, wantCount int, want provider.KueuePinnedCapacityReservation) {
		t.Helper()
		var count int
		if err := reader.QueryRowContext(ctx, "SELECT count(*) FROM public.kueue_capacity_reservation_evidence").Scan(&count); err != nil || count != wantCount {
			t.Fatalf("committed row count=%d want=%d err=%v", count, wantCount, err)
		}
		if count == 0 {
			return
		}
		var raw []byte
		var digest string
		var seq, charge int64
		err := reader.QueryRowContext(ctx, `SELECT evidence,evidence_digest,read_sequence,reserved_bytes
			FROM public.kueue_capacity_reservation_evidence WHERE tenant_id=$1 AND allocation_id=$2`, req.TenantID, allocation).Scan(&raw, &digest, &seq, &charge)
		if err != nil {
			t.Fatal(err)
		}
		got, err := decodeKueueCapacityEvidence(raw, digest, seq, charge)
		if err != nil || got != want || charge != 24<<30 {
			t.Fatalf("committed snapshot: seq=%d bytes=%d err=%v", seq, charge, err)
		}
	}
	begin := func(db *sql.DB) (*sql.Tx, int) {
		t.Helper()
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback() })
		var pid int
		if err := tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return tx, pid
	}
	commit := func(tx *sql.Tx) {
		t.Helper()
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	// Two independent active transactions contend for the same CREATE lineage;
	// PostgreSQL must prove the second backend waits on the first.
	first, firstPID := begin(db)
	want, changed, err := record(first, source, 1)
	if err != nil || !changed || want.Reservation.ReservedBytes != 24<<30 {
		t.Fatalf("first provisional write: %t %v", changed, err)
	}
	check(db, 0, provider.KueuePinnedCapacityReservation{})
	second, secondPID := begin(db)
	if secondPID == firstPID {
		t.Fatal("expected independent database backends")
	}
	type result struct {
		got     provider.KueuePinnedCapacityReservation
		changed bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		got, changed, err := record(second, source, 1)
		done <- result{got, changed, err}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var blocked bool
		if err := db.QueryRowContext(ctx, "SELECT $1::integer = ANY(pg_catalog.pg_blocking_pids($2::integer))", firstPID, secondPID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case r := <-done:
			t.Fatalf("concurrent write completed before first commit: %t %v", r.changed, r.err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("PostgreSQL did not observe the CREATE lineage lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	commit(first)
	select {
	case r := <-done:
		if r.err != nil || r.changed || r.got != want {
			t.Fatalf("concurrent replay: %t %v", r.changed, r.err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	commit(second)
	check(db, 1, want)

	// Actually terminate the backend holding a newer, uncommitted snapshot.
	// Recovery must leave the previously committed evidence intact.
	newer := source
	newer.Binding.Job.KueueWorkload.ResourceVersion = "recovery-newer"
	lost, pid := begin(db)
	next, changed, err := record(lost, newer, 2)
	if err != nil || !changed {
		t.Fatalf("provisional advance: %t %v", changed, err)
	}
	check(db, 1, want)
	var terminated bool
	if err := db.QueryRowContext(ctx, "SELECT pg_catalog.pg_terminate_backend($1,5000)", pid).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate uncommitted backend: %t %v", terminated, err)
	}
	if err := lost.Commit(); err == nil {
		t.Fatal("terminated transaction reported committed")
	}
	check(db, 1, want)
	retry, _ := begin(db)
	if got, changed, err := record(retry, newer, 2); err != nil || !changed || got != next {
		t.Fatalf("retry after uncommitted connection loss: %t %v", changed, err)
	}
	commit(retry)
	// Deliberately discard the result instead of passing it to a worker's
	// caller. Replay after reconnect models an ACK lost after commit.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	recovered := connect(dsn)
	check(recovered, 1, next)
	replay, _ := begin(recovered)
	if got, changed, err := record(replay, newer, 2); err != nil || changed || got != next {
		t.Fatalf("reconnected committed replay: %t %v", changed, err)
	}
	commit(replay)
	unknown := newer
	unknown.Binding.Stage = provider.KueueUnproven
	for _, tc := range []struct {
		source provider.KueueV1Beta2QueueBindingCandidate
		seq    uint64
	}{
		{source, 1},
		{source, 2}, // conflicting payload at committed sequence
		{unknown, 3},
	} {
		tx, _ := begin(recovered)
		if _, changed, err := record(tx, tc.source, tc.seq); changed || !errors.Is(err, ErrKueueCapacityEvidenceFence) {
			t.Fatalf("stale/conflicting/inconclusive recovery advanced snapshot: %t %v", changed, err)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		check(recovered, 1, next)
	}
	// Verify an actual existing restricted login still has no access to
	// the committed disposable candidate table.
	u.User = url.UserPassword("ccp_kueue_job_binding", "kueue-binding-ci-only")
	restricted := connect(u.String())
	var role string
	if err := restricted.QueryRowContext(ctx, "SELECT current_user").Scan(&role); err != nil || role != "ccp_kueue_job_binding" {
		t.Fatalf("restricted connection: %q %v", role, err)
	}
	if _, err := restricted.ExecContext(ctx, "SELECT * FROM public.kueue_capacity_reservation_evidence"); hostSessionSQLState(err) != "42501" {
		t.Fatalf("restricted login unexpectedly read committed evidence: %v", err)
	}
	if _, err := restricted.ExecContext(ctx, "UPDATE public.kueue_capacity_reservation_evidence SET read_sequence=3 WHERE false"); hostSessionSQLState(err) != "42501" {
		t.Fatalf("restricted login unexpectedly updated committed evidence: %v", err)
	}
	check(recovered, 1, next)
	t.Log("kueue_capacity_committed=PASS postgres=real concurrency=observed precommit_backend_loss=rollback postcommit_replay=noop reconnect=true unknown=preserved runtime_grant=false")
}
