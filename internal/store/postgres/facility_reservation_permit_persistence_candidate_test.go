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

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/pgtest"
)

// Exercise the verified Go reservation path using two independent restricted
// identities and a fresh disposable ledger. No donor receipt or administrator
// INSERT is used; the only durable holds come from the consumer transaction.
func checkFacilityPermitPersistenceCandidate(t *testing.T, ctx context.Context, admin, writer *sql.DB, facilityID string, requests []facilityReserveRequest, verified []observation.VerifiedFacilityAssessment, mapping *facility.CanonicalMapping) {
	t.Helper()
	for _, ddl := range []string{"facility_reservation_permit", "facility_reservation_permit_claim", "facility_reservation_permit_commit"} {
		raw, err := os.ReadFile("../../../migrations/candidates/" + ddl + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if err := pgtest.ExecCatalog(ctx, admin, string(raw)); err != nil {
			t.Fatalf("apply %s: %v", ddl, err)
		}
	}
	verifier := testFacilityRestrictedLogin(t, ctx, admin, "ccp_facility_verifier_candidate", "facility_verifier_")
	consumer := testFacilityPermitConsumer(t, ctx, admin)
	r, err := NewRepository(consumer)
	if err != nil {
		t.Fatal(err)
	}
	databaseState := func(err error, code string) bool {
		var state interface{ SQLState() string }
		return errors.As(err, &state) && state.SQLState() == code
	}
	issued := make([][]any, len(requests))
	for i, p := range requests {
		v := verified[i]
		binding := v.Allocation()
		requestDigest, err := signedFacilityRequestDigest(&facilitySignedReservation{evidence: v, mapping: mapping})
		if err != nil {
			t.Fatal(err)
		}
		demandDigest, err := facilityReservationDemandSetDigest(p)
		if err != nil {
			t.Fatal(err)
		}
		signers, err := json.Marshal(v.SignerAttributions())
		if err != nil {
			t.Fatal(err)
		}
		issued[i] = []any{testDigest([]byte("durable-permit-" + p.AllocationID)), facilityID,
			p.AllocationID, p.WorkloadID, p.TenantID, p.ProviderID, p.Generation, binding.CreateOperationID,
			requestDigest, mapping.Digest(), demandDigest, int64(60), binding.Scope.ProjectID, binding.Scope.PoolID,
			binding.WorkloadVersion, binding.AllocationVersion, binding.WorkloadRequestDigest, binding.CreateRequestDigest, string(signers)}
		if _, err := verifier.ExecContext(ctx, facilityPermitFixtureInsertSQL, issued[i]...); err != nil {
			t.Fatalf("verifier issue: %v", err)
		}
	}
	for _, db := range []*sql.DB{writer, verifier} {
		if _, err := db.ExecContext(ctx, facilityPermitReplaySQL, issued[0][:11]...); !databaseState(err, "42501") {
			t.Fatalf("non-consumer replay function access: %v", err)
		}
	}
	// The old signed writer method cannot bypass the new claim fence, even
	// when invoked using the consumer's own restricted database connection.
	if created, err := r.reserveSignedFacilityCandidate(ctx, requests[0], verified[0], mapping); created || !databaseState(err, "55000") || !strings.Contains(err.Error(), "same-transaction permit claim") {
		t.Fatalf("old signed path bypassed permit: created=%v err=%v", created, err)
	}
	tx, err := consumer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, facilityPermitClaimSQL, issued[0][:11]...); err != nil {
		t.Fatal(err)
	}
	var inFlight bool
	if err := tx.QueryRowContext(ctx, facilityPermitReplaySQL, issued[0][:11]...).Scan(&inFlight); err != nil || inFlight {
		t.Fatalf("in-flight claim reported durable=%v err=%v", inFlight, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if created, err := r.reserveSignedFacilityWithPermitCandidate(ctx, requests[0], verified[0], mapping, testDigest([]byte("missing-permit"))); created || !databaseState(err, "55000") {
		t.Fatalf("unissued permit: created=%v err=%v", created, err)
	}

	type result struct {
		index   int
		created bool
		err     error
	}
	start := make(chan struct{})
	results := make(chan result, len(requests))
	for i, p := range requests {
		go func(i int, p facilityReserveRequest) {
			<-start
			created, err := r.reserveSignedFacilityWithPermitCandidate(ctx, p, verified[i], mapping, issued[i][0].(string))
			results <- result{index: i, created: created, err: err}
		}(i, p)
	}
	close(start)
	winner, loser := -1, -1
	for range requests {
		got := <-results
		switch {
		case got.created && got.err == nil && winner < 0:
			winner = got.index
		case !got.created && errors.Is(got.err, errFacilityCapacity) && loser < 0:
			loser = got.index
		default:
			t.Fatalf("unexpected permit reservation: %+v", got)
		}
	}
	if winner < 0 || loser < 0 || winner == loser {
		t.Fatalf("permit competition winner=%d loser=%d", winner, loser)
	}
	assertDurable := func() {
		t.Helper()
		var claims, exactClaims, holds, exactHolds, loserHolds int
		if err := admin.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM public.compute_facility_reservation_permit_claims),
			(SELECT count(*) FROM public.compute_facility_reservation_permit_claims WHERE permit_id=$1 AND allocation_id=$2),
			(SELECT count(*) FROM public.compute_facility_capacity_reservations WHERE allocation_id=$2),
			(SELECT count(*) FROM public.compute_facility_capacity_reservations WHERE allocation_id=$2
			 AND signed_request_digest=$3 AND signed_approval_receipt->'signers'=$4::jsonb AND state='RESERVED' AND watts=8000),
			(SELECT count(*) FROM public.compute_facility_capacity_reservations WHERE allocation_id=$5)`,
			issued[winner][0], requests[winner].AllocationID, issued[winner][8], issued[winner][18], requests[loser].AllocationID).
			Scan(&claims, &exactClaims, &holds, &exactHolds, &loserHolds); err != nil ||
			claims != 1 || exactClaims != 1 || holds != len(requests[winner].Demands) || exactHolds != holds || loserHolds != 0 {
			t.Fatalf("durable claims=%d exact=%d holds=%d exact=%d loser=%d err=%v", claims, exactClaims, holds, exactHolds, loserHolds, err)
		}
		for _, domain := range []string{facilityID + "-feed", facilityID + "-cdu"} {
			var held int64
			if err := admin.QueryRowContext(ctx, `SELECT COALESCE(sum(watts),0)::bigint FROM public.compute_facility_capacity_accounting
				WHERE domain_id=$1 AND accounting_state<>'RELEASED'`, domain).Scan(&held); err != nil || held != 8000 {
				t.Fatalf("durable %s held=%d err=%v", domain, held, err)
			}
		}
	}
	assertDurable()

	// Force a new connection for historical replay; the prior transaction and
	// its session-local locks are gone. Another issued ID is not an exact retry.
	consumer.SetMaxIdleConns(0)
	winningID := issued[winner][0].(string)
	replay := func(id string, want error) {
		t.Helper()
		created, err := r.reserveSignedFacilityWithPermitCandidate(ctx, requests[winner], verified[winner], mapping, id)
		if created || !errors.Is(err, want) {
			t.Fatalf("permit replay created=%v err=%v want=%v", created, err, want)
		}
	}
	replay(winningID, nil)
	another := slices.Clone(issued[winner])
	another[0] = testDigest([]byte("alternate-" + winningID))
	if _, err := verifier.ExecContext(ctx, facilityPermitFixtureInsertSQL, another...); err != nil {
		t.Fatal(err)
	}
	replay(another[0].(string), ErrIdempotencyConflict)
	if _, err := consumer.ExecContext(ctx, facilityPermitClaimSQL, issued[winner][:11]...); !databaseState(err, "55000") || !strings.Contains(err.Error(), "already reserved") {
		t.Fatalf("spent claim not rejected: %v", err)
	}

	// Revocation blocks new holds but cannot erase an exact historical receipt.
	for _, q := range []string{
		"UPDATE public.compute_facility_signer_keys SET revoked_at=clock_timestamp() WHERE facility_id=$1 AND role='power-budget'",
		"UPDATE public.compute_facility_mapping_approvals SET revoked_at=clock_timestamp() WHERE facility_id=$1",
	} {
		if _, err := admin.ExecContext(ctx, q, facilityID); err != nil {
			t.Fatal(err)
		}
	}
	replay(winningID, nil)
	if created, err := r.reserveSignedFacilityWithPermitCandidate(ctx, requests[loser], verified[loser], mapping, issued[loser][0].(string)); created || !errors.Is(err, errFacilityFence) {
		t.Fatalf("revoked new hold created=%v err=%v", created, err)
	}
	assertDurable()
	t.Log("facility_reservation_permit_persistence=PASS postgres=real verifier=restricted consumer=restricted tenants=2 winners=1 claims=1 power_held=8000 cooling_held=8000 exact_replay=no_write alternate_permit=denied duplicate_claim=denied inflight_replay=denied legacy_bypass=denied revoked_replay=no_write revoked_new=denied production=false")
}
