package postgres

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	capacityfacility "github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestFacilityShadowRejectsZeroReceipt(t *testing.T) {
	if j, err := prepareJointShadow(observation.VerifiedFacilityAssessment{}); j != nil || !errors.Is(err, ErrThermalShadowUnproven) {
		t.Fatalf("zero receipt: %+v %v", j, err)
	}
}

// Same signed source-independent fixture for both independent bottlenecks.
// The disposable PostgreSQL test is mandatory in CI; no hardware is queried.
func TestFacilityShadowReservationPostgres(t *testing.T) {
	if os.Getenv("CCP_THERMAL_SHADOW_DB_TEST") != "1" {
		t.Skip("requires installed candidate schema in disposable database")
	}
	db := openIntegrationDB(t)
	r, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"power", "cooling", "thermal-only"} {
		t.Run(mode, func(t *testing.T) {
			checkFacilityShadowReservation(t, db, r, mode)
		})
	}
	if t.Failed() {
		return
	}
	t.Log("facility_shadow_decision=PASS postgres=real declared=classified ledger=classified unknown=fail_closed exact_replay=true lock_expiry=unknown no_write=true production_gate=false")
	t.Log("facility_shadow_manifest=PASS postgres=real late_power=denied late_cooling=denied legacy_cooling=denied accounting=unchanged")
	t.Log("facility_shadow_recovery=PASS postgres=real scopes=exact lineage=exact malformed_history=denied expired_holds=retained lifecycle_change=retained readonly=true physical_use=false")
	t.Log("facility_shadow=PASS postgres=real signatures=real power_bottleneck=1 cooling_bottleneck=1 atomic_rollback=true lock_expiry=denied expired_holds=retained replay=immutable thermal_bypass=denied production_gate=false")
}

func checkFacilityShadowReservation(t *testing.T, db *sql.DB, r *Repository, mode string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	dbNow := func() time.Time {
		t.Helper()
		var now time.Time
		if err := db.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
			t.Fatal(err)
		}
		return now
	}
	facility := "joint-" + randomSuffix(t)
	powerCap, coolingCap := int64(30000), int64(30000)
	if mode == "power" {
		powerCap = 12000
	} else if mode == "cooling" {
		coolingCap = 10500
	} else if mode == "cross-ledger" || mode == "signed-reservation" {
		powerCap, coolingCap = 12000, 12000
	}
	limits := []observation.PowerBudgetLimit{
		{Scope: observation.PowerConstraintScope{Kind: observation.PowerConstraintFacility}, EnvelopeWatts: 100000},
		{Scope: observation.PowerConstraintScope{Kind: observation.PowerConstraintDomain, ID: "shared-feed"}, EnvelopeWatts: powerCap + 1000, CommittedWatts: 1000},
	}
	thermalLimits := []observation.ThermalBudgetLimit{
		{Scope: observation.ThermalConstraintScope{Kind: observation.ThermalConstraintFacility}, EnvelopeWatts: 100000},
		{Scope: observation.ThermalConstraintScope{Kind: observation.ThermalConstraintCDU, SourceID: "shared-source", CDUID: "shared"}, EnvelopeWatts: coolingCap + 1000, CommittedWatts: 1000},
	}
	type plan struct {
		binding observation.ThermalAllocationBinding
		host    hostidentity.ObservationScope
	}
	plans := make([]plan, 4)
	var routes []observation.FacilityHostRoute
	var domains []string
	for i := range plans {
		p := registeredAcceptanceFixture(t, r, ctx, "tenant-joint-"+randomSuffix(t), "wk-"+randomSuffix(t), "op-"+randomSuffix(t), "ev-"+randomSuffix(t))
		got, created, err := r.AcceptWorkload(ctx, p)
		if err != nil || !created {
			t.Fatalf("accept fixture %t %v", created, err)
		}
		scope := observation.ThermalAllocationScope{TenantID: got.Workload.TenantID, ProjectID: got.Workload.ProjectID, WorkloadID: got.Workload.WorkloadID,
			AllocationID: got.Allocation.AllocationID, ProviderID: got.Allocation.ProviderID, PoolID: got.Allocation.PoolID}
		b, err := r.ReadThermalAllocationCandidate(ctx, scope)
		if err != nil {
			t.Fatal(err)
		}
		host := hostidentity.ObservationScope{TenantID: scope.TenantID, ProviderID: scope.ProviderID, HostID: fmt.Sprintf("host-%d", i), ClusterScope: "cluster-a", NodeUID: fmt.Sprintf("node-%d", i)}
		if mode == "signed-mapping" || mode == "signed-reservation" {
			// Enrollment must use the exact registered Provider cluster.
			if err := db.QueryRowContext(ctx, "SELECT cluster_scope FROM public.compute_providers WHERE provider_id=$1", scope.ProviderID).Scan(&host.ClusterScope); err != nil {
				t.Fatal(err)
			}
			host.HostID = "signed-host-" + randomSuffix(t)
			host.NodeUID = "signed-node-" + randomSuffix(t)
		}
		plans[i] = plan{b, host}
		rack, domain := fmt.Sprintf("rack-%d", i), fmt.Sprintf("domain-%d", i)
		domains = append(domains, domain)
		reader, err := observation.NewRedfishReader(observation.RedfishConfig{Endpoint: fmt.Sprintf("https://joint-bmc-%d.example.invalid", i), SourceID: fmt.Sprintf("bmc-%d", i),
			ChassisID: "1", Roots: x509.NewCertPool(), Username: "fixture", Password: "fixture", TTL: time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		routes = append(routes, observation.FacilityHostRoute{Host: host, FacilityID: facility, RackID: rack, PowerDomainIDs: []string{"shared-feed"}, CoolingDomainIDs: []string{domain}, Redfish: reader})
		limits = append(limits, observation.PowerBudgetLimit{Scope: observation.PowerConstraintScope{Kind: observation.PowerConstraintRack, ID: rack}, EnvelopeWatts: 30000})
		thermalLimits = append(thermalLimits, observation.ThermalBudgetLimit{Scope: observation.ThermalConstraintScope{Kind: observation.ThermalConstraintDomain, DomainID: domain}, EnvelopeWatts: 30000})
	}
	cdu, err := observation.NewCDURedfishReader(observation.CDURedfishConfig{Endpoint: "https://joint-cdu.example.invalid", SourceID: "shared-source", CDUID: "shared", Roots: x509.NewCertPool(), Username: "fixture", Password: "fixture", TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	topology, err := observation.NewFacilityTopology("topology-1", routes, []observation.FacilityCDURoute{{FacilityID: facility, CoolingDomainIDs: domains, Redfish: cdu}})
	if err != nil {
		t.Fatal(err)
	}
	topologyDigest, err := topology.BudgetTopologyDigest(facility)
	if err != nil {
		t.Fatal(err)
	}
	now := dbNow()
	key := func(authority, id string) (observation.ThermalSignerPolicy, ed25519.PrivateKey) {
		t.Helper()
		pub, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return observation.ThermalSignerPolicy{AuthorityID: authority, KeyID: id, PublicKey: pub, ValidFrom: now.Add(-time.Minute), ValidUntil: now.Add(5 * time.Minute), MaxAge: 5 * time.Minute}, private
	}
	pbPolicy, pbKey := key("power-owner", "power-key")
	pdPolicy, pdKey := key("power-profile-owner", "power-demand-key")
	cbPolicy, cbKey := key("cooling-owner", "cooling-key")
	cdPolicy, cdKey := key("cooling-profile-owner", "cooling-demand-key")
	powerBudget := observation.PowerBudgetClaim{KeyID: pbPolicy.KeyID, TopologySHA256: topologyDigest,
		Snapshot: observation.PowerBudgetSnapshot{TopologyRevision: "topology-1", FacilityID: facility, BudgetRevision: "power-1", AuthorityID: pbPolicy.AuthorityID, EvidenceID: "power-budget",
			ObservedAt: now.Add(-time.Second), ExpiresAt: now.Add(4 * time.Minute), Limits: limits}}
	coolingBudget := observation.ThermalBudgetClaim{KeyID: cbPolicy.KeyID,
		Snapshot: observation.ThermalBudgetSnapshot{TopologyRevision: "topology-1", FacilityID: facility, BudgetRevision: "cooling-1", AuthorityID: cbPolicy.AuthorityID, EvidenceID: "cooling-budget",
			ObservedAt: now.Add(-time.Second), ExpiresAt: now.Add(4 * time.Minute), Limits: thermalLimits}}
	longExpiry := now.Add(3 * time.Minute)
	var permitEvidence [4]facilityPermitEvidenceCandidate
	sign := func(i int, power, heat int64, powerExpires time.Time, pb observation.PowerBudgetClaim) observation.VerifiedFacilityAssessment {
		t.Helper()
		cbb, err := observation.ThermalBudgetSigningBytes(coolingBudget)
		if err != nil {
			t.Fatal(err)
		}
		cd := observation.ThermalDemandClaim{KeyID: cdPolicy.KeyID, Allocation: plans[i].binding, BudgetSHA256: testDigest(cbb),
			Demand: observation.ThermalDemand{TopologyRevision: "topology-1", FacilityID: facility, DemandRevision: fmt.Sprintf("plan-%d", i), AuthorityID: cdPolicy.AuthorityID, EvidenceID: "heat-profile",
				ObservedAt: now.Add(-time.Second), ExpiresAt: longExpiry, Hosts: []observation.HostThermalDemand{{Host: plans[i].host, UpperWatts: heat}}}}
		cdb, err := observation.ThermalDemandSigningBytes(cd)
		if err != nil {
			t.Fatal(err)
		}
		pbb, err := observation.PowerBudgetSigningBytes(pb)
		if err != nil {
			t.Fatal(err)
		}
		pd := observation.PowerDemandClaim{KeyID: pdPolicy.KeyID, Allocation: plans[i].binding, BudgetSHA256: testDigest(pbb), CoolingBudgetSHA256: testDigest(cbb), CoolingDemandSHA256: testDigest(cdb),
			Demand: observation.PowerDemand{TopologyRevision: "topology-1", FacilityID: facility, DemandRevision: cd.Demand.DemandRevision, AuthorityID: pdPolicy.AuthorityID, EvidenceID: "power-profile",
				ObservedAt: now.Add(-time.Second), ExpiresAt: powerExpires, Hosts: []observation.HostPowerDemand{{Host: plans[i].host, UpperWatts: power}}}}
		pdb, err := observation.PowerDemandSigningBytes(pd)
		if err != nil {
			t.Fatal(err)
		}
		var input facilityPermitEvidenceCandidate
		input.topology = topology
		input.power = observation.SignedPowerEvidence{Budget: pb, Demand: pd, BudgetSignature: ed25519.Sign(pbKey, pbb), DemandSignature: ed25519.Sign(pdKey, pdb)}
		input.powerPolicy = observation.PowerEvidencePolicy{TopologySHA256: topologyDigest, BudgetRevision: pb.Snapshot.BudgetRevision, Budget: pbPolicy, Demand: pdPolicy}
		input.cooling = observation.SignedCoolingEvidence{Budget: coolingBudget, Demand: cd, BudgetSignature: ed25519.Sign(cbKey, cbb), DemandSignature: ed25519.Sign(cdKey, cdb)}
		input.coolingPolicy = observation.ThermalEvidencePolicy{FacilityID: facility, TopologyRevision: "topology-1", BudgetRevision: coolingBudget.Snapshot.BudgetRevision, DemandRevision: cd.Demand.DemandRevision,
			Allocation: plans[i].binding, Budget: cbPolicy, Demand: cdPolicy}
		permitEvidence[i] = input
		v, err := permitEvidence[i].verify(dbNow())
		if err != nil {
			t.Fatalf("signed fixture: %v", err)
		}
		return v
	}
	deny := func(v observation.VerifiedFacilityAssessment, want error) {
		t.Helper()
		if created, err := r.ReserveFacilityShadowCandidate(ctx, v); created || !errors.Is(err, want) {
			t.Fatalf("joint denial %t %v want %v", created, err, want)
		}
	}
	preview := func(v observation.VerifiedFacilityAssessment, verdict FacilityShadowVerdict, reason FacilityShadowReason, wantErr error) {
		t.Helper()
		got, err := r.EvaluateFacilityShadowCandidate(ctx, v)
		if got.Verdict != verdict || got.Reason != reason || !errors.Is(err, wantErr) {
			t.Fatalf("preview %+v err=%v; want %s %s %v", got, err, verdict, reason, wantErr)
		}
		if verdict == FacilityShadowUnknown {
			if got != (FacilityShadowDecision{Verdict: verdict, Reason: reason}) {
				t.Fatalf("UNKNOWN leaked unproven evidence %+v", got)
			}
		} else if got.Binding != v.Allocation() || got.Digests != v.Digests() ||
			got.FacilityID != facility || got.EvaluatedAt.IsZero() || !v.FreshAt(got.EvaluatedAt) ||
			!got.EvaluatedAt.Before(got.EvidenceExpiresAt) || got.EvidenceExpiresAt.After(v.Assessment().ExpiresAt) {
			t.Fatalf("preview lost current evidence binding %+v", got)
		}
	}
	counts := func(want int, power, heat int64) {
		t.Helper()
		var holds, joint, coolingRows, powerRows int
		var p, c int64
		if err := db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM ccp_thermal_shadow_candidate.reservations WHERE facility_id=$1),
			(SELECT count(*) FROM ccp_thermal_shadow_candidate.joint_evidence WHERE facility_id=$1),
			(SELECT count(*) FROM ccp_thermal_shadow_candidate.charges WHERE facility_id=$1),
			(SELECT count(*) FROM ccp_thermal_shadow_candidate.power_charges WHERE facility_id=$1),
			(SELECT COALESCE(sum(watts),0) FROM ccp_thermal_shadow_candidate.power_charges WHERE facility_id=$1 AND scope_kind='power-domain'),
			(SELECT COALESCE(sum(watts),0) FROM ccp_thermal_shadow_candidate.charges WHERE facility_id=$1 AND scope_kind='cdu')`, facility).Scan(&holds, &joint, &coolingRows, &powerRows, &p, &c); err != nil {
			t.Fatal(err)
		}
		if holds != want || joint != want || coolingRows != 3*want || powerRows != 3*want || p != power || c != heat {
			t.Fatalf("joint accounting holds=%d joint=%d charges=%d/%d watts=%d/%d want %d/%d/%d", holds, joint, powerRows, coolingRows, p, c, want, power, heat)
		}
	}

	heat := int64(7000)
	if mode == "cross-ledger" || mode == "signed-reservation" {
		heat = 8000
	}
	v0, v1 := sign(0, 8000, heat, longExpiry, powerBudget), sign(1, 8000, heat, longExpiry, powerBudget)
	if v0.Assessment().Outcome != observation.FacilityBudgetWithinDeclared || v1.Assessment().Outcome != observation.FacilityBudgetWithinDeclared {
		t.Fatal("concurrent demands must independently fit")
	}
	if mode == "signed-mapping" {
		checkSignedFacilityMappingGate(t, ctx, db, facility, v0)
		return
	}
	if mode == "signed-reservation" {
		if os.Getenv("CCP_FACILITY_SINGLE_WRITER_TEST") == "1" {
			d := v0.Digests()
			if _, err := db.ExecContext(ctx, `INSERT INTO ccp_thermal_shadow_candidate.facility_budgets
				(facility_id,topology_revision,budget_revision,budget_sha256,expires_at,joint_topology_sha256,power_budget_revision,power_budget_sha256,power_expires_at)
				VALUES($1,'topology-1','cooling-1',$2,$3,$4,'power-1',$5,$6)`, facility, d.CoolingBudgetSHA256, coolingBudget.Snapshot.ExpiresAt,
				d.TopologySHA256, d.PowerBudgetSHA256, powerBudget.Snapshot.ExpiresAt); err != nil {
				t.Fatal(err)
			}
			preview(v1, FacilityShadowPass, FacilityShadowFits, nil)
			if err := applyFacilityCutoverCandidate(ctx, db); err != nil {
				t.Fatal(err)
			}
			// Preview remains advisory and does not write capacity.
			preview(v1, FacilityShadowPass, FacilityShadowFits, nil)
			created, err := r.ReserveFacilityShadowCandidate(ctx, v1)
			if created || !facilityCutoverError(err, "55000", "facility shadow candidate is frozen") {
				t.Fatalf("old shadow writer not fenced: %t %v", created, err)
			}
			checkFacilityCutoverFrozenTables(t, ctx, db)
		}
		checkSignedFacilityReservation(t, ctx, db, r, facility, v0, v1, [2]facilityPermitEvidenceCandidate{permitEvidence[0], permitEvidence[1]})
		return
	}
	deny(v0, ErrThermalShadowUnproven)
	preview(v0, FacilityShadowUnknown, FacilityShadowEvidenceUnproven, ErrThermalShadowUnproven)
	preview(observation.VerifiedFacilityAssessment{}, FacilityShadowUnknown, FacilityShadowEvidenceUnproven, ErrThermalShadowUnproven)
	// Use a separately closed database handle, not the fixture connection.
	closed := openIntegrationDB(t)
	closedRepo, err := NewRepository(closed)
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := closedRepo.EvaluateFacilityShadowCandidate(ctx, v0); err == nil ||
		got != (FacilityShadowDecision{Verdict: FacilityShadowUnknown, Reason: FacilityShadowStorageFailure}) {
		t.Fatalf("storage outage preview %+v %v", got, err)
	}
	if got, err := r.InspectFacilityShadowHold(ctx, v0.Allocation().Scope, facility); !errors.Is(err, ErrFacilityShadowInspectUnproven) || !reflect.DeepEqual(got, FacilityShadowHoldStatus{}) {
		t.Fatalf("missing joint hold %+v %v", got, err)
	}
	d := v0.Digests()
	if mode == "thermal-only" {
		if _, err := db.ExecContext(ctx, `INSERT INTO ccp_thermal_shadow_candidate.facility_budgets
			(facility_id,topology_revision,budget_revision,budget_sha256,expires_at) VALUES($1,'topology-1','cooling-1',$2,$3)`, facility, d.CoolingBudgetSHA256, coolingBudget.Snapshot.ExpiresAt); err != nil {
			t.Fatal(err)
		}
		deny(v0, ErrThermalShadowUnproven)
		preview(v0, FacilityShadowUnknown, FacilityShadowEvidenceUnproven, ErrThermalShadowUnproven)
		counts(0, 0, 0)
		if created, err := r.ReserveThermalShadowCandidate(ctx, v0.CoolingEvidence()); !created || err != nil {
			t.Fatalf("legacy thermal-only hold %t %v", created, err)
		}
		legacy, err := r.InspectThermalShadowHold(ctx, v0.Allocation().Scope, facility)
		if err != nil || !legacy.Held {
			t.Fatalf("legacy hold read %+v %v", legacy, err)
		}
		if got, err := r.InspectFacilityShadowHold(ctx, v0.Allocation().Scope, facility); !errors.Is(err, ErrFacilityShadowInspectUnproven) || !reflect.DeepEqual(got, FacilityShadowHoldStatus{}) {
			t.Fatalf("thermal-only hold returned as joint %+v %v", got, err)
		}
		assertLateFacilityChargeDenied(t, ctx, db, facility, v0.Allocation().Scope.AllocationID, false)
		if got, err := r.InspectThermalShadowHold(ctx, v0.Allocation().Scope, facility); err != nil || !reflect.DeepEqual(legacy, got) {
			t.Fatalf("legacy hold after late insertion attempt %+v %v", got, err)
		}
		return
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO ccp_thermal_shadow_candidate.facility_budgets
		(facility_id,topology_revision,budget_revision,budget_sha256,expires_at,joint_topology_sha256,power_budget_revision,power_budget_sha256,power_expires_at)
		VALUES($1,'topology-1','cooling-1',$2,$3,$4,'power-1',$5,$6)`, facility, d.CoolingBudgetSHA256, coolingBudget.Snapshot.ExpiresAt,
		d.TopologySHA256, d.PowerBudgetSHA256, powerBudget.Snapshot.ExpiresAt); err != nil {
		t.Fatal(err)
	}
	if mode == "cross-ledger" {
		checkCrossLedgerNegativeControl(t, ctx, db, r, facility, v0, v1)
		return
	}
	if created, err := r.ReserveThermalShadowCandidate(ctx, v0.CoolingEvidence()); created || !errors.Is(err, ErrThermalShadowUnproven) {
		t.Fatalf("thermal-only bypass %t %v", created, err)
	}
	changed := powerBudget
	changed.Snapshot.Limits = slices.Clone(powerBudget.Snapshot.Limits)
	changed.Snapshot.Limits[0].EnvelopeWatts++
	deny(sign(0, 8000, 7000, longExpiry, changed), ErrThermalShadowUnproven)
	deny(sign(2, 30001, 1, longExpiry, powerBudget), ErrThermalShadowExceeded)
	deny(sign(2, 1, 30001, longExpiry, powerBudget), ErrThermalShadowExceeded)
	preview(sign(0, 8000, 7000, longExpiry, changed), FacilityShadowUnknown, FacilityShadowEvidenceUnproven, ErrThermalShadowUnproven)
	preview(sign(2, 30001, 1, longExpiry, powerBudget), FacilityShadowDeny, FacilityShadowDeclaredPower, nil)
	preview(sign(2, 1, 30001, longExpiry, powerBudget), FacilityShadowDeny, FacilityShadowDeclaredCooling, nil)
	preview(sign(2, 30001, 30001, longExpiry, powerBudget), FacilityShadowDeny, FacilityShadowDeclaredBoth, nil)
	preview(v0, FacilityShadowPass, FacilityShadowFits, nil)
	preview(v1, FacilityShadowPass, FacilityShadowFits, nil) // neither preview has spent capacity
	counts(0, 0, 0)
	// Prohibit even rolled-back DML: a SHARE table lock admits the read and
	// row-lock queries, but blocks INSERT/UPDATE/DELETE. An attempted write
	// would time out, not produce PASS.
	func() {
		guard, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer guard.Rollback()
		if _, err := guard.ExecContext(ctx, `LOCK TABLE
			ccp_thermal_shadow_candidate.facility_budgets, ccp_thermal_shadow_candidate.reservations,
			ccp_thermal_shadow_candidate.charges, ccp_thermal_shadow_candidate.joint_evidence,
			ccp_thermal_shadow_candidate.power_charges, public.compute_workloads,
			public.compute_operations, public.compute_allocations IN SHARE MODE`); err != nil {
			t.Fatal(err)
		}
		probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		got, err := r.EvaluateFacilityShadowCandidate(probeCtx, v0)
		if err != nil || got.Verdict != FacilityShadowPass || got.Reason != FacilityShadowFits {
			t.Fatalf("preview attempted a write or could not read: %+v %v", got, err)
		}
		if err := guard.Rollback(); err != nil {
			t.Fatal(err)
		}
	}()
	counts(0, 0, 0)

	// Roll back the complete write set. Force the exact power payload DB
	// constraint to fail after thermal inserts, too; neither side survives.
	for _, fail := range []bool{false, true} {
		v := sign(2, 1000, 1000, longExpiry, powerBudget)
		j, err := prepareJointShadow(v)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			t.Fatal(err)
		}
		if fail {
			j.evidence.DemandPayload[0] ^= 1
		}
		created, err := reserveFacilityShadowTx(ctx, tx, v.CoolingEvidence(), j)
		if (!fail && (!created || err != nil)) || (fail && (created || err == nil)) {
			_ = tx.Rollback()
			t.Fatalf("rollback mode=%t created=%t err=%v", fail, created, err)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		counts(0, 0, 0)
	}

	// A predecessor thermal-only writer (or a partial transaction) cannot
	// bypass the joint mode even at SQL commit. Exact historical fields
	// come from a verified, still-current thermal receipt.
	legacy := v0.CoolingEvidence()
	legacyJoint, err := prepareJointShadow(v0)
	if err != nil {
		t.Fatal(err)
	}
	legacyTx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Insert the thermal half only, then deliberately test the deferred
	// constraint. The receipt itself has a current authoritative binding.
	legacyA, legacyB := legacy.Assessment(), legacy.Allocation()
	legacyBudget, legacyDemand := legacy.Digests()
	payload, signature := legacy.DemandEvidence()
	thermalJSON, err := json.Marshal(legacyA.HostCharges)
	if err != nil {
		_ = legacyTx.Rollback()
		t.Fatal(err)
	}
	if _, err := legacyTx.ExecContext(ctx, `INSERT INTO ccp_thermal_shadow_candidate.reservations
		(allocation_id,tenant_id,workload_id,provider_id,generation,create_operation_id,workload_version,allocation_version,
		facility_id,topology_revision,budget_revision,budget_sha256,demand_sha256,recorded_at,evidence_expires_at,demand_payload,demand_signature,host_charges)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,pg_catalog.clock_timestamp(),$14,$15,$16,$17::jsonb)`,
		legacyB.Scope.AllocationID, legacyB.Scope.TenantID, legacyB.Scope.WorkloadID, legacyB.Scope.ProviderID, legacyB.Generation, legacyB.CreateOperationID,
		legacyB.WorkloadVersion, legacyB.AllocationVersion, facility, legacyA.TopologyRevision, legacyA.BudgetRevision, legacyBudget, legacyDemand,
		legacyJoint.assessment.ExpiresAt, payload, signature, thermalJSON); err != nil {
		_ = legacyTx.Rollback()
		t.Fatalf("thermal-only SQL fixture: %v", err)
	}
	if err := legacyTx.Commit(); err == nil || !strings.Contains(err.Error(), "joint shadow hold requires electrical evidence") {
		t.Fatalf("deferred joint guard did not reject partial commit: %v", err)
	}
	counts(0, 0, 0)

	// Inject a missing normalized electrical charge after verification.
	// Even if an erroneous writer reports success, the deferred database
	// check rejects commit against the exact persisted host manifest.
	incomplete, err := prepareJointShadow(v0)
	if err != nil {
		t.Fatal(err)
	}
	incomplete.assessment.Power.Constraints = incomplete.assessment.Power.Constraints[:2]
	incompleteTx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if created, err := reserveFacilityShadowTx(ctx, incompleteTx, v0.CoolingEvidence(), incomplete); !created || err != nil {
		_ = incompleteTx.Rollback()
		t.Fatalf("incomplete charge fixture %t %v", created, err)
	}
	if err := incompleteTx.Commit(); err == nil || !strings.Contains(err.Error(), "electrical charge manifest mismatch") {
		t.Fatalf("deferred charge guard did not reject incomplete commit: %v", err)
	}
	counts(0, 0, 0)

	// Exercise expiry of only the electrical evidence while waiting for
	// the actual facility mutex, using the database clock and observed
	// PostgreSQL lock wait (not a goroutine timing assumption).
	if mode == "power" {
		blocker, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer blocker.Rollback()
		var locked string
		var pid int
		if err := blocker.QueryRowContext(ctx, `SELECT facility_id FROM ccp_thermal_shadow_candidate.facility_budgets WHERE facility_id=$1 FOR UPDATE`, facility).Scan(&locked); err != nil {
			t.Fatal(err)
		}
		if err := blocker.QueryRowContext(ctx, `SELECT pg_catalog.pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		short := sign(3, 1000, 1000, dbNow().Add(4*time.Second), powerBudget)
		waited := make(chan error, 1)
		previewWaited := make(chan error, 1)
		go func() {
			got, err := r.EvaluateFacilityShadowCandidate(ctx, short)
			if got != (FacilityShadowDecision{Verdict: FacilityShadowUnknown, Reason: FacilityShadowEvidenceUnproven}) || !errors.Is(err, ErrThermalShadowUnproven) {
				previewWaited <- fmt.Errorf("expired preview %+v %v", got, err)
				return
			}
			previewWaited <- nil
		}()
		go func() {
			created, err := r.ReserveFacilityShadowCandidate(ctx, short)
			if created {
				err = errors.New("unexpected committed short hold")
			}
			waited <- err
		}()
		for {
			var blocked bool
			if err := db.QueryRowContext(ctx, `SELECT count(*) >= 2 AND COALESCE(bool_or($1=ANY(pg_catalog.pg_blocking_pids(a.pid))),false)
				FROM pg_catalog.pg_stat_activity a
				WHERE a.wait_event_type='Lock'
				AND a.query LIKE '%FROM ccp_thermal_shadow_candidate.facility_budgets%'`, pid).Scan(&blocked); err != nil {
				t.Fatal(err)
			}
			if !dbNow().Before(short.Assessment().ExpiresAt) {
				t.Fatal("did not observe lock wait while power evidence was fresh")
			}
			if blocked {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, err := db.ExecContext(ctx, "SELECT pg_catalog.pg_sleep(GREATEST(0,EXTRACT(EPOCH FROM ($1::timestamptz-pg_catalog.clock_timestamp())))+0.05)", short.Assessment().ExpiresAt); err != nil {
			t.Fatal(err)
		}
		if err := blocker.Commit(); err != nil {
			t.Fatal(err)
		}
		if err := <-waited; !errors.Is(err, ErrThermalShadowUnproven) {
			t.Fatalf("expired joint receipt after lock wait: %v", err)
		}
		if err := <-previewWaited; err != nil {
			t.Fatal(err)
		}
		counts(0, 0, 0)
	}

	// Independent tenant transactions share a physical feed and CDU.
	type result struct {
		idx     int
		created bool
		err     error
	}
	start, results := make(chan struct{}), make(chan result, 2)
	for i, v := range []observation.VerifiedFacilityAssessment{v0, v1} {
		go func() {
			<-start
			created, err := r.ReserveFacilityShadowCandidate(ctx, v)
			results <- result{i, created, err}
		}()
	}
	close(start)
	winner, loser := -1, -1
	for range 2 {
		got := <-results
		if got.created && got.err == nil {
			winner = got.idx
		} else if !got.created && errors.Is(got.err, ErrThermalShadowExceeded) {
			loser = got.idx
		} else {
			t.Fatalf("concurrent result %+v", got)
		}
	}
	if winner < 0 || loser < 0 || winner == loser {
		t.Fatalf("winner=%d loser=%d", winner, loser)
	}
	counts(1, 8000, 7000)
	win := []observation.VerifiedFacilityAssessment{v0, v1}[winner]
	lose := []observation.VerifiedFacilityAssessment{v0, v1}[loser]
	preview(win, FacilityShadowPass, FacilityShadowExactHold, nil)
	heldReason := FacilityShadowHeldPower
	if mode == "cooling" {
		heldReason = FacilityShadowHeldCooling
	}
	preview(lose, FacilityShadowDeny, heldReason, nil)
	preview(sign(winner, 7000, 7000, longExpiry, powerBudget), FacilityShadowUnknown, FacilityShadowEvidenceConflict, ErrIdempotencyConflict)
	counts(1, 8000, 7000)
	assertFacilityShadowRead(t, ctx, r, facility, win, false, false, operation.Pending)
	checkFacilityShadowInspectFaults(t, ctx, db, r, facility, win)
	assertLateFacilityChargeDenied(t, ctx, db, facility, win.Allocation().Scope.AllocationID, true)
	assertFacilityShadowRead(t, ctx, r, facility, win, false, false, operation.Pending)
	counts(1, 8000, 7000)
	before, err := r.InspectThermalShadowHold(ctx, plans[winner].binding.Scope, facility)
	if err != nil || !before.Held || before.EvidenceExpired || !reflect.DeepEqual(before.HostCharges, win.Assessment().Cooling.HostCharges) {
		t.Fatalf("existing thermal projection %+v %v", before, err)
	}
	if created, err := r.ReserveFacilityShadowCandidate(ctx, win); created || err != nil {
		t.Fatalf("exact replay %t %v", created, err)
	}
	after, err := r.InspectThermalShadowHold(ctx, plans[winner].binding.Scope, facility)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("replay changed hold %+v %v", after, err)
	}
	deny(sign(winner, 7000, 7000, longExpiry, powerBudget), ErrIdempotencyConflict)
	counts(1, 8000, 7000)
	op, err := r.GetOperation(ctx, plans[winner].binding.Scope.TenantID, plans[winner].binding.CreateOperationID)
	if err != nil || op.Status != operation.Pending || op.Version != 1 || op.FenceToken != 0 {
		t.Fatalf("shadow mutated CREATE %+v %v", op, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE ccp_thermal_shadow_candidate.facility_budgets SET power_expires_at=NULL, power_budget_revision=NULL, power_budget_sha256=NULL, joint_topology_sha256=NULL WHERE facility_id=$1`, facility); err == nil {
		t.Fatal("joint facility mode change allowed")
	}
	if _, err := db.ExecContext(ctx, `UPDATE ccp_thermal_shadow_candidate.power_charges SET watts=1 WHERE allocation_id=$1`, plans[winner].binding.Scope.AllocationID); err == nil {
		t.Fatal("power charge rewrite allowed")
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM ccp_thermal_shadow_candidate.joint_evidence WHERE allocation_id=$1`, plans[winner].binding.Scope.AllocationID); err == nil {
		t.Fatal("joint evidence deletion allowed")
	}

	// Exhaust the binding constraint exactly. Only power evidence expires;
	// both sets of durable charges remain, and the joint replay is denied.
	fill := sign(loser, 4000, 3500, dbNow().Add(3*time.Second), powerBudget)
	if created, err := r.ReserveFacilityShadowCandidate(ctx, fill); !created || err != nil {
		t.Fatalf("exact remainder %t %v", created, err)
	}
	counts(2, 12000, 10500)
	var expires time.Time
	if err := db.QueryRowContext(ctx, `SELECT evidence_expires_at FROM ccp_thermal_shadow_candidate.reservations WHERE allocation_id=$1`, plans[loser].binding.Scope.AllocationID).Scan(&expires); err != nil || !expires.Equal(fill.Assessment().ExpiresAt.Truncate(time.Microsecond)) {
		t.Fatalf("earliest expiry %v %v", expires, err)
	}
	if _, err := db.ExecContext(ctx, "SELECT pg_catalog.pg_sleep(GREATEST(0,EXTRACT(EPOCH FROM ($1::timestamptz-pg_catalog.clock_timestamp())))+0.05)", expires); err != nil {
		t.Fatal(err)
	}
	deny(fill, ErrThermalShadowUnproven)
	preview(fill, FacilityShadowUnknown, FacilityShadowEvidenceUnproven, ErrThermalShadowUnproven)
	assertFacilityShadowRead(t, ctx, r, facility, fill, true, false, operation.Pending)
	// A valid existing CREATE lease advances lifecycle, but does not
	// release either reservation. Read-back remains historical only.
	bodyWinner := plans[winner].binding
	leased, err := r.ClaimOperation(ctx, bodyWinner.Scope.TenantID, bodyWinner.CreateOperationID, bodyWinner.CreateVersion, "joint-inspect-worker", time.Minute)
	if err != nil || leased.Status != operation.Leased {
		t.Fatalf("advance held CREATE %+v %v", leased, err)
	}
	assertFacilityShadowRead(t, ctx, r, facility, win, false, true, operation.Leased)
	deny(sign(2, 1, 1, longExpiry, powerBudget), ErrThermalShadowExceeded)
	preview(sign(2, 1, 1, longExpiry, powerBudget), FacilityShadowDeny, heldReason, nil) // expired holds still count
	counts(2, 12000, 10500)

	stale := sign(3, 1, 1, longExpiry, powerBudget)
	body := plans[3].binding
	claimed, err := r.ClaimOperation(ctx, body.Scope.TenantID, body.CreateOperationID, body.CreateVersion, "joint-shadow-worker", time.Minute)
	if err != nil || claimed.Status != operation.Leased {
		t.Fatalf("lease %+v %v", claimed, err)
	}
	deny(stale, ErrThermalShadowUnproven)
	preview(stale, FacilityShadowUnknown, FacilityShadowEvidenceUnproven, ErrThermalShadowUnproven)
	preview(win, FacilityShadowUnknown, FacilityShadowEvidenceUnproven, ErrThermalShadowUnproven)
	counts(2, 12000, 10500)
}

// A valid, committed allocation cannot grow its normalized charge manifests
// by inserting a previously unused scope. Check commit, not only INSERT.
func assertLateFacilityChargeDenied(t *testing.T, ctx context.Context, db *sql.DB, facility, allocation string, joint bool) {
	t.Helper()
	type chargeCase struct{ dimension, query string }
	cases := []chargeCase{
		{"cooling", `INSERT INTO ccp_thermal_shadow_candidate.charges
			(allocation_id,facility_id,scope_kind,domain_id,source_id,cdu_id,watts)
			VALUES($1,$2,'cooling-domain','late-domain','','',1)`},
	}
	if joint {
		cases = append(cases, chargeCase{"electrical", `INSERT INTO ccp_thermal_shadow_candidate.power_charges
			(allocation_id,facility_id,scope_kind,scope_id,watts)
			VALUES($1,$2,'power-domain','late-domain',1)`})
	}
	for _, c := range cases {
		t.Run("late-"+c.dimension, func(t *testing.T) {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.ExecContext(ctx, c.query, allocation, facility); err != nil {
				_ = tx.Rollback()
				t.Fatalf("late %s fixture insert: %v", c.dimension, err)
			}
			err = tx.Commit()
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" || !strings.Contains(pgErr.Message, c.dimension+" charge manifest mismatch") {
				t.Fatalf("late %s charge commit must fail the manifest constraint: %v", c.dimension, err)
			}
		})
	}
}

// TestFacilityCrossLedgerNegativeControlPostgres deliberately demonstrates
// independent candidate accounting. The fixture mapping is NOT a production
// topology authority. Do not interpret this PASS as unified capacity safety.
func TestFacilityCrossLedgerNegativeControlPostgres(t *testing.T) {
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
	checkFacilityShadowReservation(t, db, r, "cross-ledger")
}

func checkCrossLedgerNegativeControl(t *testing.T, ctx context.Context, db *sql.DB, r *Repository, facilityID string, a, b observation.VerifiedFacilityAssessment) {
	t.Helper()
	// Explicit fixture-only mapping: same feed and CDU in both candidate
	// schemas. Global IDs are unique to this synthetic facility.
	power := facilityDemand{Domain: capacityfacility.Domain{ID: facilityID + "-shared-feed", Kind: capacityfacility.Power}, Revision: 1, Watts: 8000}
	cooling := facilityDemand{Domain: capacityfacility.Domain{ID: facilityID + "-shared-cdu", Kind: capacityfacility.Cooling}, Revision: 1, Watts: 8000}
	binding := a.Allocation()
	scope := binding.Scope
	if scope.TenantID == b.Allocation().Scope.TenantID {
		t.Fatal("negative control requires distinct tenants")
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []facilityDemand{power, cooling} {
		exec(`INSERT INTO public.compute_facility_capacity_domains
			(domain_id,kind,revision,rated_watts,qualified_watts,operational_watts,safety_margin_watts,
			 unmanaged_watts,actual_managed_watts,evidence_digest,valid_until,telemetry_mode,
			 qualification_state,qualification_evidence_type,qualification_revision,qualification_evidence_digest,qualification_valid_until)
			VALUES($1,$2,1,12000,12000,12000,0,0,0,'sha256:' || repeat('a',64),clock_timestamp()+interval '10 minutes','FIXTURE',
			 'QUALIFIED','REAL',1,'sha256:' || repeat('b',64),clock_timestamp()+interval '10 minutes')`, d.Domain.ID, d.Domain.Kind)
	}
	host := "cross-host-" + randomSuffix(t)
	exec(`INSERT INTO public.compute_host_identity_bindings (host_id,provider_id,cluster_scope,node_uid,subject)
		SELECT $1,provider_id,cluster_scope,$3,$4 FROM public.compute_providers WHERE provider_id=$2`,
		host, scope.ProviderID, "node-"+randomSuffix(t), "spiffe://ccp.example/host/"+host)
	hosts, err := json.Marshal([]facilityTopologyHost{{HostID: host, RackID: "fixture-rack", Domains: []facilityTopologyDomain{
		{ID: power.Domain.ID, Kind: power.Domain.Kind},
		{ID: cooling.Domain.ID, Kind: cooling.Domain.Kind},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO public.compute_facility_placement_envelopes
		(allocation_id,workload_id,tenant_id,provider_id,pool_id,desired_generation,create_operation_id,request_digest,
		 topology_revision,evidence_digest,valid_until,state,power_watts,cooling_watts,hosts)
		SELECT $1,workload_id,tenant_id,$2,$3,desired_generation,$4,request_digest,
		 1,'sha256:' || repeat('e',64),clock_timestamp()+interval '10 minutes','ACTIVE',8000,8000,$5::jsonb
		FROM public.compute_workloads WHERE workload_id=$6 AND tenant_id=$7`,
		scope.AllocationID, scope.ProviderID, scope.PoolID, binding.CreateOperationID, string(hosts), scope.WorkloadID, scope.TenantID)
	req := facilityReserveRequest{
		TenantID: scope.TenantID, ProjectID: scope.ProjectID, WorkloadID: scope.WorkloadID,
		AllocationID: scope.AllocationID, ProviderID: scope.ProviderID, PoolID: scope.PoolID,
		Generation: int64(binding.Generation), Demands: []facilityDemand{power, cooling},
	}
	if err := db.QueryRowContext(ctx, `SELECT owner_service,owner_resource_type,owner_resource_id FROM public.compute_workloads
		WHERE tenant_id=$1 AND workload_id=$2`, scope.TenantID, scope.WorkloadID).Scan(&req.Service, &req.ResourceType, &req.ResourceID); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	type result struct {
		created bool
		err     error
	}
	globalResult, shadowResult := make(chan result, 1), make(chan result, 1)
	go func() {
		<-start
		created, err := r.reserveFacilityCandidate(ctx, req)
		globalResult <- result{created, err}
	}()
	go func() {
		<-start
		created, err := r.ReserveFacilityShadowCandidate(ctx, b)
		shadowResult <- result{created, err}
	}()
	close(start)
	global, shadow := <-globalResult, <-shadowResult
	if !global.created || global.err != nil || !shadow.created || shadow.err != nil {
		t.Fatalf("independent accounting not reproduced: global=%+v shadow=%+v", global, shadow)
	}
	for _, d := range []facilityDemand{power, cooling} {
		var watts int64
		if err := db.QueryRowContext(ctx, `SELECT COALESCE(sum(watts),0)::bigint FROM public.compute_facility_capacity_reservations
			WHERE domain_id=$1 AND kind=$2`, d.Domain.ID, d.Domain.Kind).Scan(&watts); err != nil || watts != 8000 {
			t.Fatalf("global charge=%d err=%v", watts, err)
		}
	}
	var shadowPower, shadowCooling int64
	if err := db.QueryRowContext(ctx, `SELECT
		(SELECT COALESCE(sum(watts),0)::bigint FROM ccp_thermal_shadow_candidate.power_charges WHERE facility_id=$1 AND scope_kind='power-domain'),
		(SELECT COALESCE(sum(watts),0)::bigint FROM ccp_thermal_shadow_candidate.charges WHERE facility_id=$1 AND scope_kind='cdu')`, facilityID).Scan(&shadowPower, &shadowCooling); err != nil || shadowPower != 8000 || shadowCooling != 8000 {
		t.Fatalf("shadow charges=%d/%d err=%v", shadowPower, shadowCooling, err)
	}
	if err := applyFacilityCutoverCandidate(ctx, db); !facilityCutoverError(err, "23514", "facility cutover requires empty accounting ledgers") {
		t.Fatalf("populated ledger cutover was not refused: %v", err)
	}
	var globalRows, shadowRows int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM public.compute_facility_capacity_reservations WHERE allocation_id=$1),
		(SELECT count(*) FROM ccp_thermal_shadow_candidate.reservations WHERE allocation_id=$2)`, a.Allocation().Scope.AllocationID, b.Allocation().Scope.AllocationID).Scan(&globalRows, &shadowRows); err != nil || globalRows != 2 || shadowRows != 1 {
		t.Fatalf("cutover refusal changed accounting: %d/%d %v", globalRows, shadowRows, err)
	}
	t.Log("facility_cutover_populated=PASS postgres=real cutover=denied accounting=preserved production=false")
	checkFacilityLedgerReconciliationInventoryCandidate(t, ctx, db, facilityID, a.Allocation().Scope.AllocationID, b.Allocation().Scope.AllocationID)
	checkFacilityMappedReconciliationCandidate(t, ctx, db, facilityID, b)
	t.Log("facility_cross_ledger_negative_control=REPRODUCED postgres=real effective_budget=12000 independent_global=8000 independent_shadow=8000 combined=16000 unified_capacity=false production=false")
}

// TestSignedFacilityMappingGateCandidatePostgres uses the same signed fixture
// as the shadow negative control but creates no accounting entries.
func TestSignedFacilityMappingGateCandidatePostgres(t *testing.T) {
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
	checkFacilityShadowReservation(t, db, r, "signed-mapping")
}

func checkSignedFacilityMappingGate(t *testing.T, ctx context.Context, db *sql.DB, facilityID string, v observation.VerifiedFacilityAssessment) {
	t.Helper()
	pin := capacityfacility.MappingPin{FacilityID: facilityID, TopologyRevision: "topology-1", TopologyDigest: v.Digests().TopologySHA256}
	rows := []capacityfacility.MappingEntry{
		{Scope: capacityfacility.ConstraintScope{Kind: capacityfacility.Power, Scope: capacityfacility.ScopeFacility}, Domain: capacityfacility.Domain{ID: facilityID + "-power", Kind: capacityfacility.Power}},
		{Scope: capacityfacility.ConstraintScope{Kind: capacityfacility.Power, Scope: capacityfacility.ScopeRack, ID: "rack-0"}, Domain: capacityfacility.Domain{ID: facilityID + "-rack", Kind: capacityfacility.Power}},
		{Scope: capacityfacility.ConstraintScope{Kind: capacityfacility.Power, Scope: capacityfacility.ScopePowerDomain, ID: "shared-feed"}, Domain: capacityfacility.Domain{ID: facilityID + "-feed", Kind: capacityfacility.Power}},
		{Scope: capacityfacility.ConstraintScope{Kind: capacityfacility.Cooling, Scope: capacityfacility.ScopeFacility}, Domain: capacityfacility.Domain{ID: facilityID + "-cooling", Kind: capacityfacility.Cooling}},
		{Scope: capacityfacility.ConstraintScope{Kind: capacityfacility.Cooling, Scope: capacityfacility.ScopeCoolingDomain, ID: "domain-0"}, Domain: capacityfacility.Domain{ID: facilityID + "-loop", Kind: capacityfacility.Cooling}},
		{Scope: capacityfacility.ConstraintScope{Kind: capacityfacility.Cooling, Scope: capacityfacility.ScopeCDU, ID: "shared", SourceID: "shared-source"}, Domain: capacityfacility.Domain{ID: facilityID + "-cdu", Kind: capacityfacility.Cooling}},
	}
	m, err := capacityfacility.NewCanonicalMapping(pin, rows)
	if err != nil {
		t.Fatal(err)
	}
	b := v.Allocation()
	p := facilityReserveRequest{
		TenantID: b.Scope.TenantID, ProjectID: b.Scope.ProjectID, WorkloadID: b.Scope.WorkloadID,
		AllocationID: b.Scope.AllocationID, ProviderID: b.Scope.ProviderID, PoolID: b.Scope.PoolID,
		Generation: b.Generation,
	}
	if err := db.QueryRowContext(ctx, `SELECT owner_service,owner_resource_type,owner_resource_id FROM public.compute_workloads
		WHERE tenant_id=$1 AND workload_id=$2`, p.TenantID, p.WorkloadID).Scan(&p.Service, &p.ResourceType, &p.ResourceID); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		p.Demands = append(p.Demands, facilityDemand{Domain: row.Domain, Revision: 1, Watts: 8000})
	}
	check := func(req facilityReserveRequest, mapping *capacityfacility.CanonicalMapping, want bool) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		receipt, err := lockSignedFacilityMappingCandidate(ctx, tx, req, v, mapping)
		if want {
			if err != nil || receipt.digest != m.Digest() {
				t.Fatalf("approved signed roster rejected: %+v %v", receipt, err)
			}
		} else if receipt != (facilityMappingApprovalReceipt{}) || !errors.Is(err, errFacilityFence) {
			t.Fatalf("unproven signed roster accepted: %+v %v", receipt, err)
		}
	}
	check(p, m, false)
	if _, err := db.ExecContext(ctx, `INSERT INTO public.compute_facility_mapping_approvals
		(facility_id,topology_revision,topology_digest,mapping_digest,authority_id,approval_evidence_digest,valid_until)
		VALUES($1,$2,$3,$4,'fixture-reviewer','sha256:' || repeat('b',64),clock_timestamp()+interval '10 minutes')`,
		pin.FacilityID, pin.TopologyRevision, pin.TopologyDigest, m.Digest()); err != nil {
		t.Fatal(err)
	}
	check(p, m, true)
	// Pre-placement accounting reserves the full independently signed
	// workload bound on every possible domain of its own kind.
	exact := p
	exact.Demands = slices.Clone(p.Demands)
	for i := range exact.Demands {
		if exact.Demands[i].Domain.Kind == capacityfacility.Cooling {
			exact.Demands[i].Watts = 7000
		}
	}
	check(exact, m, true)
	for i := range exact.Demands {
		under := exact
		under.Demands = slices.Clone(exact.Demands)
		under.Demands[i].Watts--
		check(under, m, false)
	}
	higher := exact
	higher.Demands = slices.Clone(exact.Demands)
	for i := range higher.Demands {
		higher.Demands[i].Watts++
	}
	check(higher, m, true)

	// The signed host must match the enrolled node and the exact locked
	// placement envelope, not merely the same union of capacity domains.
	host := v.Assessment().Cooling.HostCharges[0].Host
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO public.compute_host_identity_bindings (host_id,provider_id,cluster_scope,node_uid,subject)
		VALUES($1,$2,$3,$4,$5)`, host.HostID, host.ProviderID, host.ClusterScope, host.NodeUID, "spiffe://ccp.example/host/"+host.HostID)
	otherHost := "coverage-extra-" + randomSuffix(t)
	exec(`INSERT INTO public.compute_host_identity_bindings (host_id,provider_id,cluster_scope,node_uid,subject)
		VALUES($1,$2,$3,$4,$5)`, otherHost, host.ProviderID, host.ClusterScope, "node-"+randomSuffix(t), "spiffe://ccp.example/host/"+otherHost)
	manifestHost := facilityTopologyHost{HostID: host.HostID, RackID: "rack-0"}
	for _, row := range rows {
		manifestHost.Domains = append(manifestHost.Domains, facilityTopologyDomain{ID: row.Domain.ID, Kind: row.Domain.Kind})
	}
	encodeHosts := func(hosts []facilityTopologyHost) string {
		t.Helper()
		raw, err := json.Marshal(hosts)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	checkCoverage := func(want bool) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		_, err = lockSignedFacilityPlacementCandidate(ctx, tx, exact, v, m)
		if want && err != nil || !want && !errors.Is(err, errFacilityFence) {
			t.Fatalf("signed placement coverage want=%t err=%v", want, err)
		}
	}
	checkCoverage(false)
	exec(`INSERT INTO public.compute_facility_placement_envelopes
		(allocation_id,workload_id,tenant_id,provider_id,pool_id,desired_generation,create_operation_id,request_digest,
		 topology_revision,evidence_digest,valid_until,state,power_watts,cooling_watts,hosts)
		SELECT $1,workload_id,tenant_id,$2,$3,desired_generation,$4,request_digest,
		 1,'sha256:' || repeat('e',64),clock_timestamp()+interval '10 minutes','ACTIVE',8000,7000,$5::jsonb
		FROM public.compute_workloads WHERE workload_id=$6 AND tenant_id=$7`,
		p.AllocationID, p.ProviderID, p.PoolID, b.CreateOperationID, encodeHosts([]facilityTopologyHost{manifestHost}), p.WorkloadID, p.TenantID)
	checkCoverage(true)
	changedHost := manifestHost
	changedHost.HostID = otherHost
	exec(`UPDATE public.compute_facility_placement_envelopes SET hosts=$2::jsonb WHERE allocation_id=$1`,
		p.AllocationID, encodeHosts([]facilityTopologyHost{manifestHost, changedHost}))
	checkCoverage(false)
	exec(`UPDATE public.compute_facility_placement_envelopes SET hosts=$2::jsonb WHERE allocation_id=$1`,
		p.AllocationID, encodeHosts([]facilityTopologyHost{changedHost}))
	checkCoverage(false)
	changedHost = manifestHost
	changedHost.RackID = "wrong-rack"
	exec(`UPDATE public.compute_facility_placement_envelopes SET hosts=$2::jsonb WHERE allocation_id=$1`,
		p.AllocationID, encodeHosts([]facilityTopologyHost{changedHost}))
	checkCoverage(false)
	changedHost = manifestHost
	changedHost.Domains = slices.Clone(manifestHost.Domains[1:])
	exec(`UPDATE public.compute_facility_placement_envelopes SET hosts=$2::jsonb WHERE allocation_id=$1`,
		p.AllocationID, encodeHosts([]facilityTopologyHost{changedHost}))
	checkCoverage(false)
	exec(`UPDATE public.compute_facility_placement_envelopes SET hosts=$2::jsonb,valid_until=clock_timestamp()-interval '1 second' WHERE allocation_id=$1`,
		p.AllocationID, encodeHosts([]facilityTopologyHost{manifestHost}))
	checkCoverage(false)
	// Verify current durable versions and operation digests under the global
	// lock order, rather than trusting the immutable signed read-side binding.
	for _, change := range []func(*observation.ThermalAllocationBinding){
		func(b *observation.ThermalAllocationBinding) { b.WorkloadVersion++ },
		func(b *observation.ThermalAllocationBinding) { b.AllocationVersion++ },
		func(b *observation.ThermalAllocationBinding) { b.CreateVersion++ },
		func(b *observation.ThermalAllocationBinding) { b.CreateOperationID += "-foreign" },
		func(b *observation.ThermalAllocationBinding) {
			b.WorkloadRequestDigest = "sha256:" + strings.Repeat("a", 64)
		},
		func(b *observation.ThermalAllocationBinding) {
			b.CreateRequestDigest = "sha256:" + strings.Repeat("b", 64)
		},
	} {
		stale := b
		change(&stale)
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		err = lockSignedFacilityCurrentBindingCandidate(ctx, tx, p, stale)
		_ = tx.Rollback()
		if !errors.Is(err, errFacilityFence) {
			t.Fatalf("stale current binding accepted: %+v %v", stale, err)
		}
	}
	for i := range p.Demands {
		partial := p
		partial.Demands = append([]facilityDemand{}, p.Demands[:i]...)
		partial.Demands = append(partial.Demands, p.Demands[i+1:]...)
		check(partial, m, false)
	}
	foreign := p
	foreign.TenantID += "-foreign"
	check(foreign, m, false)
	foreign = p
	foreign.AllocationID += "-foreign"
	check(foreign, m, false)
	foreign = p
	foreign.Generation++
	check(foreign, m, false)
	rows[0].Domain.ID += "-substituted"
	substitute, err := capacityfacility.NewCanonicalMapping(pin, rows)
	if err != nil {
		t.Fatal(err)
	}
	check(p, substitute, false)
	var globalRows, shadowRows int
	if err := db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM public.compute_facility_capacity_reservations WHERE allocation_id=$1),
		(SELECT count(*) FROM ccp_thermal_shadow_candidate.reservations WHERE allocation_id=$1)`, p.AllocationID).Scan(&globalRows, &shadowRows); err != nil || globalRows != 0 || shadowRows != 0 {
		t.Fatalf("identity gate wrote capacity: %d/%d %v", globalRows, shadowRows, err)
	}
	t.Log("facility_signed_mapping_gate=PASS postgres=real signed_roster=exact omission=denied foreign_scope=denied substitution=denied no_write=true production=false")
	t.Log("facility_signed_current_binding=PASS postgres=real workload_version=exact allocation_version=exact accepted_create=exact request_digests=exact production=false")
	t.Log("facility_signed_watt_floor=PASS postgres=real power=8000 cooling=7000 each_domain_underflow=denied conservative_overreserve=allowed no_write=true production=false")
	t.Log("facility_signed_placement_coverage=PASS postgres=real missing=denied extra_host=denied substituted_host=denied wrong_rack=denied missing_domain=denied expired=denied no_write=true production=false")
}
