package postgres

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestCreateWakeupTransactionFenceCandidatePostgres(t *testing.T) {
	db := openIntegrationDB(t)
	repo, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	fixture := func(t *testing.T) (AcceptWorkloadParams, CreateWakeupCandidate) {
		t.Helper()
		p := newCreateWakeupFixture(t, repo, ctx, nil)
		c, err := repo.GetAcceptedCreateWakeup(ctx, p.Workload.TenantID, p.OperationEventID)
		if err != nil {
			t.Fatal(err)
		}
		return p, c
	}
	begin := func(t *testing.T) *sql.Tx {
		t.Helper()
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback() })
		return tx
	}
	reject := func(t *testing.T, candidate CreateWakeupCandidate, wanted error) {
		t.Helper()
		tx := begin(t)
		defer tx.Rollback()
		fresh, err := repo.lockAcceptedCreateWakeup(ctx, tx, candidate)
		if !errors.Is(err, wanted) || fresh.Intent.Resources != nil || fresh.Acceptance.Operation.ID != "" {
			t.Fatalf("expected empty fail-closed evidence (%v), got %v", wanted, err)
		}
	}
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("exact_graph_locks_claim_start_and_rollback", func(t *testing.T) {
		p, candidate := fixture(t)
		tx := begin(t)
		// The caller's in-memory Intent is mutable and never authority.
		candidate.Intent.Resources.Accelerators[0].Count = 99
		fresh, err := repo.lockAcceptedCreateWakeup(ctx, tx, candidate)
		if err != nil || fresh.Intent.Resources.Accelerators[0].Count != 2 {
			t.Fatalf("fresh durable intent: %v", err)
		}
		// Independent connection(s) cannot take write locks while the
		// transaction holds the precise graph. Use NOWAIT, not wall-clock
		// timing, to prove actual PG row-lock contention.
		for _, probe := range []struct{ name, query, id string }{
			{"operation", "SELECT compute_operation_id FROM public.compute_operations WHERE compute_operation_id=$1 FOR UPDATE NOWAIT", p.Operation.ID},
			{"workload", "SELECT workload_id FROM public.compute_workloads WHERE workload_id=$1 FOR UPDATE NOWAIT", p.Workload.WorkloadID},
			{"allocation", "SELECT allocation_id FROM public.compute_allocations WHERE allocation_id=$1 FOR UPDATE NOWAIT", p.AllocationID},
			{"provider-drain", "SELECT provider_id FROM public.compute_providers WHERE provider_id=$1 FOR UPDATE NOWAIT", p.ProviderID},
			{"causal-workload-event", "SELECT event_id FROM public.compute_outbox_events WHERE event_id=$1 FOR UPDATE NOWAIT", p.Workload.EventID},
			{"causal-operation-event", "SELECT event_id FROM public.compute_outbox_events WHERE event_id=$1 FOR UPDATE NOWAIT", p.OperationEventID},
		} {
			other := begin(t)
			var id string
			err := other.QueryRowContext(ctx, probe.query, probe.id).Scan(&id)
			_ = other.Rollback()
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
				t.Fatalf("%s: expected conflicting writer lock denial, got %v", probe.name, err)
			}
			t.Logf("real PostgreSQL concurrent writer blocked: %s SQLSTATE 55P03", probe.name)
		}

		// Exercise the existing journal CAS implementation directly in a
		// transaction that will never commit. There is no effect executor.
		leased, err := transitionOperationLocked(ctx, tx, fresh.Acceptance.Operation,
			func(o operation.Operation, now time.Time) (operation.Operation, error) {
				return o.Claim(1, "fixture-create-worker", now, time.Minute)
			})
		if err != nil || leased.Status != operation.Leased || leased.Version != 2 || leased.FenceToken != 1 {
			t.Fatalf("rollback-only claim %+v %v", leased, err)
		}
		if _, err := repo.lockAcceptedCreateWakeup(ctx, tx, fresh); !errors.Is(err, operation.ErrStale) {
			t.Fatalf("old claim version admitted: %v", err)
		}
		fresh.Acceptance.Operation = leased
		fresh, err = repo.lockAcceptedCreateWakeup(ctx, tx, fresh)
		if err != nil {
			t.Fatalf("same transaction leased reread: %v", err)
		}
		for _, bad := range []struct {
			owner string
			fence uint64
		}{{"other-worker", 1}, {"fixture-create-worker", 2}} {
			_, err := transitionOperationLocked(ctx, tx, fresh.Acceptance.Operation,
				func(o operation.Operation, now time.Time) (operation.Operation, error) {
					return o.Start(2, bad.owner, bad.fence, now)
				})
			if !errors.Is(err, operation.ErrStaleLease) {
				t.Fatalf("bad lease admitted: %v", err)
			}
		}
		started, err := transitionOperationLocked(ctx, tx, fresh.Acceptance.Operation,
			func(o operation.Operation, now time.Time) (operation.Operation, error) {
				return o.Start(2, "fixture-create-worker", 1, now)
			})
		if err != nil || started.Status != operation.InFlight || started.Version != 3 || started.FenceToken != 1 {
			t.Fatalf("rollback-only start %+v %v", started, err)
		}
		// Uncommitted transitions are invisible even on a separate reader.
		old, err := repo.GetOperation(ctx, p.Workload.TenantID, p.Operation.ID)
		if err != nil || old.Status != operation.Pending || old.Version != 1 || old.FenceToken != 0 {
			t.Fatalf("uncommitted journal visible %+v %v", old, err)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		old, err = repo.GetOperation(ctx, p.Workload.TenantID, p.Operation.ID)
		if err != nil || old.Status != operation.Pending || old.Version != 1 || old.FenceToken != 0 {
			t.Fatalf("rollback failed %+v %v", old, err)
		}
		// A real drain can advance only after release of our provider lock.
		if _, err := repo.BeginProviderDrain(ctx, p.ProviderID, 1, "PLANNED_MAINTENANCE"); err != nil {
			t.Fatal(err)
		}
		reject(t, candidate, ErrProviderDraining)
	})

	for _, tc := range []struct {
		name, query, target string
		want                error
	}{
		{"workload_version", "UPDATE public.compute_workloads SET version=version+1 WHERE workload_id=$1", "workload", operation.ErrStale},
		{"workload_generation", "UPDATE public.compute_workloads SET desired_generation=2 WHERE workload_id=$1", "workload", operation.ErrStale},
		{"workload_intent", "UPDATE public.compute_workloads SET normalized_request=jsonb_set(normalized_request,'{resources,accelerators,0,count}','3'::jsonb) WHERE workload_id=$1", "workload", ErrAcceptanceIncomplete},
		{"allocation_pool", "UPDATE public.compute_allocations SET pool_id='different-pool' WHERE allocation_id=$1", "allocation", operation.ErrStale},
		{"allocation_version", "UPDATE public.compute_allocations SET version=version+1 WHERE allocation_id=$1", "allocation", operation.ErrStale},
		{"allocation_phase", "UPDATE public.compute_allocations SET phase='RELEASED' WHERE allocation_id=$1", "allocation", operation.ErrStale},
		{"event_correlation", "UPDATE public.compute_outbox_events SET correlation_id='other' WHERE event_id=$1", "event", ErrAcceptanceIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, c := fixture(t)
			id := p.Workload.WorkloadID
			if tc.target == "allocation" {
				id = p.AllocationID
			}
			if tc.target == "event" {
				id = p.OperationEventID
			}
			exec(t, tc.query, id)
			reject(t, c, tc.want)
		})
	}
	t.Run("another_worker_claims", func(t *testing.T) {
		p, c := fixture(t)
		// Existing low-level journal fixture simulates a competing worker.
		// It is not a protected CREATE dispatch authorization.
		if _, err := repo.ClaimOperation(ctx, p.Workload.TenantID, p.Operation.ID, 1, "competing-fixture", time.Minute); err != nil {
			t.Fatal(err)
		}
		reject(t, c, operation.ErrStale)
	})
	t.Run("lease_expired_in_locked_transaction", func(t *testing.T) {
		_, c := fixture(t)
		tx := begin(t)
		defer tx.Rollback()
		fresh, err := repo.lockAcceptedCreateWakeup(ctx, tx, c)
		if err != nil {
			t.Fatal(err)
		}
		leased, err := transitionOperationLocked(ctx, tx, fresh.Acceptance.Operation, func(o operation.Operation, now time.Time) (operation.Operation, error) {
			return o.Claim(1, "fixture-expired", now, time.Millisecond)
		})
		if err != nil {
			t.Fatal(err)
		}
		fresh.Acceptance.Operation = leased
		fresh, err = repo.lockAcceptedCreateWakeup(ctx, tx, fresh)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, "SELECT pg_sleep(0.01)"); err != nil {
			t.Fatal(err)
		}
		_, err = transitionOperationLocked(ctx, tx, fresh.Acceptance.Operation, func(o operation.Operation, now time.Time) (operation.Operation, error) {
			return o.Start(2, "fixture-expired", leased.FenceToken, now)
		})
		if !errors.Is(err, operation.ErrLeaseExpired) {
			t.Fatalf("expired lease admitted: %v", err)
		}
	})
}
