package postgres

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/pgtest"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/jackc/pgx/v5/pgconn"
)

// A durable accepted CREATE and immutable pin shared by the disposable
// transaction and committed recovery rehearsals.
func kueueCapacityCreateFixture(t *testing.T, ctx context.Context, db *sql.DB) (provider.Request, string, string, string, string) {
	t.Helper()
	return kueueCapacityCreateFixtureForScope(t, ctx, db, "tenant-capacity-"+randomSuffix(t), "")
}

func kueueCapacityCreateFixtureForScope(t *testing.T, ctx context.Context, db *sql.DB, tenantID, providerID string) (provider.Request, string, string, string, string) {
	t.Helper()
	repo, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	suffix := randomSuffix(t)
	params := acceptanceFixture(t, tenantID, "idem-workload-"+suffix, "idem-create-"+suffix, "event-capacity-"+suffix)
	if providerID == "" {
		registerAcceptanceProvider(t, repo, ctx, params.ProviderID)
	} else {
		params.ProviderID, params.Operation.ProviderID = providerID, providerID
	}
	accepted, created, err := repo.AcceptWorkload(ctx, params)
	if err != nil || !created {
		t.Fatalf("acceptance: created=%t err=%v", created, err)
	}
	o := accepted.Operation
	req := provider.Request{OperationID: o.ID, TenantID: o.TenantID, WorkloadID: o.WorkloadID,
		ProviderID: o.ProviderID, IdempotencyKey: o.IdempotencyKey, RequestDigest: o.RequestDigest,
		DesiredGeneration: o.Generation, Kind: o.Kind}
	const ns = "tenant-capacity"
	name, uid := "job-"+suffix, "uid-"+suffix
	allocation := accepted.Allocation.AllocationID
	bindings, err := provider.NewPostgresKueueJobBindingStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := bindings.PutCreatePin(ns, req, name, uid); err != nil {
		t.Fatal(err)
	}
	// Test fixture models a provider-confirmed CREATE, never physical readiness.
	if _, err := db.ExecContext(ctx, `UPDATE public.compute_operations SET status='SUCCEEDED',
		provider_resource_id=$3,provider_resource_uid=$4,version=version+1
		WHERE tenant_id=$1 AND compute_operation_id=$2`, req.TenantID, req.OperationID, ns+"/"+name, uid); err != nil {
		t.Fatal(err)
	}
	return req, ns, name, uid, allocation
}

// Disposable rollback-only candidate. The installed runtime schema and
// its roles remain unchanged; no budget or release authority is granted.
func TestKueueCapacityEvidenceCandidatePostgres(t *testing.T) {
	db := openIntegrationDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	req, ns, name, uid, allocation := kueueCapacityCreateFixture(t, ctx, db)
	conn, release, err := pgtest.LockCatalogConn(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	body, err := os.ReadFile("../../../migrations/candidates/kueue_capacity_evidence.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(string(body))
	var granted bool
	if err := tx.QueryRowContext(ctx, `SELECT pg_catalog.has_table_privilege('ccp_kueue_job_binding',
		'public.kueue_capacity_reservation_evidence','INSERT')`).Scan(&granted); err != nil || granted {
		t.Fatalf("candidate granted existing binding writer: %t %v", granted, err)
	}
	source, mapping := kueueCapacityEvidenceFixture(req, ns, name, uid)
	record := func(q provider.Request, s provider.KueueV1Beta2QueueBindingCandidate, seq uint64) (provider.KueuePinnedCapacityReservation, bool, error) {
		return RecordKueueCapacityEvidenceCandidate(ctx, tx, ns, allocation, q, s, mapping, seq)
	}
	check := func(wantCount, wantSequence, wantBytes int64) {
		t.Helper()
		var count, seq, charge int64
		err := tx.QueryRowContext(ctx, `SELECT count(*),coalesce(max(read_sequence),0),coalesce(sum(reserved_bytes),0)
			FROM public.kueue_capacity_reservation_evidence WHERE tenant_id=$1 AND allocation_id=$2`, req.TenantID, allocation).Scan(&count, &seq, &charge)
		if err != nil || count != wantCount || seq != wantSequence || charge != wantBytes {
			t.Fatalf("stored candidate: rows=%d seq=%d bytes=%d err=%v", count, seq, charge, err)
		}
	}
	exec("SAVEPOINT before_reservation")
	first, changed, err := record(req, source, 1)
	if err != nil || !changed || first.Reservation.ReservedBytes != 24<<30 {
		t.Fatalf("first write: %+v %t %v", first, changed, err)
	}
	check(1, 1, 24<<30)
	exec("ROLLBACK TO SAVEPOINT before_reservation")
	check(0, 0, 0)
	first, changed, err = record(req, source, 1)
	if err != nil || !changed {
		t.Fatalf("write after rollback: %t %v", changed, err)
	}
	if got, changed, err := record(req, source, 1); err != nil || changed || got != first {
		t.Fatalf("exact replay: %+v %t %v", got, changed, err)
	}
	newer := source
	newer.Binding.Job.KueueWorkload.ResourceVersion = "newer"
	second, changed, err := record(req, newer, 2)
	if err != nil || !changed || second.Reservation.ReservedBytes != 24<<30 {
		t.Fatalf("CAS snapshot: %+v %t %v", second, changed, err)
	}
	check(1, 2, 24<<30)
	deny := func(q provider.Request, s provider.KueueV1Beta2QueueBindingCandidate, seq uint64) {
		t.Helper()
		if _, changed, err := record(q, s, seq); !errors.Is(err, ErrKueueCapacityEvidenceFence) || changed {
			t.Fatalf("invalid observation wrote evidence: %t %v", changed, err)
		}
		check(1, 2, 24<<30)
	}
	deny(req, source, 1) // older differing resourceVersion
	foreign := req
	foreign.ProviderID = "foreign-provider"
	deny(foreign, newer, 3)
	shrunk := newer
	shrunk.Binding.Job.KueueWorkload.ResourceVersion = "later"
	shrunk.Binding.Job.KueuePodSetAssignmentsJSON = strings.Replace(shrunk.Binding.Job.KueuePodSetAssignmentsJSON, "24Gi", "8Gi", 1)
	deny(req, shrunk, 3)
	unknown := newer
	unknown.Binding.Stage = provider.KueueUnproven
	deny(req, unknown, 3)
	for _, stmt := range []string{
		"UPDATE public.kueue_capacity_reservation_evidence SET reserved_bytes=1",
		"UPDATE public.kueue_capacity_reservation_evidence SET read_sequence=1",
		"DELETE FROM public.kueue_capacity_reservation_evidence",
		"TRUNCATE public.kueue_capacity_reservation_evidence",
	} {
		exec("SAVEPOINT guard")
		if _, err := tx.ExecContext(ctx, stmt); err == nil {
			t.Fatalf("raw destructive mutation accepted: %s", stmt)
		}
		exec("ROLLBACK TO SAVEPOINT guard")
		check(1, 2, 24<<30)
	}

	// A real second transaction must be unable to update any locked source.
	for _, row := range []struct {
		query string
		args  []any
	}{
		{`SELECT version FROM public.compute_workloads WHERE tenant_id=$1 AND workload_id=$2 FOR UPDATE NOWAIT`, []any{req.TenantID, req.WorkloadID}},
		{`SELECT version FROM public.compute_allocations WHERE tenant_id=$1 AND allocation_id=$2 FOR UPDATE NOWAIT`, []any{req.TenantID, allocation}},
		{`SELECT version FROM public.compute_operations WHERE tenant_id=$1 AND compute_operation_id=$2 FOR UPDATE NOWAIT`, []any{req.TenantID, req.OperationID}},
		{`SELECT desired_generation FROM public.kueue_job_create_pins WHERE namespace=$1 AND tenant_id=$2 AND operation_id=$3 FOR UPDATE NOWAIT`, []any{ns, req.TenantID, req.OperationID}},
	} {
		other, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		var v int64
		err = other.QueryRowContext(ctx, row.query, row.args...).Scan(&v)
		_ = other.Rollback()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Fatalf("source lock was not held: %v", err)
		}
	}
	exec("SAVEPOINT supersede")
	exec(`UPDATE public.compute_workloads SET desired_generation=desired_generation+1,
		desired_state='DELETE_REQUESTED',observed_phase='RELEASING',version=version+1
		WHERE tenant_id=$1 AND workload_id=$2`, req.TenantID, req.WorkloadID)
	deny(req, newer, 3)
	exec("ROLLBACK TO SAVEPOINT supersede")
	check(1, 2, 24<<30)
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var absent bool
	if err := db.QueryRowContext(ctx, `SELECT pg_catalog.to_regclass('public.kueue_capacity_reservation_evidence') IS NULL`).Scan(&absent); err != nil || !absent {
		t.Fatalf("candidate schema escaped rollback: absent=%t err=%v", absent, err)
	}
	t.Log("kueue_capacity_evidence=PASS postgres=real schema=rolled_back replay=noop cas=verified source_locks=verified no_budget_release=true production_grant=false")
}
