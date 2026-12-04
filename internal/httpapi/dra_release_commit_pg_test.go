package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

func testDRAReleaseCommit(t *testing.T, ctx context.Context, db, receiptDB *sql.DB, dsn string, scope DRAHistoryScope, ids [2]DRAHistorySourceIdentity, verifier *provider.DRAUnprepareVerifier, c provider.ReleaseEvidenceCandidate, signed provider.SignedDRAUnprepare, asOf time.Time, ops postgres.HistoricalReleaseOperations) {
	t.Helper()
	allocation := c.Create.AllocationID
	identity, err := json.Marshal([3]string{scope.TenantID, allocation, c.Delete.ID})
	if err != nil {
		t.Fatal(err)
	}
	eventID := draHistoryPayloadDigest("CCP:DRA:ReleaseCommitEvent:v1\n", identity)
	type state struct {
		allocation, workload       string
		av, wv, generation, events int64
	}
	read := func() state {
		t.Helper()
		var s state
		if err := db.QueryRowContext(ctx, `SELECT a.phase,w.observed_phase,a.version,w.version,w.observed_generation,
			(SELECT count(*) FROM public.compute_outbox_events WHERE tenant_id=$1 AND aggregate_type='compute_allocation' AND aggregate_id=$2 AND event_type='compute.allocation.released.v1')
			FROM public.compute_allocations a JOIN public.compute_workloads w USING(tenant_id,workload_id) WHERE a.tenant_id=$1 AND a.allocation_id=$2`, scope.TenantID, allocation).Scan(&s.allocation, &s.workload, &s.av, &s.wv, &s.generation, &s.events); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := read()
	if before.allocation != "RELEASING" || before.workload != "RELEASING" || before.events != 0 {
		t.Fatalf("initial state: %+v", before)
	}
	call := func(candidate provider.ReleaseEvidenceCandidate) (bool, error) {
		return commitDRARelease(ctx, db, scope, ids, verifier, candidate, signed, asOf)
	}
	// These are the existing evidence-only roles, not release authorities.
	// Use real LOGIN connections for the two runtime identities. The history
	// role is NOLOGIN by contract, so assume it only on an isolated test pool.
	t.Run("evidence_roles_cannot_release", func(t *testing.T) {
		assertDenied := func(t *testing.T, role string, restricted *sql.DB) {
			t.Helper()
			var who string
			if err := restricted.QueryRowContext(ctx, "SELECT current_user").Scan(&who); err != nil || who != role {
				t.Fatalf("expected role %s, got %s: %v", role, who, err)
			}
			if fresh, err := commitDRARelease(ctx, restricted, scope, ids, verifier, c, signed, asOf); fresh || !errors.Is(err, postgres.ErrReleaseCommitFence) {
				t.Fatalf("evidence role crossed release boundary: %v %v", fresh, err)
			}
			// Attempt to bypass the controller entirely. A denied UPDATE/INSERT
			// must be a database privilege failure rather than a missing row.
			for _, query := range []string{
				"UPDATE public.compute_allocations SET phase='RELEASED' WHERE tenant_id=$1 AND allocation_id=$2",
				"UPDATE public.compute_workloads SET observed_phase='RELEASED' WHERE tenant_id=$1 AND latest_allocation_id=$2",
				"INSERT INTO public.compute_outbox_events(event_id,producer,event_type,schema_version,tenant_id,aggregate_type,aggregate_id,aggregate_version,occurred_at,correlation_id,payload) VALUES ('role-probe-' || $2,'compute-control-panel','compute.allocation.released.v1',1,$1,'compute_allocation',$2,1,clock_timestamp(),'fixture','{}')",
			} {
				tx, err := restricted.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				_, err = tx.ExecContext(ctx, query, scope.TenantID, allocation)
				rollbackErr := tx.Rollback()
				var sqlState interface{ SQLState() string }
				if !errors.As(err, &sqlState) || sqlState.SQLState() != "42501" || rollbackErr != nil {
					t.Fatalf("role %s bypass probe did not fail with insufficient privilege: %v, rollback=%v", role, err, rollbackErr)
				}
			}
			if got := read(); got != before {
				t.Fatalf("evidence role changed release state: %+v", got)
			}
		}
		t.Run("receipt_ingest_login", func(t *testing.T) {
			assertDenied(t, "ccp_dra_receipt_ingest", receiptDB)
		})
		t.Run("kueue_binding_login", func(t *testing.T) {
			u, err := url.Parse(dsn)
			if err != nil {
				t.Fatal(err)
			}
			u.User = url.UserPassword("ccp_kueue_job_binding", "kueue-binding-ci-only")
			restricted, err := sql.Open("pgx", u.String())
			if err != nil {
				t.Fatal(err)
			}
			defer restricted.Close()
			assertDenied(t, "ccp_kueue_job_binding", restricted)
		})
		t.Run("history_reader_nologin", func(t *testing.T) {
			restricted, err := sql.Open("pgx", dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer restricted.Close()
			restricted.SetMaxOpenConns(1)
			restricted.SetMaxIdleConns(1)
			if _, err := restricted.ExecContext(ctx, "SET ROLE ccp_dra_history_reader"); err != nil {
				t.Fatal(err)
			}
			assertDenied(t, "ccp_dra_history_reader", restricted)
		})
	})
	t.Run("stale_evidence_no_write", func(t *testing.T) {
		bad := c
		bad.Create.Version--
		if fresh, err := call(bad); fresh || !errors.Is(err, postgres.ErrReleaseCommitFence) {
			t.Fatalf("stale: %v %v", fresh, err)
		}
		if got := read(); got != before {
			t.Fatalf("unexpected state: %+v", got)
		}
	})
	t.Run("outbox_failure_rolls_back", func(t *testing.T) {
		// Synthetic collision in the disposable test database. It occurs at
		// the last INSERT, after both UPDATEs, so this proves atomic rollback.
		if _, err := db.ExecContext(ctx, `INSERT INTO public.compute_outbox_events(event_id,producer,event_type,schema_version,tenant_id,aggregate_type,aggregate_id,aggregate_version,occurred_at,correlation_id,payload)
			VALUES($1,'fixture','fixture',1,$2,'fixture',$3,1,clock_timestamp(),'fixture','{}')`, eventID, scope.TenantID, allocation); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := db.ExecContext(ctx, `DELETE FROM public.compute_outbox_events WHERE event_id=$1 AND producer='fixture'`, eventID); err != nil {
				t.Error(err)
			}
		}()
		fresh, err := call(c)
		var sqlState interface{ SQLState() string }
		if fresh || !errors.As(err, &sqlState) || sqlState.SQLState() != "23505" {
			t.Fatalf("expected unique violation: %v %v", fresh, err)
		}
		if got := read(); got != before {
			t.Fatalf("outbox error partially committed: %+v", got)
		}
	})
	t.Run("concurrent_exact_replay", func(t *testing.T) {
		type outcome struct {
			fresh bool
			err   error
		}
		results := make(chan outcome, 2)
		start := make(chan struct{})
		for range 2 {
			go func() { <-start; fresh, err := call(c); results <- outcome{fresh, err} }()
		}
		close(start)
		created := 0
		for range 2 {
			select {
			case got := <-results:
				if got.err != nil {
					t.Fatal(got.err)
				}
				if got.fresh {
					created++
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
		if created != 1 {
			t.Fatalf("expected one commit, got %d", created)
		}
	})
	want := state{"RELEASED", "RELEASED", before.av + 1, before.wv + 1, int64(c.Delete.Generation), 1}
	if got := read(); got != want {
		t.Fatalf("terminal state: %+v want %+v", got, want)
	}
	t.Run("exact_replay_and_conflicting_evidence", func(t *testing.T) {
		if fresh, err := call(c); fresh || err != nil {
			t.Fatalf("exact replay: %v %v", fresh, err)
		}
		bad := c
		bad.PodAbsent.PodListResourceVersion = "successor-rv"
		if fresh, err := call(bad); fresh || !errors.Is(err, postgres.ErrReleaseCommitFence) {
			t.Fatalf("conflicting replay: %v %v", fresh, err)
		}
		if got := read(); got != want {
			t.Fatalf("replay changed state: %+v", got)
		}
	})
	var version int64
	var causation, correlation, phase, digest string
	if err := db.QueryRowContext(ctx, `SELECT aggregate_version,causation_id,correlation_id,payload->>'phase',payload->>'evidence_digest' FROM public.compute_outbox_events WHERE event_id=$1 AND tenant_id=$2`, eventID, scope.TenantID).Scan(&version, &causation, &correlation, &phase, &digest); err != nil || version != 1 || causation != ops.Absence.EventID || correlation != ops.Absence.CorrelationID || phase != "RELEASED" || len(digest) != 71 {
		t.Fatalf("release event %d %q %q %q %q: %v", version, causation, correlation, phase, digest, err)
	}
}
