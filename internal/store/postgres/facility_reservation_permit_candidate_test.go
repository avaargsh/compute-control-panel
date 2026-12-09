package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/pgtest"
)

const facilityPermitFixtureInsertSQL = `INSERT INTO public.compute_facility_reservation_permits
	(permit_id,facility_id,allocation_id,workload_id,tenant_id,provider_id,desired_generation,
	 create_operation_id,signed_request_digest,mapping_digest,demand_set_digest,valid_until,
	 project_id,pool_id,workload_version,allocation_version,workload_request_digest,create_request_digest,signer_attributions)
	VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,clock_timestamp()+$12::bigint * interval '1 second',
	 $13,$14,$15,$16,$17,$18,$19::jsonb)`

// This tests the staged lockdown and attestation storage only. The fixture
// inserts an attestation directly as a verifier; there is no runtime permit
// consumer or production verifier service yet.
func checkFacilityReservationPermitCandidate(t *testing.T, ctx context.Context, admin, writer *sql.DB, facilityID string, winner, loser facilityReserveRequest, binding observation.ThermalAllocationBinding, requestDigest, mappingDigest string, signers [4]observation.FacilitySignerAttribution) {
	t.Helper()
	if !binding.Valid() {
		t.Fatal("expected valid signed allocation pin")
	}
	loserCreate := binding.CreateOperationID
	demandDigest, err := facilityReservationDemandSetDigest(loser)
	if err != nil || !validSHA256Digest(demandDigest) {
		t.Fatalf("demand digest=%s err=%v", demandDigest, err)
	}
	changed := loser
	changed.Demands = slices.Clone(loser.Demands)
	slices.Reverse(changed.Demands)
	if digest, err := facilityReservationDemandSetDigest(changed); err != nil || digest != demandDigest {
		t.Fatalf("reordered demand digest=%s err=%v", digest, err)
	}
	changed.Demands[0].Watts++
	if digest, err := facilityReservationDemandSetDigest(changed); err != nil || digest == demandDigest {
		t.Fatalf("altered demand watts digest=%s err=%v", digest, err)
	}
	changed.Demands = append(changed.Demands, changed.Demands[0])
	if _, err := facilityReservationDemandSetDigest(changed); !errors.Is(err, errFacilityFence) {
		t.Fatalf("duplicate demand accepted: %v", err)
	}

	ddl, err := os.ReadFile("../../../migrations/candidates/facility_reservation_permit.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := pgtest.ExecCatalog(ctx, admin, string(ddl)); err != nil {
		t.Fatal(err)
	}
	verifier := testFacilityRestrictedLogin(t, ctx, admin, "ccp_facility_verifier_candidate", "facility_verifier_")
	for _, db := range []*sql.DB{writer, verifier} {
		var insert bool
		if err := db.QueryRowContext(ctx, `SELECT has_any_column_privilege(current_user,
			'public.compute_facility_capacity_reservations','INSERT')`).Scan(&insert); err != nil || insert {
			t.Fatalf("candidate retains ledger INSERT=%t err=%v", insert, err)
		}
	}
	deny := func(db *sql.DB, code, query string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, query, args...)
		var state interface{ SQLState() string }
		if !errors.As(err, &state) || state.SQLState() != code {
			t.Fatalf("expected SQLSTATE %s: %q: %v", code, query, err)
		}
	}

	signerJSON, err := json.Marshal(signers)
	if err != nil {
		t.Fatal(err)
	}

	const insert = facilityPermitFixtureInsertSQL
	args := []any{testDigest([]byte("permit-fixture-" + loser.AllocationID)), facilityID,
		loser.AllocationID, loser.WorkloadID, loser.TenantID, loser.ProviderID, loser.Generation,
		loserCreate, requestDigest, mappingDigest, demandDigest, int64(60),
		binding.Scope.ProjectID, binding.Scope.PoolID, binding.WorkloadVersion, binding.AllocationVersion,
		binding.WorkloadRequestDigest, binding.CreateRequestDigest, string(signerJSON)}
	deny(writer, "42501", insert, args...)
	deny(writer, "42501", "SET ROLE ccp_facility_verifier_candidate")
	deny(verifier, "42501", "SET ROLE ccp_facility_writer_candidate")
	deny(verifier, "42501", "SET ROLE postgres")
	deny(verifier, "42501", "INSERT INTO public.compute_facility_capacity_reservations (allocation_id) VALUES ('forged')")
	deny(verifier, "42501", "INSERT INTO public.compute_facility_reservation_permits (issued_by) VALUES ('postgres')")
	deny(verifier, "42501", "INSERT INTO public.compute_facility_reservation_permits (issued_at) VALUES (clock_timestamp())")
	invalid := slices.Clone(args)
	invalid[11] = int64(-60)
	deny(verifier, "23514", insert, invalid...)
	invalid[11] = int64(360)
	deny(verifier, "23514", insert, invalid...)
	invalid = slices.Clone(args)
	invalid[18] = `[]`
	deny(verifier, "23514", insert, invalid...)
	if result, err := verifier.ExecContext(ctx, insert, args...); err != nil {
		t.Fatal(err)
	} else if n, err := result.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("permit rows=%d err=%v", n, err)
	}
	deny(verifier, "23505", insert, args...)

	var issuer string
	if err := verifier.QueryRowContext(ctx, "SELECT session_user").Scan(&issuer); err != nil {
		t.Fatal(err)
	}
	var exact int
	exactArgs := append(slices.Clone(args[:11]), issuer)
	exactArgs = append(exactArgs, args[12:]...)
	if err := admin.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_facility_reservation_permits
		WHERE permit_id=$1 AND facility_id=$2 AND allocation_id=$3 AND workload_id=$4 AND tenant_id=$5
		AND provider_id=$6 AND desired_generation=$7 AND create_operation_id=$8 AND signed_request_digest=$9
		AND mapping_digest=$10 AND demand_set_digest=$11 AND issued_by=$12
		AND valid_until>issued_at AND valid_until<=issued_at+interval '5 minutes'
		AND project_id=$13 AND pool_id=$14 AND workload_version=$15 AND allocation_version=$16
		AND workload_request_digest=$17 AND create_request_digest=$18 AND signer_attributions=$19::jsonb`,
		exactArgs...).Scan(&exact); err != nil || exact != 1 {
		t.Fatalf("exact attestation rows=%d err=%v", exact, err)
	}
	for _, db := range []*sql.DB{writer, verifier} {
		for _, query := range []string{
			"SELECT * FROM public.compute_facility_reservation_permits",
			"UPDATE public.compute_facility_reservation_permits SET demand_set_digest=demand_set_digest WHERE false",
			"DELETE FROM public.compute_facility_reservation_permits WHERE false",
			"TRUNCATE public.compute_facility_reservation_permits",
			"ALTER TABLE public.compute_facility_reservation_permits DISABLE TRIGGER facility_permit_immutable",
			"SET session_replication_role='replica'",
		} {
			deny(db, "42501", query)
		}
	}
	deny(admin, "23514", "UPDATE public.compute_facility_reservation_permits SET demand_set_digest=demand_set_digest WHERE false")
	deny(admin, "23514", "DELETE FROM public.compute_facility_reservation_permits WHERE false")
	deny(admin, "23514", "TRUNCATE public.compute_facility_reservation_permits")

	// Even after a verifier attestation exists, raw SQL cannot admit a hold.
	checkFacilityWriterRawInsertNegativeControl(t, ctx, admin, writer, facilityID, winner, loser, loserCreate, true)
	t.Log("facility_reservation_permit_storage=PASS postgres=real verifier=restricted writer_issue=denied ledger_insert=denied exact_binding=persisted signer_pin=persisted demand_tampering=distinct expiry=bounded mutation=denied consumption=unimplemented production=false")
	checkFacilityReservationPermitClaimCandidate(t, ctx, admin, writer, verifier, insert, args, string(signerJSON), winner, loser)
}
