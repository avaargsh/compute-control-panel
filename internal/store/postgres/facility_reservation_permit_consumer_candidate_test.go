package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/avaargsh/compute-control-panel/internal/pgtest"
)

func testFacilityPermitConsumer(t *testing.T, ctx context.Context, admin *sql.DB) *sql.DB {
	t.Helper()

	consumerDDL, err := os.ReadFile("../../../migrations/candidates/facility_reservation_permit_consumer.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := pgtest.ExecCatalog(ctx, admin, string(consumerDDL)); err != nil {
		t.Fatalf("apply consumer role candidate: %v", err)
	}

	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := pgtest.CleanupRole(cleanup, admin, "ccp_facility_permit_executor_candidate",
			"REASSIGN OWNED BY ccp_facility_permit_executor_candidate TO CURRENT_USER"); err != nil {
			t.Errorf("drop candidate executor: %v", err)
		}
	})

	consumer := testFacilityRestrictedLogin(t, ctx, admin, "ccp_facility_consumer_candidate", "facility_consumer_")
	var restrictedExecutor bool
	var ownedDefiners int
	if err := admin.QueryRowContext(ctx, `SELECT NOT (rolcanlogin OR rolsuper OR rolcreaterole OR rolcreatedb OR rolreplication OR rolbypassrls),
		(SELECT count(*) FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace
		 WHERE n.nspname='public' AND p.proowner=r.oid AND p.prosecdef
		 AND p.proconfig @> ARRAY['search_path=pg_catalog, pg_temp']
		 AND p.proname IN ('compute_facility_claim_reservation_permit','compute_facility_permit_txn_guard',
		 'compute_facility_permit_row_fence','compute_facility_permit_commit_fence','compute_facility_replay_reservation_permit'))
		FROM pg_catalog.pg_roles r WHERE rolname='ccp_facility_permit_executor_candidate'`).Scan(&restrictedExecutor, &ownedDefiners); err != nil ||
		!restrictedExecutor || ownedDefiners != 5 {
		t.Fatalf("executor restricted=%v owned definers=%d err=%v", restrictedExecutor, ownedDefiners, err)
	}

	return consumer
}

func checkFacilityReservationPermitConsumerRoleCandidate(t *testing.T, ctx context.Context, admin, verifier *sql.DB, claim string, issued []any, demands []facilityDemand, add func(*sql.Tx, facilityDemand, any, bool) error) {
	t.Helper()

	consumer := testFacilityPermitConsumer(t, ctx, admin)
	args := issued[:11]

	// Use the same structurally valid donor fixture as the administrative
	// fence test. Reject the missing claim, not an unrelated row constraint.
	state := func(err error, code, message string) bool {
		var pgErr *pgconn.PgError
		return errors.As(err, &pgErr) && pgErr.Code == code && strings.Contains(pgErr.Message, message)
	}
	tx, err := consumer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := add(tx, demands[0], args[8], false); !state(err, "55000", "same-transaction permit claim") {
		t.Fatalf("consumer raw insert without claim was not denied by the row fence: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	var sessionMatches, inheritsWriter, canClaim, canReadPermits, canReadClaims bool
	var canIssue, canInsertClaims, canInsert, canUpdate, canDelete, canTruncate bool
	var canExecutePrivateLock, canExecutePrivateGuard, canUseExecutor bool
	err = consumer.QueryRowContext(ctx, "SELECT "+
		"session_user=current_user,"+
		"pg_has_role(current_user,'ccp_facility_writer_candidate','USAGE'),"+
		"has_function_privilege(current_user,'public.compute_facility_claim_reservation_permit(text,text,text,text,text,text,bigint,text,text,text,text)','EXECUTE'),"+
		"has_function_privilege(current_user,'public.compute_facility_lock_permit_authority(public.compute_facility_reservation_permits)','EXECUTE'),"+
		"has_function_privilege(current_user,'public.compute_facility_permit_txn_guard()','EXECUTE'),"+
		"has_any_column_privilege(current_user,'public.compute_facility_reservation_permits','SELECT'),"+
		"has_any_column_privilege(current_user,'public.compute_facility_reservation_permit_claims','SELECT'),"+
		"has_any_column_privilege(current_user,'public.compute_facility_reservation_permits','INSERT'),"+
		"has_any_column_privilege(current_user,'public.compute_facility_reservation_permit_claims','INSERT'),"+
		"has_any_column_privilege(current_user,'public.compute_facility_capacity_reservations','INSERT'),"+
		"has_any_column_privilege(current_user,'public.compute_facility_capacity_reservations','UPDATE'),"+
		"has_table_privilege(current_user,'public.compute_facility_capacity_reservations','DELETE'),"+
		"has_table_privilege(current_user,'public.compute_facility_capacity_reservations','TRUNCATE'),"+
		"pg_has_role(current_user,'ccp_facility_permit_executor_candidate','MEMBER')").Scan(
		&sessionMatches, &inheritsWriter, &canClaim, &canExecutePrivateLock, &canExecutePrivateGuard,
		&canReadPermits, &canReadClaims, &canIssue, &canInsertClaims, &canInsert, &canUpdate,
		&canDelete, &canTruncate, &canUseExecutor)
	if err != nil {
		t.Fatal(err)
	}
	if !sessionMatches || !inheritsWriter || !canClaim || canExecutePrivateLock || canExecutePrivateGuard ||
		canReadPermits || canReadClaims || canIssue || canInsertClaims || !canInsert ||
		canUpdate || canDelete || canTruncate || canUseExecutor {
		t.Fatalf("consumer privileges: session=%v writer=%v claim=%v private_lock=%v private_guard=%v permits_read=%v claims_read=%v issue=%v claims_insert=%v insert=%v update=%v delete=%v truncate=%v executor_role=%v",
			sessionMatches, inheritsWriter, canClaim, canExecutePrivateLock, canExecutePrivateGuard,
			canReadPermits, canReadClaims, canIssue, canInsertClaims, canInsert, canUpdate,
			canDelete, canTruncate, canUseExecutor)
	}

	for _, query := range []string{
		"SET ROLE ccp_facility_permit_executor_candidate",
		"SET ROLE ccp_facility_verifier_candidate",
		"SELECT public.compute_facility_lock_permit_signers(NULL::public.compute_facility_reservation_permits)",
		"SET ROLE postgres",
		"SELECT permit_id FROM public.compute_facility_reservation_permits",
		"SELECT permit_id FROM public.compute_facility_reservation_permit_claims",
		"INSERT INTO public.compute_facility_reservation_permit_claims (permit_id) VALUES ('forged')",
		"UPDATE public.compute_outbox_events SET event_id=event_id WHERE false",
		"UPDATE public.compute_workloads SET workload_id=workload_id WHERE false",
		"UPDATE public.compute_facility_capacity_domains SET domain_id=domain_id WHERE false",
		"UPDATE public.compute_facility_capacity_reservations SET watts=watts WHERE false",
		"ALTER TABLE public.compute_facility_capacity_reservations DISABLE TRIGGER facility_permit_row_fence",
		"SET session_replication_role='replica'",
	} {
		if _, err := consumer.ExecContext(ctx, query); !state(err, "42501", "") {
			t.Fatalf("consumer authority unexpectedly available for %q: %v", query, err)
		}
	}

	// Commit, not just claim execution, must reach the restricted definer.
	// The orphan has no ledger rows; the complete competing set is too large
	// for the same physical facility. Both must abort and leave no claim.
	for _, tc := range []struct {
		name    string
		rows    []facilityDemand
		signer  bool
		message string
	}{
		{name: "restricted orphan", message: "exact complete reservation set"},
		{name: "restricted over capacity", rows: demands, message: "exceeds current domain capacity"},
		{name: "restricted changed signer", rows: demands, signer: true, message: "exact complete reservation set"},
	} {
		if !t.Run(tc.name, func(t *testing.T) {
			tx, err := consumer.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, claim, args...); err != nil {
				t.Fatalf("restricted consumer could not claim a verifier-issued permit: %v", err)
			}
			for i, d := range tc.rows {
				if err := add(tx, d, args[8], tc.signer && i == 0); err != nil {
					t.Fatalf("restricted consumer insert: %v", err)
				}
			}
			if err := tx.Commit(); !state(err, "55000", tc.message) {
				t.Fatalf("restricted consumer commit did not reach expected fence: %v", err)
			}
			var claims, holds int
			if err := admin.QueryRowContext(ctx, `SELECT
				(SELECT count(*) FROM public.compute_facility_reservation_permit_claims),
				(SELECT count(*) FROM public.compute_facility_capacity_reservations WHERE allocation_id=$1)`,
				args[2]).Scan(&claims, &holds); err != nil || claims != 0 || holds != 0 {
				t.Fatalf("consumer rollback leaked claims=%d holds=%d err=%v", claims, holds, err)
			}
		}) {
			t.FailNow()
		}
	}

	// The preceding failures prove that the restricted definer is reachable,
	// not that it can validate a complete, admissible set. Temporarily raise
	// fixture headroom via the independent administrator, then exercise the
	// same exact verifier permit with the unmodified restricted login.
	// Keep all reservation rows rollback-only: release authority for these
	// candidate receipts is not implemented. Restore the original budgets
	// before the surrounding negative-control and replay checks continue.
	if !t.Run("restricted complete rollback", func(t *testing.T) {
		setHeadroom := func(ctx context.Context, from, to int64) error {
			tx, err := admin.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			defer tx.Rollback()
			for _, d := range demands {
				result, err := tx.ExecContext(ctx, `UPDATE public.compute_facility_capacity_domains
					SET rated_watts=$4,qualified_watts=$4,operational_watts=$4
					WHERE domain_id=$1 AND kind=$2
					AND rated_watts=$3 AND qualified_watts=$3 AND operational_watts=$3`,
					d.Domain.ID, d.Domain.Kind, from, to)
				if err != nil {
					return err
				}
				if n, err := result.RowsAffected(); err != nil || n != 1 {
					return fmt.Errorf("fixture domain %s: changed rows=%d err=%v", d.Domain.ID, n, err)
				}
			}
			return tx.Commit()
		}
		if err := setHeadroom(ctx, 12000, 20000); err != nil {
			t.Fatalf("enable isolated fixture headroom: %v", err)
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := setHeadroom(cleanup, 20000, 12000); err != nil {
				t.Errorf("restore original fixture headroom: %v", err)
			}
		}()
		tx, err := consumer.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, claim, args...); err != nil {
			t.Fatalf("restricted complete claim: %v", err)
		}
		for _, d := range demands {
			if err := add(tx, d, args[8], false); err != nil {
				t.Fatalf("restricted complete insert: %v", err)
			}
		}
		if _, err := tx.ExecContext(ctx, "SET CONSTRAINTS ALL IMMEDIATE"); err != nil {
			t.Fatalf("restricted complete fence rejected: %v", err)
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_facility_capacity_reservations
			WHERE allocation_id=$1 AND state='RESERVED'`, args[2]).Scan(&count); err != nil || count != len(demands) {
			t.Fatalf("restricted complete rows=%d want=%d err=%v", count, len(demands), err)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}

		// Fresh short-lived permit, same exact receipt set and restricted
		// identities. Leave the constraints deferred throughout this
		// transaction: an early SET CONSTRAINTS is a separate unresolved
		// trust boundary, not covered by this normal COMMIT regression.
		short := slices.Clone(issued)
		short[0] = testDigest([]byte("expire-before-commit-" + args[2].(string)))
		short[11] = int64(5)
		if _, err := verifier.ExecContext(ctx, facilityPermitFixtureInsertSQL, short...); err != nil {
			t.Fatalf("issue short-lived permit: %v", err)
		}
		var deadline time.Time
		if err := admin.QueryRowContext(ctx, `SELECT valid_until FROM public.compute_facility_reservation_permits
			WHERE permit_id=$1`, short[0]).Scan(&deadline); err != nil {
			t.Fatal(err)
		}
		expiring, err := consumer.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			t.Fatal(err)
		}
		defer expiring.Rollback()
		if _, err := expiring.ExecContext(ctx, claim, short[:11]...); err != nil {
			t.Fatalf("pre-expiry claim: %v", err)
		}
		for _, d := range demands {
			if err := add(expiring, d, short[8], false); err != nil {
				t.Fatalf("pre-expiry complete insert: %v", err)
			}
		}
		var rows int
		var live bool
		if err := expiring.QueryRowContext(ctx, `SELECT count(*),clock_timestamp()<$2::timestamptz
			FROM public.compute_facility_capacity_reservations
			WHERE allocation_id=$1 AND state='RESERVED' AND reserved_at<$2::timestamptz`,
			args[2], deadline).Scan(&rows, &live); err != nil || rows != len(demands) || !live {
			t.Fatalf("expiry fixture not complete before deadline: rows=%d want=%d live=%v err=%v", rows, len(demands), live, err)
		}
		// Wait on PostgreSQL's clock rather than guessing local clock skew.
		if _, err := expiring.ExecContext(ctx, `SELECT pg_sleep(
			GREATEST(0,EXTRACT(EPOCH FROM ($1::timestamptz-clock_timestamp())))::double precision+0.05)`, deadline); err != nil {
			t.Fatal(err)
		}
		if err := expiring.QueryRowContext(ctx, "SELECT clock_timestamp() >= $1::timestamptz", deadline).Scan(&live); err != nil || !live {
			t.Fatalf("database deadline was not reached: expired=%v err=%v", live, err)
		}
		if err := expiring.Commit(); !state(err, "55000", "facility permit or receipt expired at commit fence") {
			t.Fatalf("expired complete transaction reached COMMIT or failed for another reason: %v", err)
		}
		var claims, holds int
		if err := admin.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM public.compute_facility_reservation_permit_claims WHERE allocation_id=$1),
			(SELECT count(*) FROM public.compute_facility_capacity_reservations WHERE allocation_id=$1)`,
			args[2]).Scan(&claims, &holds); err != nil || claims != 0 || holds != 0 {
			t.Fatalf("restricted positive rollback leaked claims=%d holds=%d err=%v", claims, holds, err)
		}
	}) {
		t.FailNow()
	}
	t.Log("facility_reservation_permit_commit_expiry=PASS postgres=real login=restricted claim=before_expiry complete_rows=before_expiry deferred_commit=denied rollback=verified early_constraint_boundary=hold production=false")
	t.Log("facility_reservation_permit_consumer_complete=PASS postgres=real login=restricted exact_set=validated headroom=restored disposition=rollback_only production=false")

	t.Log("facility_reservation_permit_consumer_role=PASS postgres=real login=restricted raw_insert=denied claim=only permit_read=denied claim_read=denied writer_authority=locked executor=nologin definer=restricted orphan=denied over_capacity=denied signer_tampering=denied rollback=verified production=false")
}
