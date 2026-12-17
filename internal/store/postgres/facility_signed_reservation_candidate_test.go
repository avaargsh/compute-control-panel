package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/observation"
)

func TestSignedFacilityGlobalReservationCandidatePostgres(t *testing.T) {
	runSignedFacilityCandidate(t, "signed-reservation")
}

func TestFacilityReservationPermitPersistenceCandidatePostgres(t *testing.T) {
	if os.Getenv("CCP_FACILITY_SINGLE_WRITER_TEST") != "1" {
		t.Skip("requires disposable single-writer candidate database")
	}
	runSignedFacilityCandidate(t, "permit-persistence")
}

// This negative control intentionally persists an invalid late hold in an
// isolated database which the CI job destroys. It is not an admission test.
func TestFacilityReservationPermitEarlyExpiryNegativeControlPostgres(t *testing.T) {
	if os.Getenv("CCP_FACILITY_SINGLE_WRITER_TEST") != "1" ||
		os.Getenv("CCP_FACILITY_EARLY_EXPIRY_NEGATIVE_CONTROL_TEST") != "1" {
		t.Skip("requires explicitly disposable early-expiry negative-control database")
	}
	runSignedFacilityCandidate(t, "permit-early-expiry-negative")
}

func runSignedFacilityCandidate(t *testing.T, mode string) {
	t.Helper()
	if os.Getenv("CCP_FACILITY_CROSS_LEDGER_DB_TEST") != "1" {
		t.Skip("requires dedicated disposable cross-ledger database")
	}
	u, err := url.Parse(os.Getenv("DATABASE_URL"))
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ccp_facility_cross_ledger_ci" {
		t.Fatal("expected dedicated disposable loopback database")
	}
	db := openIntegrationDB(t)
	var name string
	if err := db.QueryRowContext(t.Context(), "SELECT current_database()").Scan(&name); err != nil || name != "ccp_facility_cross_ledger_ci" {
		t.Fatal("wrong cross-ledger database")
	}
	r, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	checkFacilityShadowReservation(t, db, r, mode)
}

func checkSignedFacilityReservation(t *testing.T, ctx context.Context, db *sql.DB, r *Repository, facilityID string, a, b observation.VerifiedFacilityAssessment, mode string) {
	t.Helper()
	pin := facility.MappingPin{FacilityID: facilityID, TopologyRevision: "topology-1", TopologyDigest: a.Digests().TopologySHA256}
	rows := []facility.MappingEntry{
		{Scope: facility.ConstraintScope{Kind: facility.Power, Scope: facility.ScopeFacility}, Domain: facility.Domain{ID: facilityID + "-power", Kind: facility.Power}},
		{Scope: facility.ConstraintScope{Kind: facility.Power, Scope: facility.ScopePowerDomain, ID: "shared-feed"}, Domain: facility.Domain{ID: facilityID + "-feed", Kind: facility.Power}},
		{Scope: facility.ConstraintScope{Kind: facility.Cooling, Scope: facility.ScopeFacility}, Domain: facility.Domain{ID: facilityID + "-cooling", Kind: facility.Cooling}},
		{Scope: facility.ConstraintScope{Kind: facility.Cooling, Scope: facility.ScopeCDU, ID: "shared", SourceID: "shared-source"}, Domain: facility.Domain{ID: facilityID + "-cdu", Kind: facility.Cooling}},
	}
	for i := range 2 {
		rows = append(rows,
			facility.MappingEntry{Scope: facility.ConstraintScope{Kind: facility.Power, Scope: facility.ScopeRack, ID: fmt.Sprintf("rack-%d", i)}, Domain: facility.Domain{ID: fmt.Sprintf("%s-rack-%d", facilityID, i), Kind: facility.Power}},
			facility.MappingEntry{Scope: facility.ConstraintScope{Kind: facility.Cooling, Scope: facility.ScopeCoolingDomain, ID: fmt.Sprintf("domain-%d", i)}, Domain: facility.Domain{ID: fmt.Sprintf("%s-loop-%d", facilityID, i), Kind: facility.Cooling}},
		)
	}
	m, err := facility.NewCanonicalMapping(pin, rows)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO public.compute_facility_mapping_approvals
		(facility_id,topology_revision,topology_digest,mapping_digest,authority_id,approval_evidence_digest,valid_until)
		VALUES($1,$2,$3,$4,'fixture-reviewer','sha256:' || repeat('b',64),clock_timestamp()+interval '10 minutes')`,
		pin.FacilityID, pin.TopologyRevision, pin.TopologyDigest, m.Digest())
	for _, row := range rows {
		exec(`INSERT INTO public.compute_facility_capacity_domains
			(domain_id,kind,revision,rated_watts,qualified_watts,operational_watts,safety_margin_watts,
			 unmanaged_watts,actual_managed_watts,evidence_digest,valid_until,telemetry_mode,
			 qualification_state,qualification_evidence_type,qualification_revision,qualification_evidence_digest,qualification_valid_until)
			VALUES($1,$2,1,12000,12000,12000,0,0,0,'sha256:' || repeat('a',64),clock_timestamp()+interval '10 minutes','FIXTURE',
			 'QUALIFIED','REAL',1,'sha256:' || repeat('b',64),clock_timestamp()+interval '10 minutes')`, row.Domain.ID, row.Domain.Kind)
	}
	vs := []observation.VerifiedFacilityAssessment{a, b}
	requests := make([]facilityReserveRequest, len(vs))
	for i, v := range vs {
		binding := v.Allocation()
		s := binding.Scope
		p := facilityReserveRequest{TenantID: s.TenantID, ProjectID: s.ProjectID, WorkloadID: s.WorkloadID,
			AllocationID: s.AllocationID, ProviderID: s.ProviderID, PoolID: s.PoolID, Generation: binding.Generation}
		if err := db.QueryRowContext(ctx, `SELECT owner_service,owner_resource_type,owner_resource_id FROM public.compute_workloads
			WHERE tenant_id=$1 AND workload_id=$2`, p.TenantID, p.WorkloadID).Scan(&p.Service, &p.ResourceType, &p.ResourceID); err != nil {
			t.Fatal(err)
		}
		h := v.Assessment().Cooling.HostCharges[0].Host
		exec(`INSERT INTO public.compute_host_identity_bindings (host_id,provider_id,cluster_scope,node_uid,subject)
			VALUES($1,$2,$3,$4,$5)`, h.HostID, h.ProviderID, h.ClusterScope, h.NodeUID, "spiffe://ccp.example/host/"+h.HostID)
		host := facilityTopologyHost{HostID: h.HostID, RackID: fmt.Sprintf("rack-%d", i)}
		for _, row := range rows {
			switch row.Scope.Scope {
			case facility.ScopeRack:
				if row.Scope.ID != host.RackID {
					continue
				}
			case facility.ScopeCoolingDomain:
				if row.Scope.ID != fmt.Sprintf("domain-%d", i) {
					continue
				}
			}
			p.Demands = append(p.Demands, facilityDemand{Domain: row.Domain, Revision: 1, Watts: 8000})
			host.Domains = append(host.Domains, facilityTopologyDomain{ID: row.Domain.ID, Kind: row.Domain.Kind})
		}
		raw, err := json.Marshal([]facilityTopologyHost{host})
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO public.compute_facility_placement_envelopes
			(allocation_id,workload_id,tenant_id,provider_id,pool_id,desired_generation,create_operation_id,request_digest,
			 topology_revision,evidence_digest,valid_until,state,power_watts,cooling_watts,hosts)
			SELECT $1,workload_id,tenant_id,$2,$3,desired_generation,$4,request_digest,
			 1,'sha256:' || repeat('e',64),clock_timestamp()+interval '10 minutes','ACTIVE',8000,8000,$5::jsonb
			FROM public.compute_workloads WHERE workload_id=$6 AND tenant_id=$7`,
			p.AllocationID, p.ProviderID, p.PoolID, binding.CreateOperationID, string(raw), p.WorkloadID, p.TenantID)
		requests[i] = p
	}
	if requests[0].TenantID == requests[1].TenantID {
		t.Fatal("expected distinct tenants")
	}
	if os.Getenv("CCP_FACILITY_SINGLE_WRITER_TEST") == "1" {
		created, err := r.reserveFacilityCandidate(ctx, requests[0])
		if created || !facilityCutoverError(err, "55000", "facility cutover requires signed reservation provenance") {
			t.Fatalf("unsigned global writer not fenced: %t %v", created, err)
		}
	}
	if os.Getenv("CCP_FACILITY_SINGLE_WRITER_TEST") == "1" {
		r = testFacilityTrustedWriter(t, ctx, db)
	}
	if created, err := r.reserveSignedFacilityCandidate(ctx, requests[0], a, m); created || !errors.Is(err, errFacilityFence) {
		t.Fatalf("missing signer registry: %t %v", created, err)
	}
	// Administrative fixture provisions all four roles independently of the
	// candidate writer; these are synthetic keys, not production trust.
	registered := a.SignerAttributions()
	for _, signer := range registered {
		exec(`INSERT INTO public.compute_facility_signer_keys
			(facility_id,role,authority_id,key_id,public_key_sha256,registration_evidence_digest,valid_from,valid_until)
			VALUES($1,$2,$3,$4,$5,'sha256:' || repeat('c',64),clock_timestamp()-interval '1 minute',clock_timestamp()+interval '10 minutes')`,
			facilityID, signer.Role, signer.AuthorityID, signer.KeyID, signer.PublicKeySHA256)
	}
	if mode == "permit-persistence" || mode == "permit-early-expiry-negative" {
		checkFacilityPermitPersistenceCandidate(t, ctx, db, r.db, facilityID, requests, vs, m, mode == "permit-early-expiry-negative")
		return
	}
	changedSigner := registered
	changedSigner[0].PublicKeySHA256 = "sha256:" + fmt.Sprintf("%064x", 1)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = lockFacilitySignerRegistryCandidate(ctx, tx, facilityID, changedSigner)
	_ = tx.Rollback()
	if !errors.Is(err, errFacilityFence) {
		t.Fatalf("wrong registered fingerprint: %v", err)
	}
	under := requests[0]
	under.Demands = slices.Clone(under.Demands)
	under.Demands[0].Watts--
	if created, err := r.reserveSignedFacilityCandidate(ctx, under, a, m); created || !errors.Is(err, errFacilityFence) {
		t.Fatalf("underreported signed reserve: %t %v", created, err)
	}
	if created, err := r.reserveSignedFacilityCandidate(ctx, requests[1], a, m); created || !errors.Is(err, errFacilityFence) {
		t.Fatalf("foreign signed reserve: %t %v", created, err)
	}
	type result struct {
		i       int
		created bool
		err     error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for i := range requests {
		go func(i int) {
			<-start
			created, err := r.reserveSignedFacilityCandidate(ctx, requests[i], vs[i], m)
			results <- result{i: i, created: created, err: err}
		}(i)
	}
	close(start)
	winner, loser := -1, -1
	for range requests {
		got := <-results
		switch {
		case got.created && got.err == nil:
			if winner >= 0 {
				t.Fatal("two winners")
			}
			winner = got.i
		case !got.created && errors.Is(got.err, errFacilityCapacity):
			loser = got.i
		default:
			t.Fatalf("unexpected reservation result: %+v", got)
		}
	}
	if winner < 0 || loser < 0 {
		t.Fatalf("winner=%d loser=%d", winner, loser)
	}
	if created, err := r.reserveSignedFacilityCandidate(ctx, requests[winner], vs[winner], m); created || err != nil {
		t.Fatalf("exact replay: %t %v", created, err)
	}
	if os.Getenv("CCP_FACILITY_SINGLE_WRITER_TEST") == "1" {
		checkFacilityWriterRawInsertNegativeControl(t, ctx, db, r.db, facilityID, requests[winner], requests[loser], vs[loser].Allocation().CreateOperationID, false)
		requestDigest, err := signedFacilityRequestDigest(&facilitySignedReservation{evidence: vs[loser], mapping: m})
		if err != nil {
			t.Fatal(err)
		}
		checkFacilityReservationPermitCandidate(t, ctx, db, r.db, facilityID, requests[winner], requests[loser],
			vs[loser].Allocation(), requestDigest, m.Digest(), vs[loser].SignerAttributions())
	}
	// Equal watts/domain identities do not prove the same signed request.
	changedRows := slices.Clone(rows)
	changedRows[0].Domain.ID += "-substituted"
	changedMapping, err := facility.NewCanonicalMapping(pin, changedRows)
	if err != nil {
		t.Fatal(err)
	}
	if created, err := r.reserveSignedFacilityCandidate(ctx, requests[winner], vs[winner], changedMapping); created || !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("substituted mapping replay: %t %v", created, err)
	}
	if created, err := r.reserveFacilityCandidate(ctx, requests[winner]); created || !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("legacy replay of signed hold: %t %v", created, err)
	}
	if changed, err := r.commitFacilityCandidate(ctx, requests[winner]); changed || !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("legacy promotion of signed hold: %t %v", changed, err)
	}
	var distinct, present int
	if err := db.QueryRowContext(ctx, `SELECT count(DISTINCT signed_request_digest),count(signed_request_digest)
		FROM public.compute_facility_capacity_reservations WHERE allocation_id=$1`, requests[winner].AllocationID).Scan(&distinct, &present); err != nil || distinct != 1 || present != len(requests[winner].Demands) {
		t.Fatalf("signed provenance distinct=%d rows=%d err=%v", distinct, present, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE public.compute_facility_capacity_reservations SET signed_request_digest=NULL WHERE allocation_id=$1`, requests[winner].AllocationID); err == nil {
		t.Fatal("signed request provenance erased")
	}
	var signerJSON []byte
	if err := db.QueryRowContext(ctx, `SELECT signed_approval_receipt->'signers'
		FROM public.compute_facility_capacity_reservations WHERE allocation_id=$1 LIMIT 1`, requests[winner].AllocationID).Scan(&signerJSON); err != nil {
		t.Fatal(err)
	}
	var signers [4]observation.FacilitySignerAttribution
	if err := json.Unmarshal(signerJSON, &signers); err != nil || signers != vs[winner].SignerAttributions() {
		t.Fatalf("persisted signer attribution: %+v %v", signers, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE public.compute_facility_capacity_reservations
		SET signed_approval_receipt=jsonb_set(signed_approval_receipt,'{signers,0,key_id}','"substituted"'::jsonb)
		WHERE allocation_id=$1`, requests[winner].AllocationID); err == nil {
		t.Fatal("signer attribution overwritten")
	}
	var approvalRows, exactRows int
	if err := db.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE
		r.signed_approval_receipt->>'facility_id'=a.facility_id
		AND r.signed_approval_receipt->>'topology_revision'=a.topology_revision
		AND r.signed_approval_receipt->>'topology_digest'=a.topology_digest
		AND r.signed_approval_receipt->>'mapping_digest'=a.mapping_digest
		AND r.signed_approval_receipt->>'authority_id'=a.authority_id
		AND r.signed_approval_receipt->>'evidence_digest'=a.approval_evidence_digest
		AND (r.signed_approval_receipt->>'approved_at')::timestamptz=a.approved_at
		AND (r.signed_approval_receipt->>'valid_until')::timestamptz=a.valid_until)
		FROM public.compute_facility_capacity_reservations r CROSS JOIN public.compute_facility_mapping_approvals a
		WHERE r.allocation_id=$1 AND a.facility_id=$2`, requests[winner].AllocationID, facilityID).Scan(&approvalRows, &exactRows); err != nil ||
		approvalRows != len(requests[winner].Demands) || exactRows != approvalRows {
		t.Fatalf("approval attribution rows=%d exact=%d err=%v", approvalRows, exactRows, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE public.compute_facility_capacity_reservations
		SET signed_approval_receipt=jsonb_set(signed_approval_receipt,'{authority_id}','"substituted"'::jsonb)
		WHERE allocation_id=$1`, requests[winner].AllocationID); err == nil {
		t.Fatal("approval attribution overwritten")
	}
	// Revocation cannot cross the transaction's shared registry lock.
	holder, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	if err := lockFacilitySignerRegistryCandidate(ctx, holder, facilityID, registered); err != nil {
		t.Fatal(err)
	}
	revoker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer revoker.Rollback()
	if _, err := revoker.ExecContext(ctx, "SET LOCAL lock_timeout='100ms'"); err != nil {
		t.Fatal(err)
	}
	_, err = revoker.ExecContext(ctx, `UPDATE public.compute_facility_signer_keys
		SET revoked_at=clock_timestamp() WHERE facility_id=$1 AND role='power-budget'`, facilityID)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("revocation bypassed share lock: %v", err)
	}
	if err := revoker.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE public.compute_facility_signer_keys SET revoked_at=clock_timestamp()
		WHERE facility_id=$1 AND role='power-budget'`, facilityID)
	if created, err := r.reserveSignedFacilityCandidate(ctx, requests[winner], vs[winner], m); created || err != nil {
		t.Fatalf("historical replay after key revocation: %t %v", created, err)
	}
	if created, err := r.reserveSignedFacilityCandidate(ctx, requests[loser], vs[loser], m); created || !errors.Is(err, errFacilityFence) {
		t.Fatalf("new hold after key revocation: %t %v", created, err)
	}
	for _, q := range []string{
		"UPDATE public.compute_facility_signer_keys SET revoked_at=NULL WHERE facility_id=$1 AND role='power-budget'",
		"UPDATE public.compute_facility_signer_keys SET public_key_sha256='sha256:' || repeat('f',64) WHERE facility_id=$1 AND role='power-demand'",
		"DELETE FROM public.compute_facility_signer_keys WHERE facility_id=$1",
	} {
		if _, err := db.ExecContext(ctx, q, facilityID); !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Fatalf("registry mutation accepted: %v", err)
		}
	}
	exec(`UPDATE public.compute_facility_mapping_approvals SET revoked_at=clock_timestamp() WHERE facility_id=$1`, facilityID)
	if created, err := r.reserveSignedFacilityCandidate(ctx, requests[winner], vs[winner], m); created || err != nil {
		t.Fatalf("historical replay after approval revocation: %t %v", created, err)
	}
	if created, err := r.reserveSignedFacilityCandidate(ctx, requests[loser], vs[loser], m); created || !errors.Is(err, errFacilityFence) {
		t.Fatalf("new reservation after revocation: %t %v", created, err)
	}
	for i, p := range requests {
		want := 0
		if i == winner {
			want = len(p.Demands)
		}
		var count int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_facility_capacity_reservations
			WHERE allocation_id=$1 AND state='RESERVED' AND watts=8000`, p.AllocationID).Scan(&count); err != nil || count != want {
			t.Fatalf("allocation %d rows=%d want=%d err=%v", i, count, want, err)
		}
	}
	for _, domain := range []string{facilityID + "-feed", facilityID + "-cdu"} {
		var held, available int64
		if err := db.QueryRowContext(ctx, `SELECT COALESCE(sum(r.watts),0)::bigint,d.operational_watts-COALESCE(sum(r.watts),0)::bigint
			FROM public.compute_facility_capacity_domains d LEFT JOIN public.compute_facility_capacity_reservations r
			ON r.domain_id=d.domain_id AND r.kind=d.kind WHERE d.domain_id=$1 GROUP BY d.operational_watts`, domain).Scan(&held, &available); err != nil || held != 8000 || available != 4000 {
			t.Fatalf("domain %s held=%d available=%d err=%v", domain, held, available, err)
		}
	}
	var shadowRows int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM ccp_thermal_shadow_candidate.reservations WHERE facility_id=$1`, facilityID).Scan(&shadowRows); err != nil || shadowRows != 0 {
		t.Fatalf("shadow rows=%d err=%v", shadowRows, err)
	}
	t.Log("facility_signed_global_reservation=PASS postgres=real tenants=2 winners=1 power_held=8000 cooling_held=8000 headroom=4000 replay=no_write shadow_rows=0 production=false")
	t.Log("facility_signed_reservation_replay=PASS postgres=real provenance=persisted mapping_substitution=denied legacy_replay=denied legacy_commit=denied provenance_mutation=denied production=false")
	t.Log("facility_signed_approval_lineage=PASS postgres=real exact_receipt=persisted mutation=denied revoked_replay=no_write revoked_new=denied production=false")
	t.Log("facility_signed_signer_attribution=PASS postgres=real roles=4 exact_fingerprints=persisted mutation=denied production=false")
	t.Log("facility_signer_registry=PASS postgres=real missing=denied fingerprint=exact revocation_lock=observed revoked_new=denied historical_replay=no_write mutation=denied production=false")
	if os.Getenv("CCP_FACILITY_SINGLE_WRITER_TEST") == "1" {
		checkFacilityCapacityAuditorCandidate(t, ctx, db, facilityID)
		t.Log("facility_trusted_writer=PASS postgres=real login=restricted signed_global=one_winner authority_mutation=denied receipt_mutation=denied shadow_write=denied trigger_bypass=denied production=false")
		t.Log("facility_cutover_empty=PASS postgres=real shadow_write=denied unsigned_global=denied signed_global=one_winner shadow_rows=0 preview=readable production=false")
	}
}
