package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/pgtest"
)

// Exercise the internal claim as the administrator of the disposable database.
// The runtime roles must not be able to claim or burn permits themselves.
func checkFacilityReservationPermitClaimCandidate(t *testing.T, ctx context.Context, admin, writer, verifier *sql.DB, issue string, issued []any, signers string, winner, loser facilityReserveRequest) {
	t.Helper()
	ddl, err := os.ReadFile("../../../migrations/candidates/facility_reservation_permit_claim.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := pgtest.ExecCatalog(ctx, admin, string(ddl)); err != nil {
		t.Fatal(err)
	}
	const claim = `SELECT public.compute_facility_claim_reservation_permit($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`
	args := slices.Clone(issued[:11])
	state := func(err error, code string) bool {
		var pg interface{ SQLState() string }
		return errors.As(err, &pg) && pg.SQLState() == code
	}
	type executor interface {
		ExecContext(context.Context, string, ...any) (sql.Result, error)
	}
	deny := func(db executor, code, query string, params ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, params...); !state(err, code) {
			t.Fatalf("expected SQLSTATE %s for %s: %v", code, query, err)
		}
	}
	// Check the claim's own statement trigger before the commit fence installs
	// the observations table and its foreign key. Roll back even if the
	// trigger unexpectedly permits the statement.
	if !t.Run("claim truncate immutability before commit fence", func(t *testing.T) {
		tx, err := admin.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, "TRUNCATE public.compute_facility_reservation_permit_claims"); !state(err, "23514") || !strings.Contains(err.Error(), "facility verifier attestation is immutable") {
			t.Fatalf("claim truncate did not reach immutability trigger: %v", err)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
	}) {
		t.FailNow()
	}
	checkFacilityReservationPermitCommitFence(t, ctx, admin, verifier, claim, issued, signers, winner, loser)
	for _, db := range []*sql.DB{writer, verifier} {
		deny(db, "42501", claim, args...)
		deny(db, "42501", "SELECT public.compute_facility_lock_permit_authority(NULL::public.compute_facility_reservation_permits)")
		deny(db, "42501", "SELECT public.compute_facility_lock_permit_signers(NULL::public.compute_facility_reservation_permits)")
		deny(db, "42501", "INSERT INTO public.compute_facility_reservation_permit_claims (permit_id,allocation_id) VALUES ($1,$2)", args[0], args[2])
		deny(db, "42501", "SELECT * FROM public.compute_facility_reservation_permit_claims")
		deny(db, "42501", "UPDATE public.compute_facility_reservation_permit_claims SET claimed_at=clock_timestamp() WHERE false")
		deny(db, "42501", "DELETE FROM public.compute_facility_reservation_permit_claims WHERE false")
	}
	for i := range args {
		wrong := slices.Clone(args)
		if i == 6 {
			wrong[i] = int64(999)
		} else {
			wrong[i] = "substituted"
		}
		deny(admin, "55000", claim, wrong...)
	}

	// A verifier-issued permit must reference the independently registered
	// key, not just contain a syntactically valid digest.
	var wrongSigners []map[string]string
	if err := json.Unmarshal([]byte(signers), &wrongSigners); err != nil {
		t.Fatal(err)
	}
	wrongSigners[0]["public_key_sha256"] = testDigest([]byte("unregistered-permit-signer"))
	wrongJSON, err := json.Marshal(wrongSigners)
	if err != nil {
		t.Fatal(err)
	}
	wrongPermit := slices.Clone(issued)
	wrongPermit[0] = testDigest([]byte("wrong-signer-" + issued[2].(string)))
	wrongPermit[18] = string(wrongJSON)
	if _, err := verifier.ExecContext(ctx, issue, wrongPermit...); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.ExecContext(ctx, claim, wrongPermit[:11]...); !state(err, "55000") || !strings.Contains(err.Error(), "facility permit signer not current") {
		t.Fatalf("unregistered signer reached claim: %v", err)
	}
	const revokeSigner = `UPDATE public.compute_facility_signer_keys SET revoked_at=clock_timestamp()
		WHERE facility_id=$1 AND role='power-budget'`
	t.Run("permit signer revocation", func(t *testing.T) {
		tx, err := admin.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, revokeSigner, args[1]); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, claim, args...); !state(err, "55000") || !strings.Contains(err.Error(), "facility permit signer not current") {
			t.Fatalf("revoked signer reached claim: %v", err)
		}
	})
	t.Run("permit signer revocation lock", func(t *testing.T) {
		holder, err := admin.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback()
		if _, err := holder.ExecContext(ctx, claim, args...); err != nil {
			t.Fatal(err)
		}
		revoker, err := admin.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer revoker.Rollback()
		if _, err := revoker.ExecContext(ctx, "SET LOCAL lock_timeout='100ms'"); err != nil {
			t.Fatal(err)
		}
		_, err = revoker.ExecContext(ctx, revokeSigner, args[1])
		if !state(err, "55P03") {
			t.Fatalf("signer revocation bypassed claim lock: %v", err)
		}
	})
	if !t.Failed() {
		t.Log("facility_reservation_permit_signer_pin=PASS postgres=real wrong_key=denied revoked=denied revocation_lock=observed production=false")
	}

	// A permit attests to the accepted request, not merely the existence of
	// an allocation in PENDING. Simulate authority drift after issuance while
	// preserving the earlier phase and generation.
	for _, change := range []struct {
		name, query string
		param       any
	}{
		{"workload version", "UPDATE public.compute_workloads SET version=version+1 WHERE workload_id=$1", args[3]},
		{"allocation version", "UPDATE public.compute_allocations SET version=version+1 WHERE allocation_id=$1", args[2]},
		{"workload request", "UPDATE public.compute_workloads SET request_digest='sha256:' || repeat('f',64) WHERE workload_id=$1", args[3]},
		{"CREATE request", "UPDATE public.compute_operations SET provider_request_digest='sha256:' || repeat('f',64) WHERE compute_operation_id=$1", args[7]},
		{"project scope", "UPDATE public.compute_workloads SET project_id=project_id || '-substituted' WHERE workload_id=$1", args[3]},
		{"pool scope", "UPDATE public.compute_allocations SET pool_id=pool_id || '-substituted' WHERE allocation_id=$1", args[2]},
	} {
		if !t.Run("stale permit "+change.name, func(t *testing.T) {
			tx, err := admin.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			result, err := tx.ExecContext(ctx, change.query, change.param)
			if err != nil {
				t.Fatal(err)
			}
			if count, err := result.RowsAffected(); err != nil || count != 1 {
				t.Fatalf("changed authority rows=%d err=%v", count, err)
			}
			if _, err := tx.ExecContext(ctx, claim, args...); !state(err, "55000") {
				t.Fatalf("stale permit accepted after %s: %v", change.name, err)
			}
		}) {
			t.FailNow()
		}
	}
	t.Log("facility_reservation_permit_authority_pin=PASS postgres=real workload_version=exact allocation_version=exact workload_request=exact create_request=exact project_scope=exact pool_scope=exact rollback=true production=false")

	// The CREATE pin cannot authorize a generation with a second operation.
	// Exercise valid database rows of every kind, not malformed INSERTs.
	const insertSibling = `INSERT INTO public.compute_operations
		(compute_operation_id,tenant_id,workload_id,allocation_id,provider_id,
		 operation_kind,desired_generation,provider_request_digest,idempotency_key,status,
		 target_resource_id,target_resource_uid)
		SELECT compute_operation_id || '-permit-sibling-' || $2::text,tenant_id,workload_id,
		       allocation_id,provider_id,$2,desired_generation,$3,idempotency_key || '-permit-sibling-' || $2::text,'PENDING',
		       CASE WHEN $2::text='CREATE' THEN NULL ELSE 'fixture-target' END,
		       CASE WHEN $2::text='CREATE' THEN NULL ELSE 'fixture-uid' END
		FROM public.compute_operations WHERE compute_operation_id=$1`
	for _, kind := range []string{"CREATE", "UPDATE", "DELETE"} {
		t.Run("competing "+kind+" authority", func(t *testing.T) {
			tx, err := admin.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			digest := testDigest([]byte("permit-competing-" + kind))
			result, err := tx.ExecContext(ctx, insertSibling, args[7], kind, digest)
			if err != nil {
				t.Fatalf("insert valid competing operation: %v", err)
			}
			if n, err := result.RowsAffected(); err != nil || n != 1 {
				t.Fatalf("competing operation rows=%d err=%v", n, err)
			}
			_, err = tx.ExecContext(ctx, claim, args...)
			if !state(err, "55000") || !strings.Contains(err.Error(), "facility permit competing operation") {
				t.Fatalf("competing %s accepted or rejected for unrelated reason: %v", kind, err)
			}
			if err := tx.Commit(); err == nil {
				t.Fatal("transaction committed after competing operation rejection")
			}
		})
	}
	t.Run("competing operation foreign key lock", func(t *testing.T) {
		holder, err := admin.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback()
		if _, err := holder.ExecContext(ctx, claim, args...); err != nil {
			t.Fatal(err)
		}
		other, err := admin.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer other.Rollback()
		if _, err := other.ExecContext(ctx, "SET LOCAL lock_timeout='100ms'"); err != nil {
			t.Fatal(err)
		}
		_, err = other.ExecContext(ctx, insertSibling, args[7], "CREATE", testDigest([]byte("permit-concurrent-operation")))
		if !state(err, "55P03") {
			t.Fatalf("competing operation crossed authority lock: %v", err)
		}
		if err := other.Rollback(); err != nil {
			t.Fatal(err)
		}
		if err := holder.Rollback(); err != nil {
			t.Fatal(err)
		}
		retry, err := admin.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer retry.Rollback()
		if _, err := retry.ExecContext(ctx, claim, args...); err != nil {
			t.Fatalf("exact retry after competing operation rollback: %v", err)
		}
		if err := retry.Rollback(); err != nil {
			t.Fatal(err)
		}
	})
	var operationCount, claimCount int
	if err := admin.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM public.compute_operations WHERE workload_id=$1 AND tenant_id=$2 AND desired_generation=$3),
		(SELECT count(*) FROM public.compute_facility_reservation_permit_claims WHERE allocation_id=$4)`,
		args[3], args[4], args[6], args[2]).Scan(&operationCount, &claimCount); err != nil || operationCount != 1 || claimCount != 0 {
		t.Fatalf("competing operation probe leaked operations=%d claims=%d err=%v", operationCount, claimCount, err)
	}
	if !t.Failed() {
		t.Log("facility_reservation_permit_operation_cardinality=PASS postgres=real create=denied update=denied delete=denied concurrent_insert=denied exact_retry=verified rollback=verified production=false")
	}

	// The accepted event, not just the operation it names, is authority.
	// A concurrent outbox write must not change that binding under a claim.
	t.Run("accepted event lock", func(t *testing.T) {
		const mutate = `UPDATE public.compute_outbox_events
			SET payload=jsonb_set(payload,'{operation_id}','"substituted"'::jsonb)
			WHERE producer='compute-control-panel' AND tenant_id=$1
			AND aggregate_type='compute_workload' AND aggregate_id=$2
			AND aggregate_version=1 AND event_type='compute.workload.accepted.v1'`
		owner, err := admin.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer owner.Rollback()
		if _, err := owner.ExecContext(ctx, claim, args...); err != nil {
			t.Fatal(err)
		}
		competing, err := admin.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer competing.Rollback()
		if _, err := competing.ExecContext(ctx, "SET LOCAL lock_timeout='100ms'"); err != nil {
			t.Fatal(err)
		}
		if _, err := competing.ExecContext(ctx, mutate, args[4], args[3]); !state(err, "55P03") {
			t.Errorf("accepted event changed while claim held: %v", err)
		}
		if err := competing.Rollback(); err != nil {
			t.Fatal(err)
		}
		if err := owner.Rollback(); err != nil {
			t.Fatal(err)
		}

		// Conversely an existing event writer must cause a bounded,
		// fail-closed claim; releasing it allows an exact retry.
		busy, err := admin.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer busy.Rollback()
		result, err := busy.ExecContext(ctx, mutate, args[4], args[3])
		if err != nil {
			t.Fatal(err)
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			t.Fatalf("accepted event rows=%d err=%v", n, err)
		}
		retry, err := admin.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer retry.Rollback()
		if _, err := retry.ExecContext(ctx, "SET LOCAL statement_timeout='2s'"); err != nil {
			t.Fatal(err)
		}
		if _, err := retry.ExecContext(ctx, claim, args...); !state(err, "55P03") {
			t.Errorf("claim accepted busy event or did not fail fast: %v", err)
		}
		if err := retry.Rollback(); err != nil {
			t.Fatal(err)
		}
		if err := busy.Rollback(); err != nil {
			t.Fatal(err)
		}
		clean, err := admin.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer clean.Rollback()
		if _, err := clean.ExecContext(ctx, claim, args...); err != nil {
			t.Fatalf("exact retry after releasing accepted event: %v", err)
		}
		if err := clean.Rollback(); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := admin.QueryRowContext(ctx, "SELECT count(*) FROM public.compute_facility_reservation_permit_claims").Scan(&count); err != nil || count != 0 {
			t.Fatalf("claim leaked after contention probe: count=%d err=%v", count, err)
		}
	})
	if !t.Failed() {
		t.Log("facility_reservation_permit_event_lock=PASS postgres=real claim_blocks_event_change=true busy_event_claim=denied exact_retry=verified rollback=verified production=false")
	}

	// Expiry is measured on PostgreSQL's clock, not on the caller's clock.
	expiring := slices.Clone(issued)
	expiring[0] = testDigest([]byte("expired-claim-" + issued[2].(string)))
	expiring[11] = int64(2)
	if _, err := verifier.ExecContext(ctx, issue, expiring...); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.ExecContext(ctx, "SELECT pg_sleep(2.1)"); err != nil {
		t.Fatal(err)
	}
	deny(admin, "55000", claim, expiring[:11]...)

	// Revoke in a rollback-only transaction, so the surrounding signature
	// and replay regression can still exercise its own real revocation.
	revoked, err := admin.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer revoked.Rollback()
	if _, err := revoked.ExecContext(ctx, `UPDATE public.compute_facility_mapping_approvals
		SET revoked_at=clock_timestamp() WHERE facility_id=$1`, args[1]); err != nil {
		t.Fatal(err)
	}
	deny(revoked, "55000", claim, args...)
	if err := revoked.Rollback(); err != nil {
		t.Fatal(err)
	}

	// Rollback releases a claim; its eventual consumer must perform the
	// ledger INSERT in this same transaction, not in a separate request.
	tx, err := admin.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, claim, args...); err != nil {
		t.Fatal(err)
	}
	// Revocation must serialize with the claim's approval share lock.
	probe, err := admin.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Rollback()
	if _, err := probe.ExecContext(ctx, "SET LOCAL lock_timeout='100ms'"); err != nil {
		t.Fatal(err)
	}
	deny(probe, "55P03", `UPDATE public.compute_facility_mapping_approvals
		SET revoked_at=clock_timestamp() WHERE facility_id=$1`, args[1])
	if err := probe.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := admin.QueryRowContext(ctx, "SELECT count(*) FROM public.compute_facility_reservation_permit_claims").Scan(&count); err != nil || count != 0 {
		t.Fatalf("claim survived rollback: count=%d err=%v", count, err)
	}

	// Distinct verifier-issued IDs for the same allocation cannot both hold
	// the authority locks. Claim-only transactions are deliberately rolled
	// back: the commit fence requires Claim and the complete ledger set in one
	// transaction, so a standalone claim must never become durable.
	another := slices.Clone(issued)
	another[0] = testDigest([]byte("competing-claim-" + issued[2].(string)))
	if _, err := verifier.ExecContext(ctx, issue, another...); err != nil {
		t.Fatal(err)
	}
	first, err := admin.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := admin.BeginTx(ctx, nil)
	if err != nil {
		_ = first.Rollback()
		t.Fatal(err)
	}
	if _, err := first.ExecContext(ctx, claim, args...); err != nil {
		_ = second.Rollback()
		_ = first.Rollback()
		t.Fatalf("first in-flight claim: %v", err)
	}
	if _, err := second.ExecContext(ctx, "SET LOCAL lock_timeout='100ms'"); err != nil {
		_ = second.Rollback()
		_ = first.Rollback()
		t.Fatal(err)
	}
	if _, err := second.ExecContext(ctx, claim, another[:11]...); !state(err, "55P03") {
		_ = second.Rollback()
		_ = first.Rollback()
		t.Fatalf("competing in-flight claim was not denied: %v", err)
	}
	if err := second.Rollback(); err != nil {
		_ = first.Rollback()
		t.Fatal(err)
	}
	if err := first.Rollback(); err != nil {
		t.Fatal(err)
	}
	retry, err := admin.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := retry.ExecContext(ctx, claim, args...); err != nil {
		_ = retry.Rollback()
		t.Fatalf("exact retry after claim rollback: %v", err)
	}
	if err := retry.Rollback(); err != nil {
		t.Fatal(err)
	}
	deny(admin, "23514", "UPDATE public.compute_facility_reservation_permit_claims SET claimed_at=clock_timestamp() WHERE false")
	deny(admin, "23514", "DELETE FROM public.compute_facility_reservation_permit_claims WHERE false")
	// With the observations foreign key installed, PostgreSQL rejects the
	// same statement before invoking the claim's immutability trigger.
	deny(admin, "0A000", "TRUNCATE public.compute_facility_reservation_permit_claims")
	if err := admin.QueryRowContext(ctx, "SELECT count(*) FROM public.compute_facility_reservation_permit_claims").Scan(&count); err != nil || count != 0 {
		t.Fatalf("claim survived rollback=%d err=%v", count, err)
	}
	if err := admin.QueryRowContext(ctx, "SELECT count(*) FROM public.compute_facility_capacity_reservations WHERE allocation_id=$1", args[2]).Scan(&count); err != nil || count != 0 {
		t.Fatalf("claim-only transaction actuated rows=%d err=%v", count, err)
	}
	t.Log("facility_reservation_permit_claim=PASS postgres=real exact_binding=required expiry=denied revoked=denied revocation_lock=observed concurrent_claims=one_inflight second=denied rollback=verified exact_retry=verified runtime_execute=denied ledger_rows=0 production=false")
}
