package postgres

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/pgtest"
)

// This fresh disposable database is distinct from the rollback-only and
// legacy-ledger controls. The private consumer deliberately uses the fixture
// administrator; runtime writer and verifier identities remain unable to
// consume a permit. Unlike the structural commit-fence fixture, the rows
// here are constructed from real signed evidence via the Go reservation path.
func checkFacilityReservationPermitE2ECandidate(t *testing.T, ctx context.Context, admin *sql.DB, writer *Repository, facilityID string, requests []facilityReserveRequest, verified []observation.VerifiedFacilityAssessment, mapping *facility.CanonicalMapping, evidence [2]facilityPermitEvidenceCandidate) {
	t.Helper()
	readDDL := func(name string) string {
		t.Helper()
		raw, err := os.ReadFile("../../../migrations/candidates/" + name + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	if err := pgtest.ExecCatalog(ctx, admin, readDDL("facility_reservation_permit")); err != nil {
		t.Fatal(err)
	}
	verifier := testFacilityRestrictedLogin(t, ctx, admin, "ccp_facility_verifier_candidate", "facility_verifier_")
	if err := pgtest.ExecCatalog(ctx, admin, readDDL("facility_reservation_verifier")); err != nil {
		t.Fatal(err)
	}
	tx, err := admin.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, name := range []string{"facility_reservation_permit_claim", "facility_reservation_permit_commit", "facility_reservation_permit_plan"} {
		if _, err := tx.ExecContext(ctx, readDDL(name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	private, err := NewRepository(admin)
	if err != nil {
		t.Fatal(err)
	}
	signedTelemetry := os.Getenv("CCP_FACILITY_PERMIT_SIGNED_TELEMETRY_TEST") == "1"
	if signedTelemetry {
		if os.Getenv("CCP_FACILITY_PERMIT_RUNTIME_TEST") != "1" {
			t.Fatal("signed telemetry rehearsal requires restricted consumer")
		}
		prepareFacilitySignedConsumerTelemetryCandidate(t, ctx, admin, private, requests)
	}
	permits := make([]facilityIssuedPermitCandidate, len(requests))
	for i, p := range requests {
		permits[i], err = issueFacilityReservationPermitCandidate(ctx, verifier, p, mapping, evidence[i])
		if err != nil || !validSHA256Digest(permits[i].id) {
			t.Fatalf("issue tenant %d: %+v %v", i, permits[i], err)
		}
	}
	if os.Getenv("CCP_FACILITY_PERMIT_RUNTIME_TEST") == "1" {
		checkFacilityReservationConsumerCandidate(t, ctx, admin, writer.db, verifier, facilityID, requests, verified, mapping, permits, readDDL("facility_reservation_consumer"), signedTelemetry, evidence[0])
		return
	}
	denyState := func(created bool, err error, code string) {
		t.Helper()
		var state interface{ SQLState() string }
		if created || !errors.As(err, &state) || state.SQLState() != code {
			t.Fatalf("expected SQLSTATE %s: created=%t err=%v", code, created, err)
		}
	}
	checkCounts := func(i, claims, receipts int) {
		t.Helper()
		var gotClaims, gotReceipts int
		if err := admin.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM public.compute_facility_reservation_permit_claims WHERE allocation_id=$1),
			(SELECT count(*) FROM public.compute_facility_capacity_reservations WHERE allocation_id=$1)`,
			requests[i].AllocationID).Scan(&gotClaims, &gotReceipts); err != nil || gotClaims != claims || gotReceipts != receipts {
			t.Fatalf("tenant %d claims=%d/%d receipts=%d/%d err=%v", i, gotClaims, claims, gotReceipts, receipts, err)
		}
	}
	created, err := writer.reserveSignedFacilityPermitCandidate(ctx, requests[0], verified[0], mapping, permits[0].id)
	denyState(created, err, "42501")
	created, err = private.reserveSignedFacilityPermitCandidate(ctx, requests[0], verified[0], mapping, permits[1].id)
	if created || !facilityCutoverError(err, "55000", "facility permit binding not current") {
		t.Fatalf("foreign permit accepted: %t %v", created, err)
	}
	created, err = private.reserveSignedFacilityCandidate(ctx, requests[0], verified[0], mapping)
	if created || !facilityCutoverError(err, "55000", "facility reservation requires same-transaction permit claim") {
		t.Fatalf("unlinked reservation accepted: %t %v", created, err)
	}
	checkCounts(0, 0, 0)
	checkCounts(1, 0, 0)

	// The verifier issued complete plans, not just demand hashes. Neither
	// runtime login can read, amend or replace these attestations.
	var planned int
	if err := admin.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_facility_reservation_permits
		WHERE receipt_plan->>'version'='ccp-facility-reservation-plan-v1'
		AND jsonb_array_length(receipt_plan->'domains')=6
		AND jsonb_array_length(receipt_plan->'approval'->'signers')=4`).Scan(&planned); err != nil || planned != len(requests) {
		t.Fatalf("complete plans=%d err=%v", planned, err)
	}
	for _, db := range []*sql.DB{writer.db, verifier} {
		for _, query := range []string{
			"SELECT receipt_plan FROM public.compute_facility_reservation_permits",
			"UPDATE public.compute_facility_reservation_permits SET receipt_plan='{}'::jsonb WHERE false",
			"DELETE FROM public.compute_facility_reservation_permits WHERE false",
		} {
			_, err := db.ExecContext(ctx, query)
			denyState(false, err, "42501")
		}
	}
	if _, err := admin.ExecContext(ctx, "UPDATE public.compute_facility_reservation_permits SET receipt_plan='{}'::jsonb WHERE false"); !facilityCutoverError(err, "23514", "facility verifier attestation is immutable") {
		t.Fatalf("plan mutation not fenced: %v", err)
	}
	if _, err := admin.ExecContext(ctx, `INSERT INTO public.compute_facility_reservation_permits
		(permit_id,facility_id,allocation_id,workload_id,tenant_id,provider_id,desired_generation,
		 create_operation_id,signed_request_digest,mapping_digest,demand_set_digest,valid_until,
		 project_id,pool_id,workload_version,allocation_version,workload_request_digest,create_request_digest)
		SELECT $1,facility_id,allocation_id,workload_id,tenant_id,provider_id,desired_generation,
		 create_operation_id,signed_request_digest,mapping_digest,demand_set_digest,valid_until,
		 project_id,pool_id,workload_version,allocation_version,workload_request_digest,create_request_digest
		FROM public.compute_facility_reservation_permits WHERE permit_id=$2`,
		testDigest([]byte("planless-permit")), permits[0].id); err == nil {
		t.Fatal("planless permit accepted")
	} else {
		denyState(false, err, "23502")
	}

	// Inject a fixture-only failure after the first row is visible in this
	// transaction, proving a partially written set and the earlier claim
	// both roll back. Remove the injection before the actual capacity race.
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := admin.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	// An otherwise valid placement evidence revision may drift between
	// issuance and consumption. Current evidence cannot silently replace
	// the verifier's immutable receipt plan.
	var placementDigest string
	if err := admin.QueryRowContext(ctx, `SELECT evidence_digest FROM public.compute_facility_placement_envelopes
		WHERE allocation_id=$1`, requests[0].AllocationID).Scan(&placementDigest); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE public.compute_facility_placement_envelopes SET evidence_digest=$2 WHERE allocation_id=$1`,
		requests[0].AllocationID, testDigest([]byte("replacement-placement-evidence")))
	if created, err := private.reserveSignedFacilityPermitCandidate(ctx, requests[0], verified[0], mapping, permits[0].id); created || !errors.Is(err, errFacilityFence) {
		t.Fatalf("placement drift accepted: %t %v", created, err)
	}
	checkCounts(0, 0, 0)
	exec(`UPDATE public.compute_facility_placement_envelopes SET evidence_digest=$2 WHERE allocation_id=$1`,
		requests[0].AllocationID, placementDigest)

	// A structurally valid replacement manifest digest is not rejected by
	// watt arithmetic alone. Tamper inside INSERT after all Go checks to
	// prove the deferred SQL plan fence itself prevents commit.
	exec(`CREATE FUNCTION public.facility_permit_fixture_replace_manifest() RETURNS trigger
		LANGUAGE plpgsql SET search_path=pg_catalog AS $$
		BEGIN
			NEW.topology_manifest_digest := 'sha256:' || repeat('9',64);
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER facility_permit_fixture_replace_manifest BEFORE INSERT
			ON public.compute_facility_capacity_reservations FOR EACH ROW
			EXECUTE FUNCTION public.facility_permit_fixture_replace_manifest()`)
	created, err = private.reserveSignedFacilityPermitCandidate(ctx, requests[0], verified[0], mapping, permits[0].id)
	if created || !facilityCutoverError(err, "55000", "facility permit receipt plan does not match complete reservation") {
		t.Fatalf("manifest substitution escaped SQL fence: %t %v", created, err)
	}
	checkCounts(0, 0, 0)
	exec(`DROP TRIGGER facility_permit_fixture_replace_manifest ON public.compute_facility_capacity_reservations;
		DROP FUNCTION public.facility_permit_fixture_replace_manifest()`)

	exec(`CREATE FUNCTION public.facility_permit_fixture_fail_second() RETURNS trigger
		LANGUAGE plpgsql SET search_path=pg_catalog AS $$
		BEGIN
			IF EXISTS (SELECT 1 FROM public.compute_facility_capacity_reservations
				WHERE allocation_id=NEW.allocation_id) THEN
				RAISE EXCEPTION 'fixture second row failure' USING ERRCODE='23514';
			END IF;
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER facility_permit_fixture_fail_second BEFORE INSERT
			ON public.compute_facility_capacity_reservations FOR EACH ROW
			EXECUTE FUNCTION public.facility_permit_fixture_fail_second()`)
	created, err = private.reserveSignedFacilityPermitCandidate(ctx, requests[0], verified[0], mapping, permits[0].id)
	if created || !facilityCutoverError(err, "23514", "fixture second row failure") {
		t.Fatalf("second row fault did not execute: %t %v", created, err)
	}
	checkCounts(0, 0, 0)
	exec(`DROP TRIGGER facility_permit_fixture_fail_second ON public.compute_facility_capacity_reservations;
		DROP FUNCTION public.facility_permit_fixture_fail_second()`)

	type result struct {
		i       int
		created bool
		err     error
	}
	start := make(chan struct{})
	results := make(chan result, len(requests))
	for i := range requests {
		go func(i int) {
			<-start
			created, err := private.reserveSignedFacilityPermitCandidate(ctx, requests[i], verified[i], mapping, permits[i].id)
			results <- result{i: i, created: created, err: err}
		}(i)
	}
	close(start)
	winner, loser := -1, -1
	for range requests {
		got := <-results
		switch {
		case got.created && got.err == nil && winner == -1:
			winner = got.i
		case !got.created && errors.Is(got.err, errFacilityCapacity) && loser == -1:
			loser = got.i
		default:
			t.Fatalf("unexpected permit reservation result: %+v", got)
		}
	}
	if winner < 0 || loser < 0 {
		t.Fatalf("winner=%d loser=%d", winner, loser)
	}
	checkCounts(winner, 1, len(requests[winner].Demands))
	checkCounts(loser, 0, 0)
	var issued, claimed int
	if err := admin.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM public.compute_facility_reservation_permits),
		(SELECT count(*) FROM public.compute_facility_reservation_permit_claims)`).Scan(&issued, &claimed); err != nil || issued != 2 || claimed != 1 {
		t.Fatalf("issued=%d claimed=%d err=%v", issued, claimed, err)
	}
	var exact int
	if err := admin.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_facility_reservation_permit_claims c
		JOIN public.compute_facility_reservation_permits p USING(permit_id,allocation_id)
		JOIN public.compute_facility_capacity_reservations r USING(allocation_id)
		WHERE p.permit_id=$1 AND r.signed_request_digest=p.signed_request_digest
		AND r.signed_approval_receipt->>'mapping_digest'=p.mapping_digest
		AND r.state='RESERVED' AND r.watts=8000`, permits[winner].id).Scan(&exact); err != nil || exact != len(requests[winner].Demands) {
		t.Fatalf("persisted exact linked rows=%d err=%v", exact, err)
	}
	if created, err := private.reserveSignedFacilityPermitCandidate(ctx, requests[winner], verified[winner], mapping, permits[loser].id); created || !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("foreign historical permit: %t %v", created, err)
	}
	exec(`UPDATE public.compute_facility_signer_keys SET revoked_at=clock_timestamp()
		WHERE facility_id=$1 AND role='power-budget'`, facilityID)
	if created, err := private.reserveSignedFacilityPermitCandidate(ctx, requests[winner], verified[winner], mapping, permits[winner].id); created || err != nil {
		t.Fatalf("exact historical replay after revocation: %t %v", created, err)
	}
	if created, err := private.reserveSignedFacilityPermitCandidate(ctx, requests[loser], verified[loser], mapping, permits[loser].id); created || !errors.Is(err, errFacilityFence) {
		t.Fatalf("unused permit after signer revocation: %t %v", created, err)
	}
	checkCounts(winner, 1, len(requests[winner].Demands))
	checkCounts(loser, 0, 0)
	for _, domain := range []string{facilityID + "-feed", facilityID + "-cdu"} {
		var held int64
		if err := admin.QueryRowContext(ctx, `SELECT COALESCE(sum(watts),0)::bigint
			FROM public.compute_facility_capacity_accounting WHERE domain_id=$1 AND accounting_state<>'RELEASED'`, domain).Scan(&held); err != nil || held != 8000 {
			t.Fatalf("domain=%s held=%d err=%v", domain, held, err)
		}
	}
	var shadow int
	if err := admin.QueryRowContext(ctx, `SELECT count(*) FROM ccp_thermal_shadow_candidate.reservations WHERE facility_id=$1`, facilityID).Scan(&shadow); err != nil || shadow != 0 {
		t.Fatalf("shadow rows=%d err=%v", shadow, err)
	}
	t.Log("facility_reservation_permit_plan=PASS postgres=real plans=2 complete=verified missing=denied mutation=denied runtime_read=denied placement_drift=denied manifest_substitution=denied rollback=verified runtime_admission=false production=false")
	t.Log("facility_reservation_permit_e2e=PASS postgres=real verifier=restricted consumer=private_fixture runtime_claim=denied foreign=denied unlinked=denied partial_rollback=verified tenants=2 winners=1 claims=1 power_held=8000 cooling_held=8000 revoked_new=denied historical_replay=no_write shadow_rows=0 production=false")
}
