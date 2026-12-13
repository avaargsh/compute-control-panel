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
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/pgtest"
)

const facilityPermitRecordObservationSQL = `SELECT public.compute_facility_record_permit_observation($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`
const facilityPermitReadObservationSQL = `SELECT public.compute_facility_read_permit_observation($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`

// Exercise the verified Go reservation path using two independent restricted
// identities and a fresh disposable ledger. No donor receipt or administrator
// INSERT is used by the positive path. The separately opted-in negative
// control uses a donor only after proving the normal restricted winner.
func checkFacilityPermitPersistenceCandidate(t *testing.T, ctx context.Context, admin, writer *sql.DB, facilityID string, requests []facilityReserveRequest, verified []observation.VerifiedFacilityAssessment, mapping *facility.CanonicalMapping, earlyExpiryControl bool) {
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
		for _, query := range []string{facilityPermitReplaySQL, facilityPermitCommittedCheckSQL} {
			if _, err := db.ExecContext(ctx, query, issued[0][:11]...); !databaseState(err, "42501") {
				t.Fatalf("non-consumer permit function access: %v", err)
			}
		}
		if _, err := db.ExecContext(ctx, "SELECT public.compute_facility_validate_reservation_permit($1)", requests[0].AllocationID); !databaseState(err, "42501") {
			t.Fatalf("non-consumer private validator access: %v", err)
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

	// Recovery is lookup-only, even when there is a valid permit and enough
	// capacity to create a new reservation.
	for i, p := range requests {
		found, err := r.recoverSignedFacilityReservationPermitCandidate(ctx, p, verified[i], mapping, issued[i][0].(string))
		if err != nil || found {
			t.Fatalf("missing historical hold: found=%v err=%v", found, err)
		}
	}
	var beforeClaims, beforeHolds int
	if err := admin.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM public.compute_facility_reservation_permit_claims),
		(SELECT count(*) FROM public.compute_facility_capacity_reservations)`).Scan(&beforeClaims, &beforeHolds); err != nil ||
		beforeClaims != 0 || beforeHolds != 0 {
		t.Fatalf("recovery wrote claims=%d holds=%d err=%v", beforeClaims, beforeHolds, err)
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
	if earlyExpiryControl {
		checkFacilityPermitEarlyExpiryNegativeControl(t, ctx, admin, verifier, consumer, r,
			requests[winner], requests[loser], issued[loser], verified[loser], mapping)
		return
	}

	// Force a new connection for historical replay; the prior transaction and
	// its session-local locks are gone. Another issued ID is not an exact retry.
	consumer.SetMaxIdleConns(0)
	// Reconstruct the repository rather than relying on its original instance.
	// This exercises a fresh repository/connection, not a process restart.
	r, err = NewRepository(consumer)
	if err != nil {
		t.Fatal(err)
	}
	winningID := issued[winner][0].(string)
	checkCurrent := func(id string, want bool, code, message string) {
		t.Helper()
		current, err := r.checkCommittedSignedFacilityReservationPermitCandidate(ctx, requests[winner], verified[winner], mapping, id)
		if current != want || (code == "" && err != nil) ||
			(code != "" && (!databaseState(err, code) || !strings.Contains(err.Error(), message))) {
			t.Fatalf("committed observation current=%v want=%v err=%v", current, want, err)
		}
	}
	checkCurrent(winningID, true, "", "")
	observed := checkFacilityPermitDurableObservation(t, ctx, admin, writer, verifier, consumer, issued[winner][:11])
	wrongProject, wrongOwner, wrongPool := requests[winner], requests[winner], requests[winner]
	wrongProject.ProjectID += "-wrong"
	wrongOwner.ResourceID += "-wrong"
	wrongPool.PoolID += "-wrong"
	for _, wrong := range []facilityReserveRequest{wrongProject, wrongOwner, wrongPool} {
		if current, err := r.checkCommittedSignedFacilityReservationPermitCandidate(ctx, wrong, verified[winner], mapping, winningID); current || !errors.Is(err, errFacilityFence) {
			t.Fatalf("wrong caller scope current=%v err=%v", current, err)
		}
	}
	if _, err := consumer.ExecContext(ctx, "SELECT public.compute_facility_validate_reservation_permit($1)", requests[winner].AllocationID); !databaseState(err, "42501") {
		t.Fatalf("consumer private validator access: %v", err)
	}
	// The observation is deliberately unavailable from a stale snapshot.
	stale, err := consumer.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer stale.Rollback()
	if _, err := stale.ExecContext(ctx, facilityPermitCommittedCheckSQL, issued[winner][:11]...); !databaseState(err, "55000") || !strings.Contains(err.Error(), "read committed") {
		t.Fatalf("repeatable-read committed observation: %v", err)
	}
	if err := stale.Rollback(); err != nil {
		t.Fatal(err)
	}
	// Authority changes in a different transaction invalidate the current
	// check, even while the permit's original time window remains open.
	if _, err := admin.ExecContext(ctx, "UPDATE public.compute_operations SET version=version+1 WHERE compute_operation_id=$1", issued[winner][7]); err != nil {
		t.Fatal(err)
	}
	checkCurrent(winningID, false, "55000", "CREATE not current")
	if _, err := admin.ExecContext(ctx, "UPDATE public.compute_operations SET version=1 WHERE compute_operation_id=$1", issued[winner][7]); err != nil {
		t.Fatal(err)
	}
	checkCurrent(winningID, true, "", "")
	replay := func(id string, want error) {
		t.Helper()
		created, err := r.reserveSignedFacilityWithPermitCandidate(ctx, requests[winner], verified[winner], mapping, id)
		if created || !errors.Is(err, want) {
			t.Fatalf("permit replay created=%v err=%v want=%v", created, err, want)
		}
	}
	replay(winningID, nil)
	recovered, err := r.recoverSignedFacilityReservationPermitCandidate(ctx, requests[winner], verified[winner], mapping, winningID)
	if err != nil || !recovered {
		t.Fatalf("durable hold recovery found=%v err=%v", recovered, err)
	}
	another := slices.Clone(issued[winner])
	another[0] = testDigest([]byte("alternate-" + winningID))
	if _, err := verifier.ExecContext(ctx, facilityPermitFixtureInsertSQL, another...); err != nil {
		t.Fatal(err)
	}
	replay(another[0].(string), ErrIdempotencyConflict)
	if found, err := r.recoverSignedFacilityReservationPermitCandidate(ctx, requests[winner], verified[winner], mapping, another[0].(string)); found || !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("alternate permit recovery found=%v err=%v", found, err)
	}
	checkCurrent(another[0].(string), false, "", "")
	var alternateObservation sql.NullTime
	if err := verifier.QueryRowContext(ctx, facilityPermitReadObservationSQL, another[:11]...).Scan(&alternateObservation); err != nil || alternateObservation.Valid {
		t.Fatalf("alternate historical observation=%v err=%v", alternateObservation, err)
	}
	var alternateRecorded bool
	if err := verifier.QueryRowContext(ctx, facilityPermitRecordObservationSQL, another[:11]...).Scan(&alternateRecorded); err != nil || alternateRecorded {
		t.Fatalf("alternate observation recorded=%v err=%v", alternateRecorded, err)
	}
	if _, err := consumer.ExecContext(ctx, facilityPermitClaimSQL, issued[winner][:11]...); !databaseState(err, "55000") || !strings.Contains(err.Error(), "already reserved") {
		t.Fatalf("spent claim not rejected: %v", err)
	}

	// Revocation blocks new holds but cannot erase an exact historical receipt.
	if _, err := admin.ExecContext(ctx, "UPDATE public.compute_facility_mapping_approvals SET revoked_at=clock_timestamp() WHERE facility_id=$1", facilityID); err != nil {
		t.Fatal(err)
	}
	checkCurrent(winningID, false, "55000", "expired at commit fence")
	if _, err := admin.ExecContext(ctx, "UPDATE public.compute_facility_signer_keys SET revoked_at=clock_timestamp() WHERE facility_id=$1 AND role='power-budget'", facilityID); err != nil {
		t.Fatal(err)
	}
	replay(winningID, nil)
	if found, err := r.recoverSignedFacilityReservationPermitCandidate(ctx, requests[winner], verified[winner], mapping, winningID); err != nil || !found {
		t.Fatalf("revoked historical recovery found=%v err=%v", found, err)
	}
	checkCurrent(winningID, false, "55000", "signer not current")
	var historical sql.NullTime
	if err := verifier.QueryRowContext(ctx, facilityPermitReadObservationSQL, issued[winner][:11]...).Scan(&historical); err != nil || !historical.Valid || !historical.Time.Equal(observed) {
		t.Fatalf("revoked historical observation=%v err=%v", historical, err)
	}
	if _, err := verifier.ExecContext(ctx, facilityPermitRecordObservationSQL, issued[winner][:11]...); !databaseState(err, "55000") {
		t.Fatalf("revoked observation append not rejected: %v", err)
	}
	if created, err := r.reserveSignedFacilityWithPermitCandidate(ctx, requests[loser], verified[loser], mapping, issued[loser][0].(string)); created || !errors.Is(err, errFacilityFence) {
		t.Fatalf("revoked new hold created=%v err=%v", created, err)
	}
	// A spent, revoked permit remains a charged hold until an authorized
	// lifecycle transition exists. Raw terminal-shaped writes are not proof.
	t.Run("terminal-shaped writes cannot bypass durable permit", func(t *testing.T) {
		allocationID := requests[winner].AllocationID
		const snapshotSQL = `SELECT COALESCE(jsonb_agg(to_jsonb(r) ORDER BY domain_id,kind),'[]'::jsonb)::text
			FROM public.compute_facility_capacity_reservations r WHERE allocation_id=$1`
		var before, after string
		if err := admin.QueryRowContext(ctx, snapshotSQL, allocationID).Scan(&before); err != nil {
			t.Fatal(err)
		}
		const releaseSQL = `UPDATE public.compute_facility_capacity_reservations
			SET state='RELEASED',released_at=clock_timestamp(),release_event_id=$2,release_evidence_digest=$3
			WHERE allocation_id=$1`
		for _, tc := range []struct {
			name, code, message string
			db                  *sql.DB
		}{
			{"restricted consumer", "42501", "", consumer},
			{"administrative candidate", "23514", "facility permit receipt is immutable", admin},
		} {
			if _, err := tc.db.ExecContext(ctx, releaseSQL, allocationID,
				"sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)); !databaseState(err, tc.code) ||
				(tc.message != "" && !strings.Contains(err.Error(), tc.message)) {
				t.Fatalf("%s terminal-shaped write: expected %s, got %v", tc.name, tc.code, err)
			}
		}
		if err := admin.QueryRowContext(ctx, snapshotSQL, allocationID).Scan(&after); err != nil || before != after {
			t.Fatalf("signed reservation receipt changed: %v", err)
		}
		t.Log("facility_permit_terminal_write_negative_control=PASS postgres=real consumer=denied admin_row_fence=denied receipt=unchanged production=false")
	})
	assertDurable()
	t.Log("facility_historical_hold_recovery=PASS postgres=real missing=no_write exact=found alternate=denied revoked=historical dispatch=false production=false")
	t.Log("facility_reservation_permit_observation=PASS postgres=real verifier=restricted timely=recorded immutable=true own_uncommitted=denied reconnect=verified duplicate=no_write alternate=denied revoked_replay=historical revoked_append=denied consumer=denied writer=denied raw_verifier=denied dispatch=false production=false")
	t.Log("facility_reservation_permit_committed_check=PASS postgres=real login=restricted fresh=validated wrong_caller_scope=denied alternate=denied authority_drift=denied exact_restore=validated approval_revoked=denied signer_revoked=denied historical_replay=no_write private_validator=denied non_consumer=denied repeatable_read=denied dispatch=false production=false")
	t.Log("facility_reservation_permit_persistence=PASS postgres=real verifier=restricted consumer=restricted tenants=2 winners=1 claims=1 power_held=8000 cooling_held=8000 exact_replay=no_write alternate_permit=denied duplicate_claim=denied inflight_replay=denied legacy_bypass=denied revoked_replay=no_write revoked_new=denied production=false")
}

// Record a factual observation of a separate committed claim, not permission
// to dispatch or an assertion that the observation's own COMMIT was timely.
func checkFacilityPermitDurableObservation(t *testing.T, ctx context.Context, admin, writer, verifier, consumer *sql.DB, args []any) time.Time {
	t.Helper()
	databaseState := func(err error, code string) bool {
		var state interface{ SQLState() string }
		return errors.As(err, &state) && state.SQLState() == code
	}
	for _, db := range []*sql.DB{writer, consumer} {
		for _, query := range []string{facilityPermitRecordObservationSQL, facilityPermitReadObservationSQL} {
			if _, err := db.ExecContext(ctx, query, args...); !databaseState(err, "42501") {
				t.Fatalf("non-verifier observation function access: %v", err)
			}
		}
	}
	for _, query := range []string{
		"SELECT * FROM public.compute_facility_reservation_permit_observations",
		"INSERT INTO public.compute_facility_reservation_permit_observations(permit_id,observed_at) VALUES($1,clock_timestamp())",
		"UPDATE public.compute_facility_reservation_permit_observations SET observed_at=clock_timestamp() WHERE permit_id=$1",
		"DELETE FROM public.compute_facility_reservation_permit_observations WHERE permit_id=$1",
	} {
		var params []any
		if strings.Contains(query, "$1") {
			params = args[:1]
		}
		if _, err := verifier.ExecContext(ctx, query, params...); !databaseState(err, "42501") {
			t.Fatalf("verifier raw observation access: %v", err)
		}
	}
	tx, err := verifier.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var recorded bool
	if err := tx.QueryRowContext(ctx, facilityPermitRecordObservationSQL, args...).Scan(&recorded); err != nil || !recorded {
		t.Fatalf("timely observation recorded=%v err=%v", recorded, err)
	}
	var visible sql.NullTime
	if err := tx.QueryRowContext(ctx, facilityPermitReadObservationSQL, args...).Scan(&visible); err != nil || visible.Valid {
		t.Fatalf("uncommitted observation reported durable=%v err=%v", visible, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	verifier.SetMaxIdleConns(0)
	if err := verifier.QueryRowContext(ctx, facilityPermitReadObservationSQL, args...).Scan(&visible); err != nil || !visible.Valid {
		t.Fatalf("durable observation=%v err=%v", visible, err)
	}
	var verifierLogin string
	if err := verifier.QueryRowContext(ctx, "SELECT session_user").Scan(&verifierLogin); err != nil {
		t.Fatal(err)
	}
	var exact bool
	if err := admin.QueryRowContext(ctx, `SELECT o.observed_at=$2 AND o.observed_at>=c.claimed_at
		AND o.observed_at<p.valid_until AND o.observed_xid<>c.claiming_xid AND o.observed_by=$3::name
		FROM public.compute_facility_reservation_permit_observations o
		JOIN public.compute_facility_reservation_permit_claims c USING(permit_id)
		JOIN public.compute_facility_reservation_permits p USING(permit_id)
		WHERE o.permit_id=$1`, args[0], visible.Time, verifierLogin).Scan(&exact); err != nil || !exact {
		t.Fatalf("durable observation attribution=%v err=%v", exact, err)
	}
	if err := verifier.QueryRowContext(ctx, facilityPermitRecordObservationSQL, args...).Scan(&recorded); err != nil || recorded {
		t.Fatalf("duplicate observation recorded=%v err=%v", recorded, err)
	}
	var replay sql.NullTime
	if err := verifier.QueryRowContext(ctx, facilityPermitReadObservationSQL, args...).Scan(&replay); err != nil || !replay.Valid || !replay.Time.Equal(visible.Time) {
		t.Fatalf("immutable observation replay=%v err=%v", replay, err)
	}
	for _, query := range []string{
		"UPDATE public.compute_facility_reservation_permit_observations SET observed_at=clock_timestamp() WHERE permit_id=$1",
		"DELETE FROM public.compute_facility_reservation_permit_observations WHERE permit_id=$1",
		"TRUNCATE public.compute_facility_reservation_permit_observations",
	} {
		var params []any
		if strings.Contains(query, "$1") {
			params = args[:1]
		}
		if _, err := admin.ExecContext(ctx, query, params...); !databaseState(err, "23514") {
			t.Fatalf("observation mutation not rejected: %v", err)
		}
	}
	return visible.Time
}

// Deliberately reproduce the time-of-check/time-of-commit gap under the real
// restricted SQL identity. The caller is a separately opted-in test in a
// dedicated database; no other acceptance case reuses this late hold.
func checkFacilityPermitEarlyExpiryNegativeControl(t *testing.T, ctx context.Context, admin, verifier, consumer *sql.DB, r *Repository, winner, loser facilityReserveRequest, issued []any, verified observation.VerifiedFacilityAssessment, mapping *facility.CanonicalMapping) {
	t.Helper()
	demands, err := canonicalFacilityDemands(loser)
	if err != nil {
		t.Fatal(err)
	}

	// Make both complete holds fit so the experiment isolates expiry, not
	// the earlier 12 kW negative control. This database is destroyed by CI.
	headroom, err := admin.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer headroom.Rollback()
	for _, d := range demands {
		result, err := headroom.ExecContext(ctx, `UPDATE public.compute_facility_capacity_domains
			SET rated_watts=20000,qualified_watts=20000,operational_watts=20000
			WHERE domain_id=$1 AND kind=$2 AND rated_watts=12000 AND qualified_watts=12000 AND operational_watts=12000`,
			d.Domain.ID, d.Domain.Kind)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			t.Fatalf("isolated headroom changed rows=%d err=%v", n, err)
		}
	}
	if err := headroom.Commit(); err != nil {
		t.Fatal(err)
	}
	short := slices.Clone(issued)
	short[0] = testDigest([]byte("early-expiry-negative-" + loser.AllocationID))
	short[11] = int64(5)
	if _, err := verifier.ExecContext(ctx, facilityPermitFixtureInsertSQL, short...); err != nil {
		t.Fatal(err)
	}
	var deadline time.Time
	if err := admin.QueryRowContext(ctx, "SELECT valid_until FROM public.compute_facility_reservation_permits WHERE permit_id=$1",
		short[0]).Scan(&deadline); err != nil {
		t.Fatal(err)
	}
	tx, err := consumer.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, facilityPermitClaimSQL, short[:11]...); err != nil {
		t.Fatalf("negative control pre-expiry claim: %v", err)
	}
	for _, d := range demands {
		result, err := tx.ExecContext(ctx, facilityPermitDonorRowsSQL, loser.AllocationID, loser.WorkloadID,
			loser.TenantID, loser.ProviderID, loser.Generation, short[7], d.Domain.ID, d.Domain.Kind,
			d.Watts, short[8], winner.AllocationID, short[18], false)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			t.Fatalf("negative control inserted rows=%d err=%v", n, err)
		}
	}
	if _, err := tx.ExecContext(ctx, "SET CONSTRAINTS ALL IMMEDIATE"); err != nil {
		t.Fatalf("complete pre-expiry early fence: %v", err)
	}
	var live bool
	if err := tx.QueryRowContext(ctx, facilityPermitCommittedCheckSQL, short[:11]...).Scan(&live); err != nil || live {
		t.Fatalf("complete in-flight claim self-certified: current=%v err=%v", live, err)
	}
	var recorded bool
	if err := verifier.QueryRowContext(ctx, facilityPermitRecordObservationSQL, short[:11]...).Scan(&recorded); err != nil || recorded {
		t.Fatalf("verifier recorded an uncommitted claim: recorded=%v err=%v", recorded, err)
	}
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp() < $1::timestamptz", deadline).Scan(&live); err != nil || !live {
		t.Fatalf("early fence did not finish within validity: live=%v err=%v", live, err)
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_sleep(
		GREATEST(0,EXTRACT(EPOCH FROM ($1::timestamptz-clock_timestamp())))::double precision+0.05)`, deadline); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp() >= $1::timestamptz", deadline).Scan(&live); err != nil || !live {
		t.Fatalf("negative control deadline did not elapse: expired=%v err=%v", live, err)
	}
	// A successful commit is a reproduced defect, never a safety PASS.
	// When a true transaction boundary fixes it, replace this negative
	// control with a positive fail-closed gate.
	if err := tx.Commit(); err != nil {
		t.Fatalf("early-fence negative control no longer reproduces; re-evaluate the boundary: %v", err)
	}

	var claims, holds, retained, pending int
	if err := admin.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM public.compute_facility_reservation_permit_claims WHERE allocation_id=$1 AND permit_id=$2),
		(SELECT count(*) FROM public.compute_facility_capacity_reservations WHERE allocation_id=$1 AND state='RESERVED'),
		(SELECT count(*) FROM public.compute_facility_capacity_accounting WHERE allocation_id=$1 AND accounting_state='RESERVED'),
		(SELECT count(*) FROM public.compute_operations WHERE compute_operation_id=$3 AND status='PENDING')`,
		loser.AllocationID, short[0], short[7]).Scan(&claims, &holds, &retained, &pending); err != nil ||
		claims != 1 || holds != len(demands) || retained != holds || pending != 1 {
		t.Fatalf("late hold claims=%d rows=%d retained=%d pending=%d err=%v", claims, holds, retained, pending, err)
	}
	// The new check cannot observe a timely durable claim: the late hold
	// remains charged, while exact historical replay is still non-actuating.
	var historical bool
	if err := consumer.QueryRowContext(ctx, facilityPermitReplaySQL, short[:11]...).Scan(&historical); err != nil || !historical {
		t.Fatalf("late historical replay=%v err=%v", historical, err)
	}
	var current bool
	if err := consumer.QueryRowContext(ctx, facilityPermitCommittedCheckSQL, short[:11]...).Scan(&current); current || err == nil || !strings.Contains(err.Error(), "expired at commit fence") {
		t.Fatalf("late hold passed committed check: current=%v err=%v", current, err)
	}
	var historicalObservation sql.NullTime
	if err := verifier.QueryRowContext(ctx, facilityPermitReadObservationSQL, short[:11]...).Scan(&historicalObservation); err != nil || historicalObservation.Valid {
		t.Fatalf("late hold has historical observation=%v err=%v", historicalObservation, err)
	}
	if err := verifier.QueryRowContext(ctx, facilityPermitRecordObservationSQL, short[:11]...).Scan(&recorded); recorded || err == nil || !strings.Contains(err.Error(), "expired at commit fence") {
		t.Fatalf("late hold produced observation: recorded=%v err=%v", recorded, err)
	}
	t.Log("facility_reservation_permit_observation_late_hold=PASS postgres=real verifier=restricted inflight=denied late_append=denied late_history=absent hold_retained=true dispatch=false production=false")
	t.Log("facility_reservation_permit_late_hold_containment=PASS postgres=real login=restricted complete_inflight=denied expired_durable=denied historical_replay=no_write hold_retained=true signed_promotion=unimplemented dispatch=false production=false")

	// The legacy promotion path cannot turn this signed hold into COMMITTED.
	// This does not prove the not-yet-wired production dispatch boundary.
	if changed, err := r.commitFacilityCandidate(ctx, loser); changed || !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("late hold legacy promotion: changed=%v err=%v", changed, err)
	}
	// Reconstruct the repository and confirm the existing historical hold
	// without restoring current authority or creating another reservation.
	consumer.SetMaxIdleConns(0)
	recoveredRepo, err := NewRepository(consumer)
	if err != nil {
		t.Fatal(err)
	}
	found, err := recoveredRepo.recoverSignedFacilityReservationPermitCandidate(ctx, loser, verified, mapping, short[0].(string))
	if err != nil || !found {
		t.Fatalf("retained historical recovery found=%v err=%v", found, err)
	}
	current, err = recoveredRepo.checkCommittedSignedFacilityReservationPermitCandidate(ctx, loser, verified, mapping, short[0].(string))
	if current || err == nil || !strings.Contains(err.Error(), "expired at commit fence") {
		t.Fatalf("historical recovery restored authority: current=%v err=%v", current, err)
	}
	// Re-read the accounting projection after the rejected promotion and
	// historical replay. A retained hold must still consume its full share
	// of every shared and private domain; existence of rows alone is not enough.
	winnerDemands, err := canonicalFacilityDemands(winner)
	if err != nil {
		t.Fatal(err)
	}
	expected := make(map[facility.Domain]int64, len(winnerDemands)+len(demands))
	for _, d := range winnerDemands {
		expected[d.Domain] += d.Watts
	}
	for _, d := range demands {
		expected[d.Domain] += d.Watts
	}
	audit, err := admin.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer audit.Rollback()
	shared := make(map[facility.ConstraintKind]bool)
	for _, d := range demands {
		locked, err := lockFacilityDomain(ctx, audit, d)
		if err != nil {
			t.Fatal(err)
		}
		if err := readFacilityDomainCharges(ctx, audit, d, &locked.snapshot); err != nil {
			t.Fatal(err)
		}
		want := expected[d.Domain]
		budget, err := facility.EvaluateBudget(locked.snapshot)
		if err != nil || locked.snapshot.OperationalWatts != 20000 ||
			locked.snapshot.ReservedWatts != want || locked.snapshot.CommittedWatts != 0 ||
			budget.AvailableWatts != 20000-want || budget.DeficitWatts != 0 {
			t.Fatalf("retained hold accounting domain=%+v reserved=%d committed=%d budget=%+v want=%d err=%v",
				d.Domain, locked.snapshot.ReservedWatts, locked.snapshot.CommittedWatts, budget, want, err)
		}
		if want == 16000 {
			shared[d.Domain.Kind] = true
		}
	}
	if !shared[facility.Power] || !shared[facility.Cooling] {
		t.Fatal("expected shared power and cooling domains in retained hold fixture")
	}
	if err := audit.Rollback(); err != nil {
		t.Fatal(err)
	}
	t.Log("facility_retained_hold_recovery=PASS postgres=real repository=reconstructed historical=found current=denied dispatch=false production=false")
	t.Log("facility_retained_hold_accounting=PASS postgres=real shared_held=16000 shared_available=4000 production=false")
	t.Log("facility_reservation_permit_early_expiry_negative_control=REPRODUCED postgres=real login=restricted early_constraints=accepted commit_after_expiry=accepted hold_retained=true legacy_promotion=denied safe=false production=false")
}
