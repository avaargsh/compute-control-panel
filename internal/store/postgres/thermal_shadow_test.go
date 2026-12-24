package postgres

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
	"github.com/avaargsh/compute-control-panel/internal/observation"
	"github.com/avaargsh/compute-control-panel/internal/operation"
)

func TestThermalShadowRejectsZeroReceipt(t *testing.T) {
	if created, err := reserveThermalShadowTx(context.Background(), nil, observation.VerifiedThermalAssessment{}); created || !errors.Is(err, ErrThermalShadowUnproven) {
		t.Fatalf("zero receipt: %t %v", created, err)
	}
}

// This test deliberately spans concurrent real database connections. The
// candidate DDL is installed only by the opt-in disposable CI step, not the
// ordinary migration runner. It never creates or dispatches provider jobs.
func TestThermalShadowReservationPostgres(t *testing.T) {
	if os.Getenv("CCP_THERMAL_SHADOW_DB_TEST") != "1" {
		t.Skip("requires installed candidate schema in disposable database")
	}
	db := openIntegrationDB(t)
	r, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	type hostPlan struct {
		binding observation.ThermalAllocationBinding
		host    hostidentity.ObservationScope
		extra   hostidentity.ObservationScope
	}
	plans := make([]hostPlan, 5)
	facility := "thermal-" + randomSuffix(t)
	routes := make([]observation.FacilityHostRoute, 0, 2*len(plans))
	limits := []observation.ThermalBudgetLimit{
		{Scope: observation.ThermalConstraintScope{Kind: observation.ThermalConstraintFacility}, EnvelopeWatts: 100000},
		{Scope: observation.ThermalConstraintScope{Kind: observation.ThermalConstraintCDU, SourceID: "shared-source", CDUID: "shared"}, EnvelopeWatts: 20000, CommittedWatts: 8000},
	}
	domains := make([]string, 0, len(plans))
	for i := range plans {
		p := registeredAcceptanceFixture(t, r, ctx, "tenant-shadow-"+randomSuffix(t), "wk-"+randomSuffix(t), "op-"+randomSuffix(t), "ev-"+randomSuffix(t))
		accepted, created, err := r.AcceptWorkload(ctx, p)
		if err != nil || !created {
			t.Fatalf("accept fixture %t %v", created, err)
		}
		scope := observation.ThermalAllocationScope{TenantID: accepted.Workload.TenantID, ProjectID: accepted.Workload.ProjectID, WorkloadID: accepted.Workload.WorkloadID, AllocationID: accepted.Allocation.AllocationID, ProviderID: accepted.Allocation.ProviderID, PoolID: accepted.Allocation.PoolID}
		binding, err := r.ReadThermalAllocationCandidate(ctx, scope)
		if err != nil {
			t.Fatal(err)
		}
		host := hostidentity.ObservationScope{TenantID: scope.TenantID, ProviderID: scope.ProviderID, HostID: fmt.Sprintf("host-%d", i), ClusterScope: "cluster-a", NodeUID: fmt.Sprintf("node-%d", i)}
		extra := host
		extra.HostID += "-extra"
		extra.NodeUID += "-extra"
		plans[i] = hostPlan{binding, host, extra}
		domain := fmt.Sprintf("domain-%d", i)
		domains = append(domains, domain)
		// Constructors only: intentionally unusable HTTPS destinations. No
		// facility network access or physical claim is exercised.
		reader, err := observation.NewRedfishReader(observation.RedfishConfig{Endpoint: fmt.Sprintf("https://bmc-%d.example.invalid", i), SourceID: fmt.Sprintf("bmc-%d", i), ChassisID: "1", Roots: x509.NewCertPool(), Username: "fixture", Password: "fixture", TTL: time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		routes = append(routes, observation.FacilityHostRoute{Host: host, FacilityID: facility, RackID: fmt.Sprintf("rack-%d", i), PowerDomainIDs: []string{"power"}, CoolingDomainIDs: []string{domain}, Redfish: reader})
		extraReader, err := observation.NewRedfishReader(observation.RedfishConfig{Endpoint: fmt.Sprintf("https://bmc-extra-%d.example.invalid", i), SourceID: fmt.Sprintf("bmc-extra-%d", i), ChassisID: "1", Roots: x509.NewCertPool(), Username: "fixture", Password: "fixture", TTL: time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		routes = append(routes, observation.FacilityHostRoute{Host: extra, FacilityID: facility, RackID: fmt.Sprintf("rack-%d-extra", i), PowerDomainIDs: []string{"power"}, CoolingDomainIDs: []string{domain}, Redfish: extraReader})
		limits = append(limits, observation.ThermalBudgetLimit{Scope: observation.ThermalConstraintScope{Kind: observation.ThermalConstraintDomain, DomainID: domain}, EnvelopeWatts: 20000})
	}
	cdu, err := observation.NewCDURedfishReader(observation.CDURedfishConfig{Endpoint: "https://shared-cdu.example.invalid", SourceID: "shared-source", CDUID: "shared", Roots: x509.NewCertPool(), Username: "fixture", Password: "fixture", TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	topology, err := observation.NewFacilityTopology("topology-1", routes, []observation.FacilityCDURoute{{FacilityID: facility, CoolingDomainIDs: domains, Redfish: cdu}})
	if err != nil {
		t.Fatal(err)
	}
	bPub, bPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dPub, dPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dbNow := func() time.Time {
		t.Helper()
		var now time.Time
		if err := db.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
			t.Fatal(err)
		}
		return now
	}
	now := dbNow()
	budget := observation.ThermalBudgetClaim{KeyID: "facility-key", Snapshot: observation.ThermalBudgetSnapshot{
		TopologyRevision: "topology-1", FacilityID: facility, BudgetRevision: "budget-1", AuthorityID: "facility-owner", EvidenceID: "budget-evidence",
		ObservedAt: now.Add(-time.Second), ExpiresAt: now.Add(5 * time.Minute), Limits: limits}}
	sign := func(i int, watts int64, expires time.Time, b observation.ThermalBudgetClaim) observation.VerifiedThermalAssessment {
		t.Helper()
		verifiedAt := dbNow()
		bb, err := observation.ThermalBudgetSigningBytes(b)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(bb)
		hosts := []observation.HostThermalDemand{{Host: plans[i].host, UpperWatts: watts}}
		if watts > 1 {
			hosts[0].UpperWatts = watts / 2
			hosts = append(hosts, observation.HostThermalDemand{Host: plans[i].extra, UpperWatts: watts - watts/2})
		}
		d := observation.ThermalDemandClaim{KeyID: "demand-key", Allocation: plans[i].binding, BudgetSHA256: "sha256:" + hex.EncodeToString(sum[:]), Demand: observation.ThermalDemand{
			TopologyRevision: "topology-1", FacilityID: facility, DemandRevision: fmt.Sprintf("demand-%d", i), AuthorityID: "profile-owner", EvidenceID: fmt.Sprintf("profile-%d", i),
			ObservedAt: now.Add(-time.Second), ExpiresAt: expires, Hosts: hosts}}
		dbb, err := observation.ThermalDemandSigningBytes(d)
		if err != nil {
			t.Fatal(err)
		}
		p := observation.ThermalEvidencePolicy{FacilityID: facility, TopologyRevision: "topology-1", BudgetRevision: b.Snapshot.BudgetRevision, DemandRevision: d.Demand.DemandRevision, Allocation: plans[i].binding,
			Budget: observation.ThermalSignerPolicy{AuthorityID: b.Snapshot.AuthorityID, KeyID: b.KeyID, PublicKey: bPub, ValidFrom: now.Add(-time.Minute), ValidUntil: now.Add(5 * time.Minute), MaxAge: 5 * time.Minute},
			Demand: observation.ThermalSignerPolicy{AuthorityID: d.Demand.AuthorityID, KeyID: d.KeyID, PublicKey: dPub, ValidFrom: now.Add(-time.Minute), ValidUntil: now.Add(5 * time.Minute), MaxAge: 5 * time.Minute}}
		v, err := topology.AssessSignedThermalBudget(verifiedAt, b, ed25519.Sign(bPriv, bb), d, ed25519.Sign(dPriv, dbb), p)
		if err != nil || v.Assessment().Outcome != observation.ThermalBudgetWithinDeclared {
			t.Fatalf("sign fixture: %+v %v", v.Assessment(), err)
		}
		return v
	}
	longExpiry := now.Add(4 * time.Minute)
	v0, v1 := sign(0, 8000, longExpiry, budget), sign(1, 8000, longExpiry, budget)
	deny := func(v observation.VerifiedThermalAssessment, want error) {
		t.Helper()
		created, err := r.ReserveThermalShadowCandidate(ctx, v)
		if created || !errors.Is(err, want) {
			t.Fatalf("denial created=%t err=%v want=%v", created, err, want)
		}
	}
	counts := func(wantReservations, wantCharges int, wantCDU int64) {
		t.Helper()
		var reservations, charges, hostCharges int
		var watts int64
		if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM ccp_thermal_shadow_candidate.reservations WHERE facility_id=$1),
			count(*),COALESCE(sum(watts) FILTER (WHERE scope_kind='cdu'),0),
			(SELECT COALESCE(sum(pg_catalog.jsonb_array_length(host_charges)),0)
			 FROM ccp_thermal_shadow_candidate.reservations WHERE facility_id=$1)
			FROM ccp_thermal_shadow_candidate.charges WHERE facility_id=$1`, facility).Scan(&reservations, &charges, &watts, &hostCharges); err != nil {
			t.Fatal(err)
		}
		if reservations != wantReservations || charges != wantCharges || watts != wantCDU || hostCharges != 6*wantReservations {
			t.Fatalf("reservations/charges/CDU watts/host charges = %d/%d/%d/%d, want %d/%d/%d/%d", reservations, charges, watts, hostCharges, wantReservations, wantCharges, wantCDU, 6*wantReservations)
		}
	}
	deny(v0, ErrThermalShadowUnproven) // independent facility pin is required
	bDigest, _ := v0.Digests()
	if _, err := db.ExecContext(ctx, `INSERT INTO ccp_thermal_shadow_candidate.facility_budgets
		(facility_id,topology_revision,budget_revision,budget_sha256,expires_at) VALUES($1,'topology-1','budget-1',$2,$3)`, facility, bDigest, budget.Snapshot.ExpiresAt); err != nil {
		t.Fatal(err)
	}
	changed := budget
	changed.Snapshot.Limits = slices.Clone(budget.Snapshot.Limits)
	changed.Snapshot.Limits[0].EnvelopeWatts++
	deny(sign(0, 8000, longExpiry, changed), ErrThermalShadowUnproven) // even valid alternate signed payload cannot replace pin
	counts(0, 0, 0)

	// Full write set is transactional. Force caller rollback after all four
	// checks/writes (reservation plus three constraint charges).
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	if created, err := reserveThermalShadowTx(ctx, tx, sign(2, 4000, longExpiry, budget)); err != nil || !created {
		_ = tx.Rollback()
		t.Fatalf("rollback fixture %t %v", created, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	counts(0, 0, 0)

	// Hold the same facility row, allow a short signed demand to expire
	// while waiting, then release. No reservation may be committed.
	blocker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	var locked string
	if err := blocker.QueryRowContext(ctx, `SELECT facility_id FROM ccp_thermal_shadow_candidate.facility_budgets WHERE facility_id=$1 FOR UPDATE`, facility).Scan(&locked); err != nil {
		t.Fatal(err)
	}
	var blockerPID int
	if err := blocker.QueryRowContext(ctx, "SELECT pg_catalog.pg_backend_pid()").Scan(&blockerPID); err != nil {
		t.Fatal(err)
	}
	short := sign(3, 1000, dbNow().Add(4*time.Second), budget)
	type result struct {
		idx     int
		created bool
		err     error
	}
	waited := make(chan result, 1)
	go func() { created, err := r.ReserveThermalShadowCandidate(ctx, short); waited <- result{3, created, err} }()
	// Observe actual blocked backend, not just a goroutine timing guess.
	for {
		var blocked bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_stat_activity a
			WHERE a.wait_event_type='Lock' AND $1=ANY(pg_catalog.pg_blocking_pids(a.pid))
			AND a.query LIKE '%FROM ccp_thermal_shadow_candidate.facility_budgets%')`, blockerPID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if !dbNow().Before(short.Assessment().ExpiresAt) {
			t.Fatal("did not observe candidate waiting while evidence was fresh")
		}
		if blocked {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Independent database clock is used by both the assertion and writer.
	if _, err := db.ExecContext(ctx, "SELECT pg_catalog.pg_sleep(GREATEST(0,EXTRACT(EPOCH FROM ($1::timestamptz-pg_catalog.clock_timestamp())))+0.05)", short.Assessment().ExpiresAt); err != nil {
		t.Fatal(err)
	}
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	expired := <-waited
	if expired.created || !errors.Is(expired.err, ErrThermalShadowUnproven) {
		t.Fatalf("expired after wait %+v", expired)
	}
	counts(0, 0, 0)

	// Distinct tenants, distinct domains, same CDU: both independently fit
	// 12 kW, but only one transaction may hold 8 kW.
	start := make(chan struct{})
	results := make(chan result, 2)
	for i, v := range []observation.VerifiedThermalAssessment{v0, v1} {
		go func() {
			<-start
			created, err := r.ReserveThermalShadowCandidate(ctx, v)
			results <- result{i, created, err}
		}()
	}
	close(start)
	winner, loser := -1, -1
	for range 2 {
		got := <-results
		switch {
		case got.created && got.err == nil:
			winner = got.idx
		case !got.created && errors.Is(got.err, ErrThermalShadowExceeded):
			loser = got.idx
		default:
			t.Fatalf("concurrent result %+v", got)
		}
	}
	if winner < 0 || loser < 0 || winner == loser {
		t.Fatalf("winner=%d loser=%d", winner, loser)
	}
	counts(1, 3, 8000)
	win := []observation.VerifiedThermalAssessment{v0, v1}[winner]
	times := func() (recorded, expires time.Time) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT recorded_at,evidence_expires_at
			FROM ccp_thermal_shadow_candidate.reservations WHERE allocation_id=$1`,
			plans[winner].binding.Scope.AllocationID).Scan(&recorded, &expires); err != nil {
			t.Fatal(err)
		}
		return
	}
	recorded, expires := times()
	if created, err := r.ReserveThermalShadowCandidate(ctx, win); created || err != nil {
		t.Fatalf("exact replay %t %v", created, err)
	}
	afterRecorded, afterExpires := times()
	if !afterRecorded.Equal(recorded) || !afterExpires.Equal(expires) {
		t.Fatal("replay changed reservation timestamps")
	}
	current, err := r.GetOperation(ctx, plans[winner].binding.Scope.TenantID, plans[winner].binding.CreateOperationID)
	if err != nil || current.Status != operation.Pending || current.Version != 1 || current.FenceToken != 0 {
		t.Fatalf("shadow write mutated authority %+v %v", current, err)
	}
	deny(sign(winner, 7000, longExpiry, budget), ErrIdempotencyConflict)
	counts(1, 3, 8000)

	recovered, err := r.InspectThermalShadowHold(ctx, plans[winner].binding.Scope, facility)
	if err != nil || !recovered.Held || recovered.TopologyRevision != "topology-1" ||
		recovered.CreateOperationID != plans[winner].binding.CreateOperationID || recovered.Generation != plans[winner].binding.Generation ||
		!slices.Equal(recovered.HostCharges, win.Assessment().HostCharges) || len(recovered.HostCharges) != 6 {
		t.Fatalf("multi-host placement recovery %+v %v", recovered, err)
	}
	// Reusing a topology revision with different rack mapping must not
	// reinterpret an existing signed demand even if the aggregate is equal.
	originalTopology := topology
	changedRoutes := slices.Clone(routes)
	changedRoutes[2*winner].RackID = "different-rack"
	topology, err = observation.NewFacilityTopology("topology-1", changedRoutes, []observation.FacilityCDURoute{{FacilityID: facility, CoolingDomainIDs: domains, Redfish: cdu}})
	if err != nil {
		t.Fatal(err)
	}
	deny(sign(winner, 8000, longExpiry, budget), ErrIdempotencyConflict)
	topology = originalTopology

	// An exact 4 kW remaining charge fits; its evidence expiry cannot make
	// capacity available. The subsequent 1 W charge must still fail.
	fill := sign(loser, 4000, dbNow().Add(3*time.Second), budget)
	if created, err := r.ReserveThermalShadowCandidate(ctx, fill); !created || err != nil {
		t.Fatalf("exact remainder %t %v", created, err)
	}
	counts(2, 6, 12000)
	if _, err := db.ExecContext(ctx, "SELECT pg_catalog.pg_sleep(GREATEST(0,EXTRACT(EPOCH FROM ($1::timestamptz-pg_catalog.clock_timestamp())))+0.05)", fill.Assessment().ExpiresAt); err != nil {
		t.Fatal(err)
	}
	deny(fill, ErrThermalShadowUnproven)
	deny(sign(2, 1, longExpiry, budget), ErrThermalShadowExceeded)
	counts(2, 6, 12000)

	// An actual existing CREATE lease invalidates the read-side binding even
	// when a verified receipt remains inside its own validity window.
	body := plans[4].binding
	stale := sign(4, 1, longExpiry, budget)
	claimed, err := r.ClaimOperation(ctx, body.Scope.TenantID, body.CreateOperationID, body.CreateVersion, "thermal-shadow-worker", time.Minute)
	if err != nil || claimed.Status != operation.Leased {
		t.Fatalf("lease %+v %v", claimed, err)
	}
	deny(stale, ErrThermalShadowUnproven)
	// Outstanding holds prevent replacing the installed budget identity.
	if _, err := db.ExecContext(ctx, `UPDATE ccp_thermal_shadow_candidate.facility_budgets SET budget_revision='new-revision' WHERE facility_id=$1`, facility); err == nil {
		t.Fatal("rotated frozen budget despite outstanding holds")
	}
	counts(2, 6, 12000)
	checkThermalShadowReleasePreflight(t, ctx, db, r, plans[loser].binding, facility)
	afterRelease, err := r.InspectThermalShadowHold(ctx, plans[loser].binding.Scope, facility)
	if err != nil || !afterRelease.Held || !afterRelease.EvidenceExpired ||
		!slices.Equal(afterRelease.HostCharges, fill.Assessment().HostCharges) {
		t.Fatalf("expired placement changed after release preflight %+v %v", afterRelease, err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE ccp_thermal_shadow_candidate.reservations SET host_charges='[]'::jsonb WHERE allocation_id=$1", plans[winner].binding.Scope.AllocationID); err == nil {
		t.Fatal("host evidence rewrite unexpectedly accepted")
	}
	t.Log("thermal_shadow_placement=PASS postgres=real hosts_per_hold=2 shared_cdu=12000 historical_manifest=immutable topology_drift=denied physical_release=false")

	deny(sign(2, 1, longExpiry, budget), ErrThermalShadowExceeded)
	counts(2, 6, 12000)
	checkThermalShadowPlacementPostgres(t, ctx, db, r, plans[winner].binding, facility, plans[winner].host)
	counts(2, 6, 12000)
	t.Log("thermal_shadow=PASS postgres=real shared_cdu=12000 concurrent_winners=1 replay=immutable rollback=atomic expired_holds=retained production_gate=false")
}
