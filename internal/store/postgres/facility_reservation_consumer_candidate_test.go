package postgres

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/pgtest"
)

func checkFacilityReservationConsumerCandidate(t *testing.T, ctx context.Context, admin, writer, verifier *sql.DB, facilityID string, requests []facilityReserveRequest, verified []observation.VerifiedFacilityAssessment, mapping *facility.CanonicalMapping, permits []facilityIssuedPermitCandidate, ddl string, signedTelemetry bool, evidence facilityPermitEvidenceCandidate) {
	t.Helper()
	if err := pgtest.ExecCatalog(ctx, admin, ddl); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		const owner = "ccp_facility_consumer_owner_candidate"
		// Disposable database only: remove ownership dependencies before
		// removing this isolated cluster-wide catalog role.
		if err := pgtest.CleanupRole(cleanup, admin, owner, "REASSIGN OWNED BY "+owner+" TO postgres"); err != nil {
			t.Errorf("drop candidate consumer owner: %v", err)
		}
	})
	var safeOwner bool
	if err := admin.QueryRowContext(ctx, `SELECT NOT (rolcanlogin OR rolsuper OR rolcreaterole OR rolcreatedb OR rolbypassrls OR rolreplication)
		AND NOT has_schema_privilege(rolname,'public','CREATE')
		AND NOT EXISTS(SELECT 1 FROM pg_auth_members WHERE roleid=r.oid OR member=r.oid)
		FROM pg_roles r WHERE rolname='ccp_facility_consumer_owner_candidate'`).Scan(&safeOwner); err != nil || !safeOwner {
		t.Fatalf("unsafe consumer owner: %t %v", safeOwner, err)
	}
	deny := func(db *sql.DB, query string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, query, args...)
		var state interface{ SQLState() string }
		if !errors.As(err, &state) || state.SQLState() != "42501" {
			t.Fatalf("runtime boundary %q: %v", query, err)
		}
	}
	for _, db := range []*sql.DB{writer, verifier} {
		for _, query := range []string{
			"SET ROLE ccp_facility_consumer_owner_candidate",
			"SELECT public.compute_facility_lock_permit_authority(NULL::public.compute_facility_reservation_permits)",
			"INSERT INTO public.compute_facility_capacity_reservations (allocation_id) VALUES ('forged')",
			"INSERT INTO public.compute_facility_reservation_permit_claims (permit_id,allocation_id) VALUES ('forged','forged')",
			"SELECT receipt_plan FROM public.compute_facility_reservation_permits",
			"UPDATE public.compute_facility_capacity_reservations SET watts=watts+1",
			"DELETE FROM public.compute_facility_capacity_reservations",
			"UPDATE public.compute_facility_telemetry_samples SET domain_id=domain_id WHERE false",
			"UPDATE public.compute_facility_telemetry_samples SET signature=signature WHERE false",
			"DELETE FROM public.compute_facility_telemetry_samples WHERE false",
			"ALTER FUNCTION public.compute_facility_consume_reservation_permit(TEXT,TEXT,TEXT,TEXT,TEXT) SECURITY INVOKER",
			"SELECT public.compute_facility_claim_reservation_permit('x','x','x','x','x','x',1::bigint,'x','x','x','x')",
			"SET session_replication_role='replica'",
		} {
			deny(db, query)
		}
	}
	digest, err := signedFacilityRequestDigest(&facilitySignedReservation{evidence: verified[0], mapping: mapping})
	if err != nil {
		t.Fatal(err)
	}
	demandDigest, err := facilityReservationDemandSetDigest(requests[0])
	if err != nil {
		t.Fatal(err)
	}
	const consume = "SELECT public.compute_facility_consume_reservation_permit($1,$2,$3,$4,$5)"
	args := []any{permits[0].id, requests[0].AllocationID, requests[0].TenantID, digest, demandDigest}
	deny(verifier, consume, args...)
	deny(admin, consume, args...)
	consumeTenant := func(i int) (bool, error) {
		return consumeFacilityReservationPermitCandidate(ctx, writer, requests[i], verified[i], mapping, permits[i].id)
	}
	assertAbsent := func() {
		t.Helper()
		var claims, receipts int
		if err := admin.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM public.compute_facility_reservation_permit_claims),
			(SELECT count(*) FROM public.compute_facility_capacity_reservations)`).Scan(&claims, &receipts); err != nil || claims != 0 || receipts != 0 {
			t.Fatalf("runtime rollback claims=%d receipts=%d err=%v", claims, receipts, err)
		}
	}
	if created, err := consumeFacilityReservationPermitCandidate(ctx, writer, requests[0], verified[0], mapping, permits[1].id); created || !facilityCutoverError(err, "55000", "facility consumer permit binding not current") {
		t.Fatalf("foreign permit: %t %v", created, err)
	}
	changed := requests[0]
	changed.Demands = slices.Clone(changed.Demands)
	changed.Demands[0].Watts--
	if created, err := consumeFacilityReservationPermitCandidate(ctx, writer, changed, verified[0], mapping, permits[0].id); created || !facilityCutoverError(err, "55000", "facility consumer permit binding not current") {
		t.Fatalf("changed demand accepted: %t %v", created, err)
	}
	// Generate a fresh short-lived permit through the actual independent
	// Go verifier, not a raw administrative INSERT or rewritten attestation.
	checkFacilityConsumerExpiryCandidate(t, ctx, writer, verifier, requests[0], verified[0], mapping, evidence, args)
	assertAbsent()

	// A real runtime transaction can be aborted after both claim and INSERT.
	// Explicitly use a hostile search path; only schema-qualified objects
	// and pg_catalog routines are allowed inside the definer.
	tx, err := writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path=pg_temp,public"); err != nil {
		t.Fatal(err)
	}
	var created bool
	if err := tx.QueryRowContext(ctx, consume, args...).Scan(&created); err != nil || !created {
		t.Fatalf("runtime rollback fixture: %t %v", created, err)
	}
	if signedTelemetry {
		checkFacilityConsumerTelemetryLocksCandidate(t, ctx, admin, requests[0].Demands[0])
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	assertAbsent()

	var topologyDigest string
	if err := admin.QueryRowContext(ctx, `SELECT evidence_digest FROM public.compute_facility_placement_envelopes
		WHERE allocation_id=$1`, requests[0].AllocationID).Scan(&topologyDigest); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := admin.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE public.compute_facility_placement_envelopes SET evidence_digest=$2 WHERE allocation_id=$1`,
		requests[0].AllocationID, testDigest([]byte("runtime-topology-drift")))
	if created, err := consumeTenant(0); created || !facilityCutoverError(err, "55000", "facility consumer domain not current or unsupported telemetry") {
		t.Fatalf("topology drift not denied: %t %v", created, err)
	}
	assertAbsent()
	exec(`UPDATE public.compute_facility_placement_envelopes SET evidence_digest=$2 WHERE allocation_id=$1`, requests[0].AllocationID, topologyDigest)

	if signedTelemetry {
		d := requests[0].Demands[0]
		var payload, signature []byte
		if err := admin.QueryRowContext(ctx, `SELECT payload,signature FROM public.compute_facility_telemetry_samples
			WHERE domain_id=$1 AND kind=$2 AND revision=$3`, d.Domain.ID, d.Domain.Kind, d.Revision).Scan(&payload, &signature); err != nil {
			t.Fatal(err)
		}
		for _, change := range []struct {
			query string
			bytes []byte
		}{
			{"UPDATE public.compute_facility_telemetry_samples SET signature=$4 WHERE domain_id=$1 AND kind=$2 AND revision=$3", signature},
			{"UPDATE public.compute_facility_telemetry_samples SET payload=$4 WHERE domain_id=$1 AND kind=$2 AND revision=$3", payload},
		} {
			bad := slices.Clone(change.bytes)
			bad[0] ^= 1
			exec(change.query, d.Domain.ID, d.Domain.Kind, d.Revision, bad)
			if created, err := consumeTenant(0); created || !facilityCutoverError(err, "55000", "facility consumer telemetry sample not current") {
				t.Fatalf("same-revision telemetry substitution: %t %v", created, err)
			}
			assertAbsent()
			exec(change.query, d.Domain.ID, d.Domain.Kind, d.Revision, change.bytes)
		}
		exec(`UPDATE public.compute_facility_capacity_domains SET operational_watts=operational_watts-1
			WHERE domain_id=$1 AND kind=$2`, d.Domain.ID, d.Domain.Kind)
		if created, err := consumeTenant(0); created || !facilityCutoverError(err, "55000", "facility consumer telemetry projection changed") {
			t.Fatalf("same-revision projection substitution: %t %v", created, err)
		}
		assertAbsent()
		exec(`UPDATE public.compute_facility_capacity_domains SET operational_watts=operational_watts+1
			WHERE domain_id=$1 AND kind=$2`, d.Domain.ID, d.Domain.Kind)
	}

	// Deferred constraints must execute with the nologin owner's limited
	// privileges after the function returns. A fault at commit must not be
	// reported as successful by the Go runtime helper.
	exec(`CREATE FUNCTION public.facility_consumer_fixture_replace_manifest() RETURNS trigger
		LANGUAGE plpgsql SET search_path=pg_catalog AS $$
		BEGIN
			NEW.topology_manifest_digest := 'sha256:' || repeat('9',64);
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER facility_consumer_fixture_replace_manifest BEFORE INSERT
			ON public.compute_facility_capacity_reservations FOR EACH ROW
			EXECUTE FUNCTION public.facility_consumer_fixture_replace_manifest()`)
	if created, err := consumeTenant(0); created || !facilityCutoverError(err, "55000", "facility permit receipt plan does not match complete reservation") {
		t.Fatalf("runtime commit fence: %t %v", created, err)
	}
	assertAbsent()
	exec(`DROP TRIGGER facility_consumer_fixture_replace_manifest ON public.compute_facility_capacity_reservations;
		DROP FUNCTION public.facility_consumer_fixture_replace_manifest()`)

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
			created, err := consumeTenant(i)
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
		case !got.created && facilityCutoverError(got.err, "55000", "facility consumer capacity unavailable") && loser == -1:
			loser = got.i
		default:
			t.Fatalf("unexpected runtime result: %+v", got)
		}
	}
	if winner < 0 || loser < 0 {
		t.Fatalf("winner=%d loser=%d", winner, loser)
	}
	if signedTelemetry {
		// The first canonical domain is checked before capacity accounting,
		// so a revoked source cannot be masked by the existing winner's hold.
		demands, err := canonicalFacilityDemands(requests[loser])
		if err != nil {
			t.Fatal(err)
		}
		d := demands[0]
		exec(`UPDATE public.compute_facility_telemetry_sources SET state='REVOKED'
			WHERE domain_id=$1 AND kind=$2`, d.Domain.ID, d.Domain.Kind)
		if created, err := consumeTenant(loser); created || !facilityCutoverError(err, "55000", "facility consumer telemetry source not current") {
			t.Fatalf("revoked telemetry source accepted: %t %v", created, err)
		}
	}
	exec(`UPDATE public.compute_facility_signer_keys SET revoked_at=clock_timestamp()
		WHERE facility_id=$1 AND role='power-budget'`, facilityID)
	if created, err := consumeTenant(winner); created || err != nil {
		t.Fatalf("historical runtime replay: %t %v", created, err)
	}
	if created, err := consumeTenant(loser); created || !facilityCutoverError(err, "55000", "facility consumer signer not current") {
		t.Fatalf("runtime revoked permit: %t %v", created, err)
	}
	var claims, receipts, exact int
	if err := admin.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM public.compute_facility_reservation_permit_claims),
		(SELECT count(*) FROM public.compute_facility_capacity_reservations),
		(SELECT count(*) FROM public.compute_facility_capacity_reservations r
		 JOIN public.compute_facility_reservation_permit_claims c USING(allocation_id)
		 JOIN public.compute_facility_reservation_permits p USING(permit_id,allocation_id)
		 WHERE p.permit_id=$1 AND r.state='RESERVED' AND r.watts=8000 AND r.signed_request_digest=p.signed_request_digest
		 AND r.signed_approval_receipt=p.receipt_plan->'approval')`, permits[winner].id).Scan(&claims, &receipts, &exact); err != nil ||
		claims != 1 || receipts != len(requests[winner].Demands) || exact != receipts {
		t.Fatalf("runtime committed claims=%d receipts=%d exact=%d err=%v", claims, receipts, exact, err)
	}
	for _, domain := range []string{facilityID + "-feed", facilityID + "-cdu"} {
		var held int64
		if err := admin.QueryRowContext(ctx, `SELECT COALESCE(sum(watts),0)::bigint FROM public.compute_facility_capacity_accounting
			WHERE domain_id=$1 AND accounting_state<>'RELEASED'`, domain).Scan(&held); err != nil || held != 8000 {
			t.Fatalf("runtime domain=%s held=%d err=%v", domain, held, err)
		}
	}
	if signedTelemetry {
		var pinned int
		if err := admin.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_facility_capacity_reservations r
			JOIN public.compute_facility_telemetry_samples s ON s.domain_id=r.domain_id AND s.kind=r.kind AND s.revision=r.domain_revision
			JOIN public.compute_facility_telemetry_sources t ON t.domain_id=r.domain_id AND t.kind=r.kind AND t.source_id=r.telemetry_source_id
			WHERE r.telemetry_mode='SIGNED' AND r.evidence_digest=s.evidence_digest
			AND r.telemetry_key_digest='sha256:' || encode(sha256(t.public_key),'hex')`).Scan(&pinned); err != nil || pinned != receipts {
			t.Fatalf("signed telemetry pinned rows=%d receipts=%d err=%v", pinned, receipts, err)
		}
		t.Log("facility_reservation_consumer_signed_telemetry=PASS postgres=real signatures=ed25519 sample=synthetic login=restricted source_lock=observed sample_lock=observed signature_tampering=denied payload_tampering=denied projection_drift=denied source_revocation=denied winners=1 power_held=8000 cooling_held=8000 replay=no_write production=false")
		return
	}
	t.Log("facility_reservation_consumer=PASS postgres=real login=restricted owner=nologin raw_insert=denied private_claim=denied verifier_execute=denied admin_execute=denied foreign=denied demand_tampering=denied drift=denied deferred_fence=denied rollback=verified winners=1 power_held=8000 cooling_held=8000 revoked_new=denied historical_replay=no_write telemetry=fixture production=false")
}
