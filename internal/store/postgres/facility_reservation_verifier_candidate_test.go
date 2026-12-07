package postgres

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/pgtest"
)

func checkFacilityReservationVerifierCandidate(t *testing.T, ctx context.Context, admin, writer, verifier *sql.DB, p facilityReserveRequest, mapping *facility.CanonicalMapping, evidence facilityPermitEvidenceCandidate) facilityIssuedPermitCandidate {
	t.Helper()
	ddl, err := os.ReadFile("../../../migrations/candidates/facility_reservation_verifier.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := pgtest.ExecCatalog(ctx, admin, string(ddl)); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"UPDATE public.compute_workloads SET workload_id=workload_id WHERE false",
		"UPDATE public.compute_allocations SET allocation_id=allocation_id WHERE false",
		"UPDATE public.compute_operations SET compute_operation_id=compute_operation_id WHERE false",
		"UPDATE public.compute_facility_placement_envelopes SET allocation_id=allocation_id WHERE false",
		"UPDATE public.compute_facility_capacity_domains SET domain_id=domain_id WHERE false",
		"UPDATE public.compute_facility_mapping_approvals SET facility_id=facility_id WHERE false",
		"UPDATE public.compute_facility_signer_keys SET facility_id=facility_id WHERE false",
		"UPDATE public.compute_facility_telemetry_sources SET domain_id=domain_id WHERE false",
		"UPDATE public.compute_facility_telemetry_samples SET domain_id=domain_id WHERE false",
		"UPDATE public.compute_facility_telemetry_samples SET signature=signature WHERE false",
		"DELETE FROM public.compute_facility_telemetry_samples WHERE false",
		"UPDATE public.compute_facility_signer_keys SET revoked_at=clock_timestamp()",
		"SELECT * FROM public.compute_facility_capacity_reservations",
		"SELECT * FROM public.compute_facility_capacity_accounting",
		"INSERT INTO public.compute_facility_capacity_reservations (allocation_id) VALUES ('forged')",
		"ALTER TABLE public.compute_facility_capacity_domains DISABLE TRIGGER facility_verifier_lock_only",
	} {
		_, err := verifier.ExecContext(ctx, query)
		var state interface{ SQLState() string }
		if !errors.As(err, &state) || state.SQLState() != "42501" {
			t.Fatalf("verifier authority boundary: %q: %v", query, err)
		}
	}
	deny := func(db *sql.DB, request facilityReserveRequest, input facilityPermitEvidenceCandidate) {
		t.Helper()
		if permit, err := issueFacilityReservationPermitCandidate(ctx, db, request, mapping, input); permit.id != "" || !errors.Is(err, errFacilityFence) {
			t.Fatalf("unverified permit accepted: id=%s err=%v", permit.id, err)
		}
	}
	deny(admin, p, evidence)
	deny(writer, p, evidence)
	for i := range 4 {
		bad := evidence
		switch i {
		case 0:
			bad.power.BudgetSignature = slices.Clone(bad.power.BudgetSignature)
			bad.power.BudgetSignature[0] ^= 1
		case 1:
			bad.power.DemandSignature = slices.Clone(bad.power.DemandSignature)
			bad.power.DemandSignature[0] ^= 1
		case 2:
			bad.cooling.BudgetSignature = slices.Clone(bad.cooling.BudgetSignature)
			bad.cooling.BudgetSignature[0] ^= 1
		case 3:
			bad.cooling.DemandSignature = slices.Clone(bad.cooling.DemandSignature)
			bad.cooling.DemandSignature[0] ^= 1
		}
		deny(verifier, p, bad)
	}
	foreign := p
	foreign.TenantID += "-substituted"
	deny(verifier, foreign, evidence)
	missing := p
	missing.Demands = slices.Clone(p.Demands[1:])
	deny(verifier, missing, evidence)
	under := p
	under.Demands = slices.Clone(p.Demands)
	under.Demands[0].Watts--
	deny(verifier, under, evidence)
	stale := p
	stale.Demands = slices.Clone(p.Demands)
	stale.Demands[0].Revision++
	deny(verifier, stale, evidence)
	expired := evidence
	expired.powerPolicy.Demand.ValidUntil = expired.powerPolicy.Demand.ValidFrom
	deny(verifier, p, expired)
	if permit, err := issueFacilityReservationPermitCandidate(ctx, verifier, p, nil, evidence); permit.id != "" || !errors.Is(err, errFacilityFence) {
		t.Fatalf("unapproved mapping accepted: %s %v", permit.id, err)
	}
	var count int
	if err := admin.QueryRowContext(ctx, "SELECT count(*) FROM public.compute_facility_reservation_permits WHERE allocation_id=$1", p.AllocationID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed verifier attempts wrote %d permits: %v", count, err)
	}

	// Force a policy expiry earlier than the fixed 60-second cap. The
	// original signatures remain unmodified; the shorter policy can only
	// reduce, never extend, the signed evidence's validity.
	var now time.Time
	if err := admin.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	deadline := now.Add(45 * time.Second)
	evidence.powerPolicy.Demand.ValidUntil = deadline
	permit, err := issueFacilityReservationPermitCandidate(ctx, verifier, p, mapping, evidence)
	if err != nil || !validSHA256Digest(permit.id) || permit.validUntil.After(deadline) || !permit.validUntil.After(now) {
		t.Fatalf("verified permit=%+v deadline=%s err=%v", permit, deadline, err)
	}
	var expiry time.Time
	var issuer string
	if err := admin.QueryRowContext(ctx, `SELECT valid_until,issued_by FROM public.compute_facility_reservation_permits
		WHERE permit_id=$1 AND allocation_id=$2 AND valid_until<=issued_at+interval '60 seconds'`, permit.id, p.AllocationID).Scan(&expiry, &issuer); err != nil ||
		expiry.After(deadline) || !expiry.Equal(permit.validUntil) {
		t.Fatalf("persisted permit expiry=%s issuer=%s err=%v", expiry, issuer, err)
	}
	var session string
	if err := verifier.QueryRowContext(ctx, "SELECT session_user").Scan(&session); err != nil || session != issuer {
		t.Fatalf("permit issuer=%s login=%s err=%v", issuer, session, err)
	}
	t.Log("facility_reservation_verifier=PASS postgres=real login=restricted signatures=4 tampered=denied foreign=denied missing_domain=denied underreport=denied stale_revision=denied expired=denied mapping=required expiry=bounded authority_mutation=denied ledger_access=denied permit=issued production=false")
	return permit
}
