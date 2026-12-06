package postgres

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/jackc/pgx/v5/pgconn"
)

// The candidate is committed only in a separately created disposable CI DB.
// Neither the general database DSN nor the numbered runner installs it.
func TestFacilityCapacityReservationCandidatePostgres(t *testing.T) {
	dsn := os.Getenv("CCP_FACILITY_LEDGER_CI_DSN")
	if dsn == "" {
		t.Skip("requires dedicated disposable facility ledger database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Path != "/ccp_facility_ledger_ci" || u.Hostname() != "127.0.0.1" {
		t.Fatal("expected disposable loopback candidate database")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(8)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var name string
	if err := db.QueryRowContext(ctx, "SELECT current_database()").Scan(&name); err != nil || name != "ccp_facility_ledger_ci" {
		t.Fatal("wrong database")
	}
	repo, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	seed := func(id string, kind facility.ConstraintKind, limit int64) facilityDemand {
		t.Helper()
		exec(`INSERT INTO public.compute_facility_capacity_domains
			(domain_id,kind,revision,rated_watts,qualified_watts,operational_watts,safety_margin_watts,
			 unmanaged_watts,actual_managed_watts,evidence_digest,valid_until,telemetry_mode,
			 qualification_state,qualification_evidence_type,qualification_revision,qualification_evidence_digest,qualification_valid_until)
			VALUES($1,$2,1,$3,$3,$3,0,0,0,'sha256:' || repeat('a',64),clock_timestamp()+interval '10 minutes','FIXTURE',
			 'QUALIFIED','REAL',1,'sha256:' || repeat('b',64),clock_timestamp()+interval '10 minutes')`, id, kind, limit)
		return facilityDemand{Domain: facility.Domain{ID: id, Kind: kind}, Revision: 1, Watts: 10_000}
	}
	enrollHost := func(provider string) string {
		t.Helper()
		host := "host-" + randomSuffix(t)
		exec(`INSERT INTO public.compute_host_identity_bindings (host_id,provider_id,cluster_scope,node_uid,subject)
			SELECT $1,provider_id,cluster_scope,$3,$4 FROM public.compute_providers WHERE provider_id=$2`,
			host, provider, "node-"+randomSuffix(t), "spiffe://ccp.example/host/"+host)
		return host
	}
	marshalHosts := func(hosts []facilityTopologyHost) string {
		t.Helper()
		b, err := json.Marshal(hosts)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	newRequest := func(demands ...facilityDemand) facilityReserveRequest {
		t.Helper()
		p := registeredAcceptanceFixture(t, repo, ctx, "tenant-facility-"+randomSuffix(t),
			"workload-"+randomSuffix(t), "op-"+randomSuffix(t), "event-"+randomSuffix(t))
		if _, created, err := repo.AcceptWorkload(ctx, p); err != nil || !created {
			t.Fatalf("accept fixture: %t %v", created, err)
		}
		w := p.Workload
		if len(demands) == 1 {
			kind := facility.Power
			if demands[0].Domain.Kind == facility.Power {
				kind = facility.Cooling
			}
			pair := seed("fixture-pair-"+randomSuffix(t), kind, 100_000)
			pair.Watts = demands[0].Watts
			demands = append(slices.Clone(demands), pair)
		}
		host := facilityTopologyHost{HostID: enrollHost(p.ProviderID), RackID: "rack-" + randomSuffix(t)}
		var powerWatts, coolingWatts int64
		for _, d := range demands {
			host.Domains = append(host.Domains, facilityTopologyDomain{ID: d.Domain.ID, Kind: d.Domain.Kind})
			if d.Domain.Kind == facility.Power {
				powerWatts = d.Watts
			} else {
				coolingWatts = d.Watts
			}
		}
		exec(`INSERT INTO public.compute_facility_placement_envelopes
			(allocation_id,workload_id,tenant_id,provider_id,pool_id,desired_generation,create_operation_id,request_digest,
			 topology_revision,evidence_digest,valid_until,state,power_watts,cooling_watts,hosts)
			SELECT $1,workload_id,tenant_id,$2,$3,desired_generation,$4,request_digest,
			1,'sha256:' || repeat('e',64),clock_timestamp()+interval '10 minutes','ACTIVE',$5,$6,$7::jsonb
			FROM public.compute_workloads WHERE workload_id=$8`,
			p.AllocationID, p.ProviderID, p.PoolID, p.Operation.ID, powerWatts, coolingWatts, marshalHosts([]facilityTopologyHost{host}), w.WorkloadID)
		return facilityReserveRequest{
			TenantID: w.TenantID, ProjectID: w.ProjectID, Service: w.OwnerService,
			ResourceType: w.OwnerResourceType, ResourceID: w.OwnerResourceID,
			WorkloadID: w.WorkloadID, AllocationID: p.AllocationID, ProviderID: p.ProviderID,
			PoolID: p.PoolID, Generation: 1, Demands: demands,
		}
	}
	assertCount := func(allocation string, want int) {
		t.Helper()
		var count int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_facility_capacity_reservations
			WHERE allocation_id=$1`, allocation).Scan(&count); err != nil || count != want {
			t.Fatalf("reservation rows: got %d, want %d, err=%v", count, want, err)
		}
	}
	assertDenied := func(p facilityReserveRequest, want error) {
		t.Helper()
		if created, err := repo.reserveFacilityCandidate(ctx, p); created || !errors.Is(err, want) {
			t.Fatalf("expected denial %v: created=%t err=%v", want, created, err)
		}
	}

	power := seed("a-shared-circuit", facility.Power, 15_000)
	cooling := seed("b-shared-cdu", facility.Cooling, 15_000)
	a := newRequest(power, cooling)
	b := newRequest(cooling, power)
	// Independently hold the first domain lock so BOTH tenants must wait.
	// Reversed request order must not lead to a lock cycle.
	blocker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	var rev int64
	if err := blocker.QueryRowContext(ctx, `SELECT revision FROM public.compute_facility_capacity_domains
		WHERE domain_id=$1 AND kind=$2 FOR UPDATE`, power.Domain.ID, power.Domain.Kind).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	type result struct {
		p       facilityReserveRequest
		created bool
		err     error
	}
	ch := make(chan result, 2)
	var wg sync.WaitGroup
	for _, p := range []facilityReserveRequest{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			created, err := repo.reserveFacilityCandidate(ctx, p)
			ch <- result{p, created, err}
		}()
	}
	defer func() {
		_ = blocker.Rollback()
		wg.Wait()
	}()
	for {
		var waiting int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_stat_activity
			WHERE datname=current_database() AND pid<>pg_backend_pid() AND wait_event_type='Lock'
			AND query LIKE '%FROM public.compute_facility_capacity_domains%'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == 2 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("both independent tenants did not contend on the global domain")
		case <-time.After(20 * time.Millisecond):
		}
	}
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	close(ch)
	var winner, loser facilityReserveRequest
	for r := range ch {
		switch {
		case r.err == nil && r.created:
			if winner.AllocationID != "" {
				t.Fatal("both tenants reserved the same physical headroom")
			}
			winner = r.p
		case errors.Is(r.err, errFacilityCapacity) && !r.created:
			loser = r.p
		default:
			t.Fatalf("unexpected concurrent result: created=%t err=%v", r.created, r.err)
		}
	}
	if winner.AllocationID == "" || loser.AllocationID == "" || winner.TenantID == loser.TenantID {
		t.Fatal("missing independent winner or denial")
	}
	assertCount(winner.AllocationID, 2)
	assertCount(loser.AllocationID, 0)
	for _, d := range []facilityDemand{power, cooling} {
		var reserved int64
		if err := db.QueryRowContext(ctx, `SELECT COALESCE(sum(watts),0)::bigint
			FROM public.compute_facility_capacity_reservations WHERE domain_id=$1 AND kind=$2`,
			d.Domain.ID, d.Domain.Kind).Scan(&reserved); err != nil || reserved != 10_000 {
			t.Fatalf("global domain total: got %d, err=%v", reserved, err)
		}
	}
	var phase string
	var version int64
	if err := db.QueryRowContext(ctx, `SELECT phase,version FROM public.compute_allocations WHERE allocation_id=$1`,
		winner.AllocationID).Scan(&phase, &version); err != nil || phase != "PENDING" || version != 1 {
		t.Fatalf("candidate unexpectedly changed Allocation: phase=%s version=%d err=%v", phase, version, err)
	}
	replay := winner
	replay.Demands = slices.Clone(winner.Demands)
	slices.Reverse(replay.Demands)
	if created, err := repo.reserveFacilityCandidate(ctx, replay); created || err != nil {
		t.Fatalf("exact replay: created=%t err=%v", created, err)
	}
	conflict := replay
	conflict.Demands = slices.Clone(replay.Demands)
	conflict.Demands[0].Watts++
	assertDenied(conflict, ErrIdempotencyConflict)
	conflict = replay
	conflict.Demands = replay.Demands[:1]
	assertDenied(conflict, ErrIdempotencyConflict)
	foreign := replay
	foreign.TenantID = loser.TenantID
	assertDenied(foreign, errFacilityFence)
	foreign = replay
	foreign.ProjectID += "-foreign"
	assertDenied(foreign, errFacilityFence)
	assertCount(winner.AllocationID, 2)

	// A failed cooling constraint must leave the available power untouched.
	ample := seed("c-ample-power", facility.Power, 100_000)
	scarce := seed("d-scarce-cooling", facility.Cooling, 5_000)
	failed := newRequest(ample, scarce)
	assertDenied(failed, errFacilityCapacity)
	assertCount(failed.AllocationID, 0)
	// Force a real second INSERT failure AFTER the first row has been
	// inserted in the transaction. Neither row may remain committed.
	inject := seed("z-inject-cooling", facility.Cooling, 100_000)
	exec(`ALTER TABLE public.compute_facility_capacity_reservations
		ADD CONSTRAINT fixture_second_insert_failure CHECK (domain_id<>'z-inject-cooling')`)
	failed = newRequest(ample, inject)
	var pgErr *pgconn.PgError
	if created, err := repo.reserveFacilityCandidate(ctx, failed); created || !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "fixture_second_insert_failure" {
		t.Fatalf("expected actual second INSERT failure: created=%t err=%v", created, err)
	}
	assertCount(failed.AllocationID, 0)
	exec("ALTER TABLE public.compute_facility_capacity_reservations DROP CONSTRAINT fixture_second_insert_failure")

	// Expiry, unknown load and revision changes cannot create new claims.
	fresh := newRequest(ample)
	exec("UPDATE public.compute_facility_capacity_domains SET unmanaged_watts=NULL WHERE domain_id=$1", ample.Domain.ID)
	assertDenied(fresh, errFacilityCapacity)
	exec("UPDATE public.compute_facility_capacity_domains SET unmanaged_watts=0,actual_managed_watts=NULL WHERE domain_id=$1", ample.Domain.ID)
	assertDenied(fresh, errFacilityCapacity)
	exec("UPDATE public.compute_facility_capacity_domains SET actual_managed_watts=1 WHERE domain_id=$1", ample.Domain.ID)
	assertDenied(fresh, errFacilityCapacity)
	exec("UPDATE public.compute_facility_capacity_domains SET actual_managed_watts=0,valid_until=clock_timestamp()-interval '1 second' WHERE domain_id=$1", ample.Domain.ID)
	assertDenied(fresh, errFacilityFence)
	exec("UPDATE public.compute_facility_capacity_domains SET revision=2,valid_until=clock_timestamp()+interval '1 minute' WHERE domain_id=$1", ample.Domain.ID)
	assertDenied(fresh, errFacilityFence)
	assertCount(fresh.AllocationID, 0)

	// A new independent connection can read the immutable receipt even
	// after its source expires; this MUST NOT free headroom or admit work.
	exec("UPDATE public.compute_facility_capacity_domains SET revision=2,valid_until=clock_timestamp()-interval '1 second' WHERE domain_id=$1", power.Domain.ID)
	other, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	reconnected, err := NewRepository(other)
	if err != nil {
		t.Fatal(err)
	}
	if created, err := reconnected.reserveFacilityCandidate(ctx, replay); created || err != nil {
		t.Fatalf("durable replay after expiry: created=%t err=%v", created, err)
	}
	assertCount(winner.AllocationID, 2)
	exec("UPDATE public.compute_facility_capacity_domains SET revision=3,valid_until=clock_timestamp()+interval '1 minute' WHERE domain_id=$1", power.Domain.ID)
	newRevision := power
	newRevision.Revision = 3
	stillFull := newRequest(newRevision)
	assertDenied(stillFull, errFacilityCapacity)
	assertCount(stillFull.AllocationID, 0)
	// Commit is an accounting transition only: all exact rows must move
	// together, remain charged, and keep the original evidence receipt.
	cp := seed("e-commit-power", facility.Power, 25_000)
	cc := seed("f-commit-cooling", facility.Cooling, 25_000)
	commit := newRequest(cp, cc)
	assertCommitDenied := func(p facilityReserveRequest, want error) {
		t.Helper()
		if changed, err := repo.commitFacilityCandidate(ctx, p); changed || !errors.Is(err, want) {
			t.Fatalf("expected commit denial %v: changed=%t err=%v", want, changed, err)
		}
	}
	assertState := func(p facilityReserveRequest, state string, want int) {
		t.Helper()
		var count int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_facility_capacity_reservations
			WHERE allocation_id=$1 AND state=$2 AND ((committed_at IS NOT NULL)=($2='COMMITTED'))`,
			p.AllocationID, state).Scan(&count); err != nil || count != want {
			t.Fatalf("state=%s count=%d want=%d err=%v", state, count, want, err)
		}
	}
	assertCommitDenied(commit, errFacilityFence)
	if created, err := repo.reserveFacilityCandidate(ctx, commit); !created || err != nil {
		t.Fatalf("commit fixture reserve: %t %v", created, err)
	}
	assertState(commit, "RESERVED", 2)
	changed := commit
	changed.Demands = slices.Clone(commit.Demands)
	changed.Demands[0].Watts++
	assertCommitDenied(changed, ErrIdempotencyConflict)
	foreignCommit := commit
	foreignCommit.ProjectID += "-foreign"
	assertCommitDenied(foreignCommit, errFacilityFence)
	var validUntil time.Time
	if err := db.QueryRowContext(ctx, "SELECT valid_until FROM public.compute_facility_capacity_domains WHERE domain_id=$1", cc.Domain.ID).Scan(&validUntil); err != nil {
		t.Fatal(err)
	}
	exec("UPDATE public.compute_facility_capacity_domains SET valid_until=clock_timestamp()-interval '1 second' WHERE domain_id=$1", cc.Domain.ID)
	assertCommitDenied(commit, errFacilityFence)
	exec("UPDATE public.compute_facility_capacity_domains SET valid_until=$2,revision=2 WHERE domain_id=$1", cc.Domain.ID, validUntil)
	assertCommitDenied(commit, errFacilityFence)
	exec("UPDATE public.compute_facility_capacity_domains SET revision=1,evidence_digest='sha256:' || repeat('b',64) WHERE domain_id=$1", cc.Domain.ID)
	assertCommitDenied(commit, errFacilityFence)
	exec("UPDATE public.compute_facility_capacity_domains SET evidence_digest='sha256:' || repeat('a',64),operational_watts=5000 WHERE domain_id=$1", cc.Domain.ID)
	assertCommitDenied(commit, errFacilityCapacity)
	exec("UPDATE public.compute_facility_capacity_domains SET operational_watts=25000 WHERE domain_id=$1", cc.Domain.ID)
	assertState(commit, "RESERVED", 2)

	// Qualification and telemetry are independent. Fixtures labeled REAL
	// exercise the policy; no fixture constitutes actual facility evidence.
	qp := seed("qual-power", facility.Power, 20_000)
	qc := seed("qual-cooling", facility.Cooling, 20_000)
	q := newRequest(qp, qc)
	// A cooling domain with a large nominal limit but no qualification
	// cannot be bypassed by a valid power domain.
	exec(`UPDATE public.compute_facility_capacity_domains SET qualification_state='UNQUALIFIED',
		qualification_evidence_type=NULL,qualification_revision=NULL,qualification_evidence_digest=NULL,qualification_valid_until=NULL
		WHERE domain_id=$1`, qc.Domain.ID)
	assertDenied(q, errFacilityFence)
	assertCount(q.AllocationID, 0)
	exec(`UPDATE public.compute_facility_capacity_domains SET qualification_state='QUALIFIED',
		qualification_evidence_type='SIMULATED',qualification_revision=1,qualification_evidence_digest='sha256:' || repeat('b',64),
		qualification_valid_until=clock_timestamp()+interval '10 minutes' WHERE domain_id=$1`, qc.Domain.ID)
	assertDenied(q, errFacilityFence)
	exec("UPDATE public.compute_facility_capacity_domains SET qualification_evidence_type='LAB' WHERE domain_id=$1", qc.Domain.ID)
	assertDenied(q, errFacilityFence)
	exec("UPDATE public.compute_facility_capacity_domains SET qualification_evidence_type='REAL',qualification_valid_until=clock_timestamp()-interval '1 second' WHERE domain_id=$1", qc.Domain.ID)
	assertDenied(q, errFacilityFence)
	assertCount(q.AllocationID, 0)
	exec("UPDATE public.compute_facility_capacity_domains SET qualification_valid_until=clock_timestamp()+interval '10 minutes' WHERE domain_id=$1", qc.Domain.ID)
	if created, err := repo.reserveFacilityCandidate(ctx, q); !created || err != nil {
		t.Fatalf("qualified reserve: %t %v", created, err)
	}
	var qualifiedUntil time.Time
	if err := db.QueryRowContext(ctx, "SELECT qualification_valid_until FROM public.compute_facility_capacity_domains WHERE domain_id=$1", qc.Domain.ID).Scan(&qualifiedUntil); err != nil {
		t.Fatal(err)
	}
	exec("UPDATE public.compute_facility_capacity_domains SET qualification_evidence_type='SIMULATED' WHERE domain_id=$1", qc.Domain.ID)
	assertCommitDenied(q, errFacilityFence)
	exec("UPDATE public.compute_facility_capacity_domains SET qualification_evidence_type='REAL',qualification_revision=2 WHERE domain_id=$1", qc.Domain.ID)
	assertCommitDenied(q, errFacilityFence)
	exec("UPDATE public.compute_facility_capacity_domains SET qualification_revision=1,qualification_evidence_digest='sha256:' || repeat('c',64) WHERE domain_id=$1", qc.Domain.ID)
	assertCommitDenied(q, errFacilityFence)
	exec(`UPDATE public.compute_facility_capacity_domains SET qualification_evidence_digest='sha256:' || repeat('b',64),
		qualification_valid_until=clock_timestamp()+interval '20 minutes' WHERE domain_id=$1`, qc.Domain.ID)
	assertCommitDenied(q, errFacilityFence)
	exec(`UPDATE public.compute_facility_capacity_domains SET qualification_valid_until=$2,
		qualified_watts=19000,operational_watts=19000 WHERE domain_id=$1`, qc.Domain.ID, qualifiedUntil)
	assertCommitDenied(q, errFacilityFence)
	exec("UPDATE public.compute_facility_capacity_domains SET qualified_watts=20000,operational_watts=20000 WHERE domain_id=$1", qc.Domain.ID)
	// Revocation serialized before commit must win; the transaction re-reads
	// the locked current row, not the old receipt. Preserve the held charge.
	revoker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer revoker.Rollback()
	if _, err := revoker.ExecContext(ctx, "UPDATE public.compute_facility_capacity_domains SET qualification_state='REVOKED' WHERE domain_id=$1", qc.Domain.ID); err != nil {
		t.Fatal(err)
	}
	revokedCommit := make(chan result, 1)
	go func() {
		changed, err := reconnected.commitFacilityCandidate(ctx, q)
		revokedCommit <- result{q, changed, err}
	}()
	for {
		var waiting int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_stat_activity
			WHERE datname=current_database() AND pid<>pg_backend_pid() AND wait_event_type='Lock'
			AND query LIKE '%FROM public.compute_facility_capacity_domains%'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == 1 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("commit did not contend with revocation")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := revoker.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := <-revokedCommit; got.created || !errors.Is(got.err, errFacilityFence) {
		t.Fatalf("revocation did not fence commit: %t %v", got.created, got.err)
	}
	assertState(q, "RESERVED", 2)
	assertDenied(newRequest(qp, qc), errFacilityFence)
	var receiptCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_facility_capacity_reservations
		WHERE allocation_id=$1 AND qualification_evidence_type='REAL' AND qualification_revision=1
		AND qualification_evidence_digest='sha256:' || repeat('b',64) AND qualification_watts=20000`, q.AllocationID).Scan(&receiptCount); err != nil || receiptCount != 2 {
		t.Fatalf("qualification receipt was lost: %d %v", receiptCount, err)
	}
	// Requalification must not erase the old hold. A different exact claim
	// consumes only remaining headroom and can be committed.
	exec("UPDATE public.compute_facility_capacity_domains SET qualification_state='QUALIFIED',qualification_revision=2 WHERE domain_id=$1", qc.Domain.ID)
	assertCommitDenied(q, errFacilityFence)
	q2 := newRequest(qp, qc)
	if created, err := repo.reserveFacilityCandidate(ctx, q2); !created || err != nil {
		t.Fatalf("new qualification reserve: %t %v", created, err)
	}
	if changed, err := repo.commitFacilityCandidate(ctx, q2); !changed || err != nil {
		t.Fatalf("new qualification commit: %t %v", changed, err)
	}
	assertDenied(newRequest(qp, qc), errFacilityCapacity)
	// Receipt history replays remain non-actuating; no release on revocation.
	exec("UPDATE public.compute_facility_capacity_domains SET qualification_state='REVOKED' WHERE domain_id=$1", qc.Domain.ID)
	if changed, err := reconnected.commitFacilityCandidate(ctx, q2); changed || err != nil {
		t.Fatalf("historical replay after revocation: %t %v", changed, err)
	}
	assertState(q, "RESERVED", 2)
	assertState(q2, "COMMITTED", 2)
	// The complete pre-placement envelope, not the request's arbitrary list,
	// establishes physical coverage. Hosts across racks share the same circuit.
	tp := seed("topology-power", facility.Power, 100_000)
	tc1 := seed("topology-cooling-1", facility.Cooling, 100_000)
	tc2 := seed("topology-cooling-2", facility.Cooling, 100_000)
	tc1.Watts, tc2.Watts = 11_000, 11_000
	top := newRequest(tp, tc1, tc2)
	h1 := facilityTopologyHost{HostID: enrollHost(top.ProviderID), RackID: "rack-1",
		Domains: []facilityTopologyDomain{{tp.Domain.ID, tp.Domain.Kind}, {tc1.Domain.ID, tc1.Domain.Kind}}}
	h2 := facilityTopologyHost{HostID: enrollHost(top.ProviderID), RackID: "rack-2",
		Domains: []facilityTopologyDomain{{tp.Domain.ID, tp.Domain.Kind}, {tc2.Domain.ID, tc2.Domain.Kind}}}
	setHosts := func(hosts ...facilityTopologyHost) {
		exec("UPDATE public.compute_facility_placement_envelopes SET hosts=$1::jsonb WHERE allocation_id=$2", marshalHosts(hosts), top.AllocationID)
	}
	setHosts(h1, h2)
	missing := top
	missing.Demands = slices.Clone(top.Demands[:2])
	assertDenied(missing, errFacilityFence)
	under := top
	under.Demands = slices.Clone(top.Demands)
	under.Demands[0].Watts--
	assertDenied(under, errFacilityFence)
	extraDemand := top
	extraDemand.Demands = append(slices.Clone(top.Demands), ample)
	assertDenied(extraDemand, errFacilityFence)
	bad := h2
	bad.HostID = enrollHost(q.ProviderID)
	setHosts(h1, bad)
	assertDenied(top, errFacilityFence)
	bad = h2
	bad.Domains = bad.Domains[:1]
	setHosts(h1, bad)
	assertDenied(top, errFacilityFence)
	bad = h2
	bad.HostID = h1.HostID
	setHosts(h1, bad)
	assertDenied(top, errFacilityFence)
	bad = h2
	bad.Domains = append(slices.Clone(bad.Domains), bad.Domains[0])
	setHosts(h1, bad)
	assertDenied(top, errFacilityFence)
	setHosts(h1, h2)
	exec("UPDATE public.compute_facility_placement_envelopes SET pool_id='wrong-pool' WHERE allocation_id=$1", top.AllocationID)
	assertDenied(top, errFacilityFence)
	exec("UPDATE public.compute_facility_placement_envelopes SET pool_id=$1,request_digest='sha256:' || repeat('f',64) WHERE allocation_id=$2", top.PoolID, top.AllocationID)
	assertDenied(top, errFacilityFence)
	exec(`UPDATE public.compute_facility_placement_envelopes e SET request_digest=w.request_digest,state='REVOKED'
		FROM public.compute_workloads w WHERE e.workload_id=w.workload_id AND e.allocation_id=$1`, top.AllocationID)
	assertDenied(top, errFacilityFence)
	exec("UPDATE public.compute_facility_placement_envelopes SET state='ACTIVE',valid_until=clock_timestamp()-interval '1 second' WHERE allocation_id=$1", top.AllocationID)
	assertDenied(top, errFacilityFence)
	assertCount(top.AllocationID, 0)
	exec("UPDATE public.compute_facility_placement_envelopes SET valid_until=clock_timestamp()+interval '10 minutes' WHERE allocation_id=$1", top.AllocationID)
	if changed, err := repo.reserveFacilityCandidate(ctx, top); !changed || err != nil {
		t.Fatalf("complete topology envelope: %t %v", changed, err)
	}
	assertState(top, "RESERVED", 3)
	for _, d := range top.Demands {
		var total, count int64
		if err := db.QueryRowContext(ctx, `SELECT COALESCE(sum(watts),0)::bigint,count(*) FROM public.compute_facility_capacity_reservations
			WHERE allocation_id=$1 AND domain_id=$2 AND kind=$3 AND topology_revision=1
			AND topology_evidence_digest='sha256:' || repeat('e',64)`, top.AllocationID, d.Domain.ID, d.Domain.Kind).Scan(&total, &count); err != nil || total != d.Watts || count != 1 {
			t.Fatalf("distinct domain must be charged full bounds exactly once: %d %d %v", total, count, err)
		}
	}
	bad = h2
	bad.RackID = "rack-moved"
	setHosts(h1, bad)
	assertCommitDenied(top, errFacilityFence)
	setHosts(h1, h2)
	exec("UPDATE public.compute_facility_placement_envelopes SET topology_revision=2 WHERE allocation_id=$1", top.AllocationID)
	assertCommitDenied(top, errFacilityFence)
	exec("UPDATE public.compute_facility_placement_envelopes SET topology_revision=1,state='REVOKED' WHERE allocation_id=$1", top.AllocationID)
	assertCommitDenied(top, errFacilityFence)
	assertState(top, "RESERVED", 3)
	if changed, err := reconnected.reserveFacilityCandidate(ctx, top); changed || err != nil {
		t.Fatalf("revoked topology historical replay must not actuate: %t %v", changed, err)
	}
	// Restore only in the disposable fixture to verify the exact receipt.
	exec("UPDATE public.compute_facility_placement_envelopes SET state='ACTIVE' WHERE allocation_id=$1", top.AllocationID)
	if changed, err := repo.commitFacilityCandidate(ctx, top); !changed || err != nil {
		t.Fatalf("commit pinned topology: %t %v", changed, err)
	}
	assertState(top, "COMMITTED", 3)
	noPlan := newRequest(tp, tc1)
	exec("DELETE FROM public.compute_facility_placement_envelopes WHERE allocation_id=$1", noPlan.AllocationID)
	assertDenied(noPlan, errFacilityFence)
	assertCount(noPlan.AllocationID, 0)
	// Signed domain inputs are provisioned only in this disposable candidate.
	// The signature is not physical measurement evidence: these are synthetic
	// signed samples, not meter/CDU observations.
	provisionTelemetrySource := func(d facilityDemand, sourceID string) ed25519.PrivateKey {
		t.Helper()
		pub, key, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		if changed, err := repo.registerFacilityTelemetrySourceCandidate(ctx, d.Domain, sourceID, pub); !changed || err != nil {
			t.Fatalf("enroll telemetry source: %t %v", changed, err)
		}
		if changed, err := reconnected.registerFacilityTelemetrySourceCandidate(ctx, d.Domain, sourceID, pub); changed || err != nil {
			t.Fatalf("replay telemetry enrollment: %t %v", changed, err)
		}
		return key
	}
	provisionTelemetry := func(d facilityDemand) ed25519.PrivateKey {
		t.Helper()
		return provisionTelemetrySource(d, "meter-"+d.Domain.ID)
	}
	revokeTelemetry := func(d facilityDemand) {
		t.Helper()
		if changed, err := repo.revokeFacilityTelemetrySourceCandidate(ctx, d.Domain, "meter-"+d.Domain.ID); !changed || err != nil {
			t.Fatalf("revoke telemetry source: %t %v", changed, err)
		}
	}
	makeSample := func(d facilityDemand, rev, watts int64) facility.TelemetrySample {
		t.Helper()
		var at time.Time
		if err := db.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&at); err != nil {
			t.Fatal(err)
		}
		zero := int64(0)
		return facility.TelemetrySample{SourceID: "meter-" + d.Domain.ID, DomainID: d.Domain.ID, Kind: d.Domain.Kind,
			Revision: rev, ObservedAt: at, ValidUntil: at.Add(time.Minute), Quality: facility.TelemetryGood,
			OperationalWatts: watts, UnmanagedWatts: &zero, ActualManagedWatts: &zero}
	}
	signTelemetry := func(sample facility.TelemetrySample, key ed25519.PrivateKey) []byte {
		t.Helper()
		payload, err := facility.CanonicalTelemetry(sample)
		if err != nil {
			t.Fatal(err)
		}
		return ed25519.Sign(key, payload)
	}
	applyTelemetry := func(sample facility.TelemetrySample, key ed25519.PrivateKey, wantChange bool, wantErr error) {
		t.Helper()
		changed, err := repo.applyFacilityTelemetryCandidate(ctx, sample, signTelemetry(sample, key))
		if changed != wantChange || !errors.Is(err, wantErr) {
			t.Fatalf("telemetry revision %d: changed=%t err=%v want %t %v", sample.Revision, changed, err, wantChange, wantErr)
		}
	}
	mp := seed("signed-meter-power", facility.Power, 100_000)
	mc := seed("signed-meter-cooling", facility.Cooling, 100_000)
	pkey, ckey := provisionTelemetry(mp), provisionTelemetry(mc)
	missingTelemetry := newRequest(mp, mc)
	assertDenied(missingTelemetry, errFacilityFence)
	powerSample := makeSample(mp, 2, 40_000)
	powerSample.ValidUntil = powerSample.ObservedAt.Add(5 * time.Second)
	coolingSample := makeSample(mc, 2, 40_000)
	applyTelemetry(powerSample, ckey, false, errFacilityFence)
	badSample := powerSample
	badSample.SourceID = "foreign-meter"
	applyTelemetry(badSample, pkey, false, errFacilityFence)
	badSample = powerSample
	badSample.OperationalWatts = 100_001
	applyTelemetry(badSample, pkey, false, errFacilityFence)
	badSample = powerSample
	badSample.ObservedAt = powerSample.ObservedAt.Add(time.Minute)
	badSample.ValidUntil = badSample.ObservedAt.Add(time.Minute)
	applyTelemetry(badSample, pkey, false, errFacilityFence)
	badSample = powerSample
	badSample.ObservedAt = powerSample.ObservedAt.Add(-2 * time.Minute)
	badSample.ValidUntil = badSample.ObservedAt.Add(time.Minute)
	applyTelemetry(badSample, pkey, false, errFacilityFence)
	// Two independent connections submit the same verified sample. Domain
	// serialization and immutable revision identity must yield one update.
	signedResults := make(chan result, 2)
	sig := signTelemetry(powerSample, pkey)
	for _, writer := range []*Repository{repo, reconnected} {
		go func() {
			changed, err := writer.applyFacilityTelemetryCandidate(ctx, powerSample, sig)
			signedResults <- result{created: changed, err: err}
		}()
	}
	var updates int
	for range 2 {
		got := <-signedResults
		if got.err != nil {
			t.Fatal(got.err)
		}
		if got.created {
			updates++
		}
	}
	if updates != 1 {
		t.Fatalf("concurrent telemetry replay wrote %d times", updates)
	}
	applyTelemetry(coolingSample, ckey, true, nil)
	applyTelemetry(powerSample, pkey, false, nil)
	badSample = powerSample
	badSample.OperationalWatts--
	applyTelemetry(badSample, pkey, false, errFacilityFence)
	badSample = powerSample
	badSample.Revision++
	applyTelemetry(badSample, pkey, false, errFacilityFence)
	mp.Revision, mc.Revision = 2, 2
	signedHold := newRequest(mp, mc)
	// A changed projection with the same revision and digest is not evidence.
	exec("UPDATE public.compute_facility_capacity_domains SET operational_watts=39999 WHERE domain_id=$1", mp.Domain.ID)
	assertDenied(signedHold, errFacilityFence)
	exec("UPDATE public.compute_facility_capacity_domains SET operational_watts=40000 WHERE domain_id=$1", mp.Domain.ID)
	if changed, err := repo.reserveFacilityCandidate(ctx, signedHold); !changed || err != nil {
		t.Fatalf("signed reserve: %t %v", changed, err)
	}
	assertState(signedHold, "RESERVED", 2)
	// Real database time, not a fabricated receipt: let the original signed
	// sample expire while its durable held watts remain charged.
	for {
		var now time.Time
		if err := db.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
			t.Fatal(err)
		}
		if !now.Before(powerSample.ValidUntil) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
	assertCommitDenied(signedHold, errFacilityFence)
	assertState(signedHold, "RESERVED", 2)
	// A signed outage is accepted as new evidence but blocks new decisions.
	outage := makeSample(mp, 3, 0)
	outage.Quality = facility.TelemetryUnavailable
	outage.UnmanagedWatts, outage.ActualManagedWatts = nil, nil
	applyTelemetry(outage, pkey, true, nil)
	assertCommitDenied(signedHold, errFacilityFence)
	mp.Revision = 3
	assertDenied(newRequest(mp, mc), errFacilityFence)
	applyTelemetry(powerSample, pkey, false, errFacilityFence)
	assertState(signedHold, "RESERVED", 2)
	// Failed projection update rolls the append-only sample back.
	exec(`ALTER TABLE public.compute_facility_capacity_domains ADD CONSTRAINT fixture_telemetry_projection_failure
		CHECK (domain_id<>'signed-meter-power' OR revision<>4)`)
	recoverySample := makeSample(mp, 4, 40_000)
	pgErr = nil
	if changed, err := repo.applyFacilityTelemetryCandidate(ctx, recoverySample, signTelemetry(recoverySample, pkey)); changed || !errors.As(err, &pgErr) || pgErr.ConstraintName != "fixture_telemetry_projection_failure" {
		t.Fatalf("telemetry rollback: %t %v", changed, err)
	}
	exec("ALTER TABLE public.compute_facility_capacity_domains DROP CONSTRAINT fixture_telemetry_projection_failure")
	var samples int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM public.compute_facility_telemetry_samples WHERE domain_id=$1", mp.Domain.ID).Scan(&samples); err != nil || samples != 2 {
		t.Fatalf("durable samples after rollback: %d %v", samples, err)
	}
	applyTelemetry(recoverySample, pkey, true, nil)
	mp.Revision = 4
	freshSigned := newRequest(mp, mc)
	if changed, err := reconnected.reserveFacilityCandidate(ctx, freshSigned); !changed || err != nil {
		t.Fatalf("fresh signed reserve after reconnect: %t %v", changed, err)
	}
	if changed, err := reconnected.commitFacilityCandidate(ctx, freshSigned); !changed || err != nil {
		t.Fatalf("fresh signed commit: %t %v", changed, err)
	}
	assertState(signedHold, "RESERVED", 2)
	assertState(freshSigned, "COMMITTED", 2)
	// Same original trusted source; a derated budget is still insufficient.
	applyTelemetry(makeSample(mp, 6, 15_000), pkey, true, nil)
	assertCommitDenied(signedHold, errFacilityCapacity)
	assertState(signedHold, "RESERVED", 2)
	refreshed := makeSample(mp, 7, 40_000)
	applyTelemetry(refreshed, pkey, true, nil)
	if changed, err := reconnected.commitFacilityCandidate(ctx, signedHold); !changed || err != nil {
		t.Fatalf("commit original allocation after telemetry refresh: %t %v", changed, err)
	}
	assertState(signedHold, "COMMITTED", 2)
	originalBytes, err := facility.CanonicalTelemetry(powerSample)
	if err != nil {
		t.Fatal(err)
	}
	refreshBytes, err := facility.CanonicalTelemetry(refreshed)
	if err != nil {
		t.Fatal(err)
	}
	var preserved int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_facility_capacity_reservations
		WHERE allocation_id=$1 AND domain_id=$2 AND domain_revision=2 AND evidence_digest=$3
		AND commit_domain_revision=7 AND commit_evidence_digest=$4 AND watts=10000
		AND committed_at>=evidence_valid_until AND committed_at<commit_evidence_valid_until`,
		signedHold.AllocationID, mp.Domain.ID, telemetryDigest(originalBytes), telemetryDigest(refreshBytes)).Scan(&preserved); err != nil || preserved != 1 {
		t.Fatalf("independent original and commit evidence: %d %v", preserved, err)
	}
	var charged int64
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(sum(watts),0)::bigint FROM public.compute_facility_capacity_accounting
		WHERE domain_id=$1 AND accounting_state='COMMITTED'`, mp.Domain.ID).Scan(&charged); err != nil || charged != 20_000 {
		t.Fatalf("refresh must not deduct again: %d %v", charged, err)
	}
	// Independent source-governance domain: do not restore a revoked identity
	// just to continue the rolling-telemetry exercise above.
	gp := seed("governed-power", facility.Power, 40_000)
	gc := seed("governed-cooling", facility.Cooling, 40_000)
	oldID := "meter-" + gp.Domain.ID
	oldKey := provisionTelemetry(gp)
	oldPub := oldKey.Public().(ed25519.PublicKey)
	nextPub, nextKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	nextID := oldID + "-v2"
	assertEnrollmentDenied := func(id string, key ed25519.PublicKey) {
		t.Helper()
		if changed, err := repo.registerFacilityTelemetrySourceCandidate(ctx, gp.Domain, id, key); changed || !errors.Is(err, errFacilityFence) {
			t.Fatalf("source enrollment conflict %s: %t %v", id, changed, err)
		}
	}
	assertEnrollmentDenied(oldID, nextPub)
	assertEnrollmentDenied(nextID, nextPub) // no overlapping active sources
	assertEnrollmentDenied("bad\nsource", nextPub)
	assertEnrollmentDenied("short-key", nextPub[:1])
	oldSample := makeSample(gp, 2, 40_000)
	beforeEnrollment := oldSample
	beforeEnrollment.ObservedAt = oldSample.ObservedAt.Add(-time.Second)
	beforeEnrollment.ValidUntil = beforeEnrollment.ObservedAt.Add(time.Minute)
	applyTelemetry(beforeEnrollment, oldKey, false, errFacilityFence)
	applyTelemetry(oldSample, oldKey, true, nil)
	gp.Revision = 2
	oldHold := newRequest(gp, gc)
	if changed, err := repo.reserveFacilityCandidate(ctx, oldHold); !changed || err != nil {
		t.Fatalf("governed reserve: %t %v", changed, err)
	}
	// A real row lock, not a cached-policy simulation: revocation wins a
	// concurrent commit and the held watts remain reserved.
	revoking, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer revoking.Rollback()
	if _, err := revoking.ExecContext(ctx, `UPDATE public.compute_facility_telemetry_sources SET state='REVOKED'
		WHERE domain_id=$1 AND kind=$2 AND source_id=$3`, gp.Domain.ID, gp.Domain.Kind, oldID); err != nil {
		t.Fatal(err)
	}
	governanceResults := make(chan result, 1)
	go func() {
		changed, err := reconnected.commitFacilityCandidate(ctx, oldHold)
		governanceResults <- result{created: changed, err: err}
	}()
	for {
		var waiting int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_stat_activity
			WHERE datname=current_database() AND pid<>pg_backend_pid() AND wait_event_type='Lock'
			AND query LIKE '%FROM public.compute_facility_telemetry_sources%' AND query LIKE '%FOR SHARE%'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		select {
		case out := <-governanceResults:
			t.Fatalf("commit did not await revocation: %t %v", out.created, out.err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := revoking.Commit(); err != nil {
		t.Fatal(err)
	}
	if out := <-governanceResults; out.created || !errors.Is(out.err, errFacilityFence) {
		t.Fatalf("revocation lost trust fence: %t %v", out.created, out.err)
	}
	assertState(oldHold, "RESERVED", 2)
	applyTelemetry(oldSample, oldKey, false, errFacilityFence)
	applyTelemetry(makeSample(gp, 3, 40_000), oldKey, false, errFacilityFence)
	assertDenied(newRequest(gp, gc), errFacilityFence)
	assertEnrollmentDenied(oldID, oldPub)
	assertEnrollmentDenied(oldID, nextPub)
	assertEnrollmentDenied(nextID, oldPub) // cannot reuse retired key under another label
	for _, forbidden := range []string{
		"UPDATE public.compute_facility_telemetry_sources SET state='ACTIVE' WHERE domain_id='governed-power'",
		"UPDATE public.compute_facility_telemetry_sources SET public_key=decode(repeat('ab',32),'hex') WHERE domain_id='governed-power'",
		"UPDATE public.compute_facility_telemetry_sources SET enrolled_at=clock_timestamp()-interval '1 day' WHERE domain_id='governed-power'",
		"UPDATE public.compute_facility_telemetry_sources SET revoked_at=clock_timestamp() WHERE domain_id='governed-power'",
		"UPDATE public.compute_facility_capacity_domains SET telemetry_mode='FIXTURE' WHERE domain_id='governed-power'",
		"DELETE FROM public.compute_facility_telemetry_sources WHERE domain_id='governed-power'",
		"TRUNCATE public.compute_facility_telemetry_sources CASCADE",
	} {
		var refusal *pgconn.PgError
		if _, err := db.ExecContext(ctx, forbidden); !errors.As(err, &refusal) || refusal.Code != "55000" {
			t.Fatalf("telemetry governance guard bypassed: %s: %v", forbidden, err)
		}
	}
	if changed, err := reconnected.registerFacilityTelemetrySourceCandidate(ctx, gp.Domain, nextID, nextPub); !changed || err != nil {
		t.Fatalf("enroll successor: %t %v", changed, err)
	}
	if changed, err := repo.revokeFacilityTelemetrySourceCandidate(ctx, gp.Domain, oldID); changed || err != nil {
		t.Fatalf("historical revocation replay: %t %v", changed, err)
	}
	assertDenied(newRequest(gp, gc), errFacilityFence) // old projection cannot authorize successor
	rollover := makeSample(gp, 3, 40_000)
	rollover.SourceID = nextID
	backdated := rollover
	backdated.ObservedAt = oldSample.ObservedAt
	backdated.ValidUntil = backdated.ObservedAt.Add(time.Minute)
	applyTelemetry(backdated, nextKey, false, errFacilityFence)
	reset := rollover
	reset.Revision = 2
	applyTelemetry(reset, nextKey, false, errFacilityFence)
	applyTelemetry(rollover, oldKey, false, errFacilityFence)
	applyTelemetry(rollover, nextKey, true, nil)
	assertCommitDenied(oldHold, errFacilityFence)
	assertState(oldHold, "RESERVED", 2)
	gp.Revision = 3
	newHold := newRequest(gp, gc)
	if changed, err := repo.reserveFacilityCandidate(ctx, newHold); !changed || err != nil {
		t.Fatalf("successor reserve: %t %v", changed, err)
	}
	if changed, err := reconnected.commitFacilityCandidate(ctx, newHold); !changed || err != nil {
		t.Fatalf("successor commit: %t %v", changed, err)
	}
	assertState(newHold, "COMMITTED", 2)
	var oldCharged, newCharged int64
	if err := db.QueryRowContext(ctx, `SELECT
		COALESCE(sum(watts) FILTER (WHERE accounting_state='RESERVED'),0)::bigint,
		COALESCE(sum(watts) FILTER (WHERE accounting_state='COMMITTED'),0)::bigint
		FROM public.compute_facility_capacity_accounting WHERE domain_id=$1`, gp.Domain.ID).
		Scan(&oldCharged, &newCharged); err != nil || oldCharged != 10000 || newCharged != 10000 {
		t.Fatalf("rotation changed capacity ownership: %d %d %v", oldCharged, newCharged, err)
	}
	var retired, active int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE state='REVOKED' AND revoked_at>=enrolled_at),
		count(*) FILTER(WHERE state='ACTIVE' AND revoked_at IS NULL)
		FROM public.compute_facility_telemetry_sources WHERE domain_id=$1`, gp.Domain.ID).
		Scan(&retired, &active); err != nil || retired != 1 || active != 1 {
		t.Fatalf("durable source history: %d %d %v", retired, active, err)
	}
	t.Log("facility_telemetry_source=PASS postgres=real immutable_identity=true irreversible_revocation=true rotation_fenced=true revocation_race=denied held_retained=true production=false")
	// Exercise the read-only HTTP contract through the same signed ingest and
	// global budget transaction. All readings are synthetic, not meter/CDU
	// evidence; PostgreSQL and its locks/constraints are real.
	pp := seed("prometheus-power", facility.Power, 30_000)
	pc := seed("prometheus-cooling", facility.Cooling, 30_000)
	ppkey, pckey := provisionTelemetry(pp), provisionTelemetry(pc)
	assertDenied(newRequest(pp, pc), errFacilityFence)
	readProm := func(d facilityDemand) facility.TelemetrySample {
		t.Helper()
		input := makeSample(d, 2, 30_000)
		observed := input.ObservedAt
		// Keep the synthetic scrape in the past relative to the adapter evaluation.
		if _, err := db.ExecContext(ctx, "SELECT pg_sleep(0.01)"); err != nil {
			t.Fatal(err)
		}
		seconds := func(at time.Time) string {
			return fmt.Sprintf("%d.%06d", at.Unix(), at.Nanosecond()/1000)
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			eval, err := time.Parse(time.RFC3339Nano, req.URL.Query().Get("time"))
			if err != nil || req.Method != http.MethodGet || req.URL.Path != "/api/v1/query" {
				t.Errorf("prometheus request: %v", err)
				http.Error(w, "invalid fixture request", http.StatusBadRequest)
				return
			}
			metrics := []string{"ccp_facility_operational_watts", "ccp_facility_unmanaged_watts", "ccp_facility_actual_managed_watts", "ccp_facility_observed_timestamp_seconds", "ccp_facility_snapshot_revision"}
			values := []string{"30000", "15000", "0", seconds(observed), "2"}
			var result []map[string]any
			for i, metric := range metrics {
				for _, timestamp := range []bool{false, true} {
					labels := map[string]string{"source_id": input.SourceID, "domain_id": d.Domain.ID, "kind": string(d.Domain.Kind), "job": "synthetic", "instance": "fixture:9090"}
					field, value := metric, values[i]
					if timestamp {
						field, value = metric+":timestamp", seconds(observed)
					} else {
						labels["__name__"] = metric
					}
					labels["ccp_adapter_field"] = field
					result = append(result, map[string]any{"metric": labels, "value": []any{json.Number(seconds(eval)), value}})
				}
			}
			if err := json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": result}}); err != nil {
				t.Error(err)
			}
		}))
		defer server.Close()
		reader, err := facility.NewPrometheusReader(server.URL, input.SourceID, d.Domain)
		if err != nil {
			t.Fatal(err)
		}
		s, err := reader.Read(ctx)
		if err != nil || s.Quality != facility.TelemetryGood || !s.ObservedAt.Equal(observed) {
			t.Fatalf("normalize Prometheus observation: %+v %v", s, err)
		}
		return s
	}
	promPower, promCooling := readProm(pp), readProm(pc)
	applyTelemetry(promPower, pckey, false, errFacilityFence)
	applyTelemetry(promPower, ppkey, true, nil)
	applyTelemetry(promCooling, pckey, true, nil)
	applyTelemetry(promPower, ppkey, false, nil)
	pp.Revision, pc.Revision = 2, 2
	promHold := newRequest(pp, pc)
	if changed, err := reconnected.reserveFacilityCandidate(ctx, promHold); !changed || err != nil {
		t.Fatalf("adapter-backed reserve: %t %v", changed, err)
	}
	if changed, err := repo.commitFacilityCandidate(ctx, promHold); !changed || err != nil {
		t.Fatalf("adapter-backed commit: %t %v", changed, err)
	}
	assertState(promHold, "COMMITTED", 2)
	overbook := newRequest(pp, pc)
	assertDenied(overbook, errFacilityCapacity)
	assertCount(overbook.AllocationID, 0)
	t.Log("facility_prometheus_candidate=PASS postgres=real http=synthetic signed_ingest=verified cross_key=denied replay=non_actuating overbudget=denied production=false")
	t.Log("facility_telemetry_candidate=PASS postgres=real signed_scope=verified monotonic=verified projection_atomic=verified outage_denied=true held_retained=true production=false")
	t.Log("facility_topology_candidate=PASS postgres=real scoped_hosts=verified full_union=verified receipt_pinned=true revoked_held=true production=false")
	t.Log("facility_qualification_candidate=PASS postgres=real non_real_denied=true receipt_pinned=true concurrent_revocation=denied held_retained=true production=false")

	// A constraint failure during the UPDATE must roll back all state changes.
	exec(`ALTER TABLE public.compute_facility_capacity_reservations ADD CONSTRAINT fixture_commit_failure
		CHECK (domain_id<>'f-commit-cooling' OR state<>'COMMITTED')`)
	pgErr = nil
	if changed, err := repo.commitFacilityCandidate(ctx, commit); changed || !errors.As(err, &pgErr) || pgErr.ConstraintName != "fixture_commit_failure" {
		t.Fatalf("expected actual commit constraint failure: %t %v", changed, err)
	}
	assertState(commit, "RESERVED", 2)
	exec("ALTER TABLE public.compute_facility_capacity_reservations DROP CONSTRAINT fixture_commit_failure")
	commitResults := make(chan result, 2)
	for _, p := range []facilityReserveRequest{commit, commit} {
		go func() {
			changed, err := repo.commitFacilityCandidate(ctx, p)
			commitResults <- result{p, changed, err}
		}()
	}
	commits := 0
	for range 2 {
		got := <-commitResults
		if got.err != nil {
			t.Fatal(got.err)
		}
		if got.created {
			commits++
		}
	}
	if commits != 1 {
		t.Fatalf("expected exactly one commit, got %d", commits)
	}
	assertState(commit, "COMMITTED", 2)
	// Exactly full domain has no free headroom, but promoting EXISTING
	// reservation is still legal and must not release a single watt.
	full := seed("g-exact-fit-power", facility.Power, 10_000)
	exact := newRequest(full)
	if created, err := repo.reserveFacilityCandidate(ctx, exact); !created || err != nil {
		t.Fatalf("exact fit reserve: %t %v", created, err)
	}
	if changed, err := repo.commitFacilityCandidate(ctx, exact); !changed || err != nil {
		t.Fatalf("exact fit commit: %t %v", changed, err)
	}
	assertState(exact, "COMMITTED", 2)
	assertDenied(newRequest(full), errFacilityCapacity)
	// Actual below the existing commitment must not be deducted again;
	// the original 10k remains charged even at zero actual.
	exec("UPDATE public.compute_facility_capacity_domains SET actual_managed_watts=9000 WHERE domain_id=$1", cp.Domain.ID)
	next := newRequest(cp, cc)
	if created, err := repo.reserveFacilityCandidate(ctx, next); !created || err != nil {
		t.Fatalf("committed capacity accounting: %t %v", created, err)
	}
	assertState(next, "RESERVED", 2)
	small := cp
	small.Watts = 1000
	overage := newRequest(small)
	exec("UPDATE public.compute_facility_capacity_domains SET actual_managed_watts=11000 WHERE domain_id=$1", cp.Domain.ID)
	assertDenied(overage, errFacilityCapacity)
	assertCount(overage.AllocationID, 0)
	exec("UPDATE public.compute_facility_capacity_domains SET actual_managed_watts=0,valid_until=clock_timestamp()-interval '1 second' WHERE domain_id=$1", cp.Domain.ID)
	if changed, err := reconnected.commitFacilityCandidate(ctx, commit); changed || err != nil {
		t.Fatalf("exact historical commit replay after reconnect and expiry: %t %v", changed, err)
	}
	assertState(commit, "COMMITTED", 2)
	if err := db.QueryRowContext(ctx, "SELECT phase,version FROM public.compute_allocations WHERE allocation_id=$1", commit.AllocationID).Scan(&phase, &version); err != nil || phase != "PENDING" || version != 1 {
		t.Fatalf("commit changed Allocation: phase=%s version=%d err=%v", phase, version, err)
	}
	t.Log("facility_commit_candidate=PASS postgres=real single_transition=verified rollback=verified committed_accounting=verified expired_replay=non_actuating production=false")
	lateDomain := seed("late-power", facility.Power, 100_000)
	late := newRequest(lateDomain)
	var lateOp string
	if err := db.QueryRowContext(ctx, `SELECT compute_operation_id FROM public.compute_operations
		WHERE allocation_id=$1 AND operation_kind='CREATE'`, late.AllocationID).Scan(&lateOp); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ClaimOperation(ctx, late.TenantID, lateOp, 1, "late-worker", time.Minute); err != nil {
		t.Fatal(err)
	}
	assertDenied(late, errFacilityFence)
	assertCount(late.AllocationID, 0)
	// A reservation that was never committed cannot be promoted after the
	// existing CREATE journal begins dispatch, even if all capacity fits.
	uncommitted := newRequest(lateDomain)
	if created, err := repo.reserveFacilityCandidate(ctx, uncommitted); !created || err != nil {
		t.Fatalf("uncommitted reserve: %t %v", created, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT create_operation_id FROM public.compute_facility_capacity_reservations
		WHERE allocation_id=$1`, uncommitted.AllocationID).Scan(&lateOp); err != nil {
		t.Fatal(err)
	}
	lateClaim, err := repo.ClaimOperation(ctx, uncommitted.TenantID, lateOp, 1, "late-worker", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	lateStarted, err := repo.StartOperation(ctx, uncommitted.TenantID, lateOp, lateClaim.Version, "late-worker", lateClaim.FenceToken)
	if err != nil {
		t.Fatal(err)
	}
	assertCommitDenied(uncommitted, errFacilityFence)
	assertState(uncommitted, "RESERVED", 2)
	var accountingState string
	if err := db.QueryRowContext(ctx, `SELECT accounting_state FROM public.compute_facility_capacity_accounting
		WHERE allocation_id=$1`, uncommitted.AllocationID).Scan(&accountingState); err != nil || accountingState != "UNKNOWN" {
		t.Fatalf("uncommitted dispatch must be UNKNOWN: %s %v", accountingState, err)
	}
	if changed, err := repo.observeFacilityCandidate(ctx, uncommitted, lateStarted.Version); !changed || err != nil {
		t.Fatalf("uncommitted dispatch audit: %t %v", changed, err)
	}

	// Existing Operation Journal is the sole source for accounting state.
	// An independent pair of domains proves projection applies to the whole
	// reservation, without decrementing actual from available a second time.
	statePower := seed("state-power", facility.Power, 30_000)
	stateCooling := seed("state-cooling", facility.Cooling, 30_000)
	held := newRequest(statePower, stateCooling)
	if created, err := repo.reserveFacilityCandidate(ctx, held); !created || err != nil {
		t.Fatalf("state reservation: created=%t err=%v", created, err)
	}
	var opID string
	if err := db.QueryRowContext(ctx, `SELECT create_operation_id FROM public.compute_facility_capacity_reservations
		WHERE allocation_id=$1 LIMIT 1`, held.AllocationID).Scan(&opID); err != nil {
		t.Fatal(err)
	}
	observe := func(r *Repository, p facilityReserveRequest, version uint64, wantCreated bool, wantErr error) {
		t.Helper()
		if created, err := r.observeFacilityCandidate(ctx, p, version); created != wantCreated || !errors.Is(err, wantErr) {
			t.Fatalf("observe version %d: created=%t err=%v, want %t %v", version, created, err, wantCreated, wantErr)
		}
	}
	assertCharges := func(reserved, committed int64) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		for _, d := range []facilityDemand{stateCooling, statePower} {
			l, err := lockFacilityDomain(ctx, tx, d)
			if err != nil {
				t.Fatal(err)
			}
			if err := readFacilityDomainCharges(ctx, tx, d, &l.snapshot); err != nil {
				t.Fatal(err)
			}
			if l.snapshot.ReservedWatts != reserved || l.snapshot.CommittedWatts != committed {
				t.Fatalf("domain %s charges: reserved=%d committed=%d, want %d/%d", d.Domain.ID,
					l.snapshot.ReservedWatts, l.snapshot.CommittedWatts, reserved, committed)
			}
		}
	}
	observe(repo, held, 1, true, nil)
	observe(repo, held, 1, false, nil)
	assertCharges(10_000, 0)
	foreign = held
	foreign.ProjectID += "-other"
	observe(repo, foreign, 1, false, errFacilityFence)
	foreign = held
	foreign.Demands = held.Demands[:1]
	observe(repo, foreign, 1, false, errFacilityFence)
	// An operation writer takes Operation before Workload. The candidate
	// must NOT wait for that row while holding Workload/Allocation locks.
	opBlocker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer opBlocker.Rollback()
	if err := opBlocker.QueryRowContext(ctx, `SELECT version FROM public.compute_operations
		WHERE compute_operation_id=$1 FOR UPDATE`, opID).Scan(&version); err != nil {
		t.Fatal(err)
	}
	pgErr = nil
	if created, err := repo.observeFacilityCandidate(ctx, held, 1); created || !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("busy Operation must fail without waiting: created=%t err=%v", created, err)
	}
	if err := opBlocker.Rollback(); err != nil {
		t.Fatal(err)
	}

	// The existing explicit commit is the only commitment authority. It
	// precedes dispatch; observing the same Operation version can now
	// append a different receipt phase without overwriting history.
	if changed, err := repo.commitFacilityCandidate(ctx, held); !changed || err != nil {
		t.Fatalf("pre-dispatch commitment: changed=%t err=%v", changed, err)
	}
	assertCharges(0, 10_000)
	observe(repo, held, 1, true, nil)
	observe(repo, held, 1, false, nil)
	claimed, err := repo.ClaimOperation(ctx, held.TenantID, opID, 1, "facility-worker", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	observe(repo, held, claimed.Version, true, nil)
	assertCharges(0, 10_000)
	started, err := repo.StartOperation(ctx, held.TenantID, opID, claimed.Version, "facility-worker", claimed.FenceToken)
	if err != nil {
		t.Fatal(err)
	}
	observe(repo, held, started.Version, true, nil)
	assertCharges(0, 10_000)
	// No evidence of GPU placement is implied by an in-flight promise.
	exec("UPDATE public.compute_facility_capacity_domains SET actual_managed_watts=8000 WHERE domain_id IN ($1,$2)", statePower.Domain.ID, stateCooling.Domain.ID)
	extraPower, extraCooling := statePower, stateCooling
	extraPower.Watts, extraCooling.Watts = 15_000, 15_000
	extra := newRequest(extraPower, extraCooling)
	if created, err := repo.reserveFacilityCandidate(ctx, extra); !created || err != nil {
		t.Fatalf("actual should not be double charged: created=%t err=%v", created, err)
	}
	assertCharges(15_000, 10_000)

	unknown, err := repo.MarkOperationUnknown(ctx, held.TenantID, opID, started.Version, "facility-worker", started.FenceToken)
	if err != nil {
		t.Fatal(err)
	}
	// Read live Operation state even before recording the audit observation.
	// Never use the earlier COMMITTED observation as known actual allowance.
	assertCharges(25_000, 0)
	// Expire evidence and advance topology while the provider result is
	// unknown. Recording the already-held promise must still be possible.
	exec("UPDATE public.compute_facility_capacity_domains SET revision=2,valid_until=clock_timestamp()-interval '1 second' WHERE domain_id IN ($1,$2)", statePower.Domain.ID, stateCooling.Domain.ID)
	observe(reconnected, held, unknown.Version, true, nil)
	observe(reconnected, held, unknown.Version, false, nil)
	observe(repo, held, started.Version, false, errFacilityFence)
	assertCharges(25_000, 0)
	// An exact replay cannot erase UNKNOWN or release the held budget.
	if changed, err := reconnected.commitFacilityCandidate(ctx, held); changed || err != nil {
		t.Fatalf("historical commit replay while unknown: %t %v", changed, err)
	}
	assertCharges(25_000, 0)
	exec("UPDATE public.compute_facility_capacity_domains SET revision=3,valid_until=clock_timestamp()+interval '1 minute' WHERE domain_id IN ($1,$2)", statePower.Domain.ID, stateCooling.Domain.ID)
	probe := statePower
	probe.Revision, probe.Watts = 3, 1_000
	// Actual is now unproven against a known committed promise: fail closed.
	assertDenied(newRequest(probe), errFacilityCapacity)
	exec("UPDATE public.compute_facility_capacity_domains SET actual_managed_watts=0 WHERE domain_id IN ($1,$2)", statePower.Domain.ID, stateCooling.Domain.ID)
	probe.Watts = 6_000
	assertDenied(newRequest(probe), errFacilityCapacity)
	assertCharges(25_000, 0)

	reconciling, err := reconnected.BeginOperationReconciliation(ctx, held.TenantID, opID, unknown.Version, "", 0, "facility-reconciler", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	observe(reconnected, held, reconciling.Version, true, nil)
	assertCharges(25_000, 0)
	obs := trustedObservation(reconciling, operation.ResourcePresent)
	if err := db.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&obs.ObservedAt); err != nil {
		t.Fatal(err)
	}
	succeeded, err := reconnected.ReconcileOperation(ctx, held.TenantID, opID, reconciling.Version,
		"facility-reconciler", reconciling.FenceToken, inspectionEvidence(reconciling, obs))
	if err != nil || succeeded.Status != operation.Succeeded {
		t.Fatalf("existing journal reconciliation: %+v %v", succeeded, err)
	}
	observe(reconnected, held, succeeded.Version, true, nil)
	observe(repo, held, reconciling.Version, false, errFacilityFence)
	observe(repo, held, succeeded.Version, false, nil)
	assertCharges(15_000, 10_000)
	assertCount(held.AllocationID, 2)
	var observedVersions int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_facility_capacity_observations
		WHERE allocation_id=$1 AND create_operation_id=$2`, held.AllocationID, opID).Scan(&observedVersions); err != nil || observedVersions != 7 {
		t.Fatalf("durable append-only projection: versions=%d err=%v", observedVersions, err)
	}
	// Neither the dispatch nor the successful Provider observation binds
	// an Allocation or certifies physical capacity readiness.
	if err := db.QueryRowContext(ctx, `SELECT phase,version FROM public.compute_allocations WHERE allocation_id=$1`,
		held.AllocationID).Scan(&phase, &version); err != nil || phase != "PENDING" || version != 1 {
		t.Fatalf("candidate unexpectedly changed Allocation: phase=%s version=%d err=%v", phase, version, err)
	}
	t.Log("facility_ledger_projection=PASS durable_create=bound pre_dispatch_commit=true live_unknown_retained=true stale_denied=true busy_operation=nowait reconnect=verified production=false")

	// Release fixtures represent the *persisted output* of the existing DRA
	// release transaction. This does not simulate DRA signature validation or
	// establish real GPU absence; the candidate consumes no caller evidence.
	rp := seed("h-release-power", facility.Power, 10_000)
	rc := seed("i-release-cooling", facility.Cooling, 10_000)
	releaseKey := provisionTelemetry(rc)
	releaseSample := makeSample(rc, 2, 10_000)
	applyTelemetry(releaseSample, releaseKey, true, nil)
	releasePayload, err := facility.CanonicalTelemetry(releaseSample)
	if err != nil {
		t.Fatal(err)
	}
	rc.Revision = 2
	release := newRequest(rp, rc)
	for _, step := range []func(context.Context, facilityReserveRequest) (bool, error){repo.reserveFacilityCandidate, repo.commitFacilityCandidate} {
		if changed, err := step(ctx, release); !changed || err != nil {
			t.Fatalf("release fixture setup: %t %v", changed, err)
		}
	}
	// Exercise the real CREATE journal; only the terminal release event and
	// its projection are fixture evidence. A RESERVED + SUCCEEDED CREATE
	// is still charged as UNKNOWN until the release result is consumed.
	finishCreate := func(p facilityReserveRequest) operation.Operation {
		t.Helper()
		var id string
		if err := db.QueryRowContext(ctx, `SELECT create_operation_id FROM public.compute_facility_capacity_reservations WHERE allocation_id=$1 LIMIT 1`, p.AllocationID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		claimed, err := repo.ClaimOperation(ctx, p.TenantID, id, 1, "release-worker", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		started, err := repo.StartOperation(ctx, p.TenantID, id, claimed.Version, "release-worker", claimed.FenceToken)
		if err != nil {
			t.Fatal(err)
		}
		unknown, err := repo.MarkOperationUnknown(ctx, p.TenantID, id, started.Version, "release-worker", started.FenceToken)
		if err != nil {
			t.Fatal(err)
		}
		reconciling, err := repo.BeginOperationReconciliation(ctx, p.TenantID, id, unknown.Version, "", 0, "release-reconciler", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		obs := trustedObservation(reconciling, operation.ResourcePresent)
		obs.ResourceID = "facility-release/job-" + randomSuffix(t)
		if err := db.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&obs.ObservedAt); err != nil {
			t.Fatal(err)
		}
		succeeded, err := repo.ReconcileOperation(ctx, p.TenantID, id, reconciling.Version, "release-reconciler", reconciling.FenceToken, inspectionEvidence(reconciling, obs))
		if err != nil || succeeded.Status != operation.Succeeded {
			t.Fatalf("create reconciliation fixture: %+v %v", succeeded, err)
		}
		return succeeded
	}
	// A Kueue quota reservation arrives only after the suspended Job CREATE.
	// Recheck the exact COMMITTED budgets, without another capacity deduction.
	ap := seed("admission-power", facility.Power, 10_000)
	ac := seed("admission-cooling", facility.Cooling, 10_000)
	admissionKey := provisionTelemetry(ac)
	applyTelemetry(makeSample(ac, 2, 10_000), admissionKey, true, nil)
	ac.Revision = 2
	admission := newRequest(ap, ac)
	for _, step := range []func(context.Context, facilityReserveRequest) (bool, error){repo.reserveFacilityCandidate, repo.commitFacilityCandidate} {
		if changed, err := step(ctx, admission); !changed || err != nil {
			t.Fatalf("admission fixture setup: %t %v", changed, err)
		}
	}
	admissionCreate := finishCreate(admission)
	ns, jobName, found := strings.Cut(admissionCreate.ProviderResourceID, "/")
	if !found {
		t.Fatal("missing Job namespace")
	}
	e := provider.KueueJobEvidence{
		TenantID:                   admission.TenantID,
		WorkloadID:                 admission.WorkloadID,
		DesiredGeneration:          1,
		Job:                        provider.KubernetesResourceRef{Namespace: ns, Name: jobName, UID: admissionCreate.ProviderResourceUID, ResourceVersion: "11"},
		JobTenantID:                admission.TenantID,
		JobWorkloadID:              admission.WorkloadID,
		JobDesiredGeneration:       1,
		KueueWorkload:              provider.KubernetesResourceRef{Namespace: ns, Name: "queue-workload", UID: "queue-uid", ResourceVersion: "22"},
		KueueOwnerJobUID:           admissionCreate.ProviderResourceUID,
		KueueClusterQueue:          "cq-facility",
		KueueQuotaReserved:         true,
		KueueQuotaCondition:        provider.KueueConditionEvidence{Status: "True"},
		KueueAdmissionCondition:    provider.KueueConditionEvidence{Status: "False", Reason: "AdmissionCheckPending"},
		KueueEvictedCondition:      provider.KueueConditionEvidence{Status: "MISSING"},
		KueuePreemptedCondition:    provider.KueueConditionEvidence{Status: "MISSING"},
		KueuePodSetAssignmentsJSON: `[{"name":"main","resourceUsage":{"cpu":"1"}}]`,
		KueueAdmissionChecksJSON:   `[{"name":"ccp-facility","state":"Pending"}]`,
		JobSuspended:               true,
		PodAbsenceObserved:         true,
	}
	// Source credentials are independently enrolled for this Provider's
	// registry cluster, namespace, queue and specific AdmissionCheck.
	var clusterScope string
	if err := db.QueryRowContext(ctx, "SELECT cluster_scope FROM public.compute_providers WHERE provider_id=$1", admission.ProviderID).Scan(&clusterScope); err != nil {
		t.Fatal(err)
	}
	publicKey, privateKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO public.compute_facility_admission_sources
		(tenant_id,provider_id,cluster_scope,namespace,source_id,key_id,check_name,cluster_queue,public_key,
		 valid_from,valid_until,maximum_age_seconds,state)
		VALUES($1,$2,$3,$4,'fixture-collector','key-1','ccp-facility','cq-facility',$5,
		 clock_timestamp()-interval '5 minutes',clock_timestamp()+interval '10 minutes',2,'ACTIVE')`,
		admission.TenantID, admission.ProviderID, clusterScope, ns, []byte(publicKey))
	sign := func(o provider.FacilityAdmissionObservation) provider.SignedFacilityAdmissionObservation {
		t.Helper()
		return provider.SignedFacilityAdmissionObservation{Observation: o, Signature: ed25519.Sign(privateKey, provider.FacilityAdmissionSigningBytes(o))}
	}
	sourceObservation := func(evidence provider.KueueJobEvidence) provider.FacilityAdmissionObservation {
		t.Helper()
		var now time.Time
		if err := db.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
			t.Fatal(err)
		}
		return provider.FacilityAdmissionObservation{
			Version: "ccp.kueue.facility-admission.v1", TenantID: admission.TenantID, ProviderID: admission.ProviderID,
			ClusterScope: clusterScope, SourceID: "fixture-collector", KeyID: "key-1",
			AllocationID: admission.AllocationID, CreateOperationID: admissionCreate.ID, RequestDigest: admissionCreate.RequestDigest,
			CheckName: "ccp-facility", ClusterQueue: "cq-facility", ObservedAt: now, Evidence: evidence,
		}
	}
	assessSigned := func(p facilityReserveRequest, signed provider.SignedFacilityAdmissionObservation, want error) {
		t.Helper()
		ok, err := repo.assessFacilityAdmissionCandidate(ctx, p, signed)
		if ok != (want == nil) || !errors.Is(err, want) {
			t.Fatalf("admission assessment: eligible=%t err=%v want=%v", ok, err, want)
		}
	}
	assess := func(p facilityReserveRequest, evidence provider.KueueJobEvidence, want error) {
		t.Helper()
		assessSigned(p, sign(sourceObservation(evidence)), want)
	}
	assess(admission, e, errFacilityFence) // missing durable Job UID pin
	binding, err := provider.NewPostgresKueueJobBindingStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := binding.PutCreatePin(ns, provider.Request{
		OperationID:       admissionCreate.ID,
		TenantID:          admissionCreate.TenantID,
		WorkloadID:        admissionCreate.WorkloadID,
		ProviderID:        admissionCreate.ProviderID,
		IdempotencyKey:    admissionCreate.IdempotencyKey,
		RequestDigest:     admissionCreate.RequestDigest,
		DesiredGeneration: admissionCreate.Generation,
		Kind:              admissionCreate.Kind,
		TargetResourceID:  admissionCreate.TargetResourceID,
		TargetResourceUID: admissionCreate.TargetResourceUID,
	}, jobName, admissionCreate.ProviderResourceUID); err != nil {
		t.Fatal(err)
	}
	assess(admission, e, nil)
	assess(admission, e, nil) // no new deduction on repeated assessment
	// The enrolled source can now issue an actual HTTPS-derived observation
	// from the durable pin; the independent capacity transaction consumes it.
	issued := exerciseFacilityAdmissionIssuer(t, ctx, binding, admissionCreate, e, clusterScope, privateKey)
	assessSigned(admission, issued, nil)
	t.Log("facility_admission_issuer=PASS postgres=real api=https_fixture durable_pin=required native_relist=verified credential_rotation=verified no_status_write=true production=false")
	// Record the actual issuer observation from two connections. The
	// Allocation lock serializes the historical decision without a new hold.
	type decisionResult struct {
		id      string
		created bool
		err     error
	}
	decisions := make(chan decisionResult, 2)
	for _, writer := range []*Repository{repo, reconnected} {
		go func(writer *Repository) {
			id, created, err := writer.recordFacilityAdmissionDecisionCandidate(ctx, admission, issued)
			decisions <- decisionResult{id, created, err}
		}(writer)
	}
	first, second := <-decisions, <-decisions
	if first.err != nil || second.err != nil || !validSHA256Digest(first.id) || first.id != second.id || first.created == second.created {
		t.Fatalf("decision replay: %+v %+v", first, second)
	}
	decisionID := first.id
	if err := reconnected.recheckFacilityAdmissionDecisionCandidate(ctx, admission, issued, decisionID); err != nil {
		t.Fatal(err)
	}
	// Canonical demand order must not change the immutable basis.
	reordered := admission
	reordered.Demands = slices.Clone(admission.Demands)
	slices.Reverse(reordered.Demands)
	if id, created, err := repo.recordFacilityAdmissionDecisionCandidate(ctx, reordered, issued); err != nil || created || id != decisionID {
		t.Fatalf("reordered decision: %s %t %v", id, created, err)
	}
	var journalCount int
	var storedPayload, storedSig, storedBasis []byte
	var storedDigest string
	if err := db.QueryRowContext(ctx, `SELECT observation_payload,signature,basis_payload,basis_digest
		FROM public.compute_facility_admission_decisions WHERE decision_id=$1
		AND allocation_id=$2 AND create_operation_id=$3 AND job_uid=$4 AND job_resource_version=$5
		AND kueue_workload_uid=$6 AND kueue_workload_resource_version=$7`,
		decisionID, admission.AllocationID, admissionCreate.ID, issued.Observation.Evidence.Job.UID,
		issued.Observation.Evidence.Job.ResourceVersion, issued.Observation.Evidence.KueueWorkload.UID,
		issued.Observation.Evidence.KueueWorkload.ResourceVersion).Scan(&storedPayload, &storedSig, &storedBasis, &storedDigest); err != nil {
		t.Fatal(err)
	}
	if string(storedPayload) != string(provider.FacilityAdmissionSigningBytes(issued.Observation)) ||
		string(storedSig) != string(issued.Signature) || storedDigest != telemetryDigest(storedBasis) {
		t.Fatal("journal does not bind exact signed snapshot and capacity basis")
	}
	for _, forbidden := range []string{
		"UPDATE public.compute_facility_admission_decisions SET valid_until=valid_until",
		"DELETE FROM public.compute_facility_admission_decisions",
		"TRUNCATE public.compute_facility_admission_decisions",
	} {
		var refusal *pgconn.PgError
		if _, err := db.ExecContext(ctx, forbidden); !errors.As(err, &refusal) || refusal.Code != "55000" {
			t.Fatalf("decision history was mutable: %s: %v", forbidden, err)
		}
	}
	assertDecisionCount := func(want int) {
		t.Helper()
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM public.compute_facility_admission_decisions WHERE allocation_id=$1", admission.AllocationID).Scan(&journalCount); err != nil || journalCount != want {
			t.Fatalf("decision count: %d want %d err %v", journalCount, want, err)
		}
	}
	assertDecisionCount(1)
	unrecorded := sign(sourceObservation(e))
	if err := repo.recheckFacilityAdmissionDecisionCandidate(ctx, admission, unrecorded, decisionID); !errors.Is(err, errFacilityFence) {
		t.Fatalf("foreign decision accepted: %v", err)
	}
	unrecordedID := telemetryDigest(append(provider.FacilityAdmissionSigningBytes(unrecorded.Observation), unrecorded.Signature...))
	if err := repo.recheckFacilityAdmissionDecisionCandidate(ctx, admission, unrecorded, unrecordedID); !errors.Is(err, errFacilityFence) {
		t.Fatalf("missing journal accepted: %v", err)
	}
	// Force an INSERT failure in the disposable candidate schema; a
	// successful capacity assessment alone must not count as a decision.
	exec("ALTER TABLE public.compute_facility_admission_decisions ADD CONSTRAINT fixture_reject_new_decision CHECK (decision_id <> '" + unrecordedID + "') NOT VALID")
	var writeRefusal *pgconn.PgError
	if id, created, err := repo.recordFacilityAdmissionDecisionCandidate(ctx, admission, unrecorded); id != "" || created || !errors.As(err, &writeRefusal) || writeRefusal.Code != "23514" {
		t.Fatalf("failed decision write returned success: %s %t %v", id, created, err)
	}
	exec("ALTER TABLE public.compute_facility_admission_decisions DROP CONSTRAINT fixture_reject_new_decision")
	assertDecisionCount(1)

	// Fresh signed telemetry can re-evaluate a previously committed exact
	// hold. A derate or outage must deny without modifying original evidence.
	applyTelemetry(makeSample(ac, 3, 10_000), admissionKey, true, nil)
	assess(admission, e, nil)
	// The renewed physical sample is still safe, but it is not the basis
	// of the historical decision. The old signature cannot mint a new row.
	if err := reconnected.recheckFacilityAdmissionDecisionCandidate(ctx, admission, issued, decisionID); !errors.Is(err, errFacilityFence) {
		t.Fatalf("changed decision basis accepted: %v", err)
	}
	if id, created, err := repo.recordFacilityAdmissionDecisionCandidate(ctx, admission, issued); !errors.Is(err, errFacilityFence) || created || id != "" {
		t.Fatalf("historical decision rewritten: %s %t %v", id, created, err)
	}
	assertDecisionCount(1)
	renewed := sign(sourceObservation(e))
	renewedID, created, err := reconnected.recordFacilityAdmissionDecisionCandidate(ctx, admission, renewed)
	if err != nil || !created || renewedID == decisionID {
		t.Fatalf("fresh decision after telemetry change: %s %t %v", renewedID, created, err)
	}
	assertDecisionCount(2)
	if err := repo.recheckFacilityAdmissionDecisionCandidate(ctx, admission, renewed, renewedID); err != nil {
		t.Fatal(err)
	}
	wrongRevision := admission
	wrongRevision.Demands = slices.Clone(admission.Demands)
	wrongRevision.Demands[1].Revision = 3
	assess(wrongRevision, e, errFacilityFence)
	applyTelemetry(makeSample(ac, 4, 9_000), admissionKey, true, nil)
	assess(admission, e, errFacilityCapacity)
	admissionOutage := makeSample(ac, 5, 0)
	admissionOutage.Quality = facility.TelemetryUnavailable
	admissionOutage.UnmanagedWatts, admissionOutage.ActualManagedWatts = nil, nil
	applyTelemetry(admissionOutage, admissionKey, true, nil)
	assess(admission, e, errFacilityFence)
	applyTelemetry(makeSample(ac, 6, 10_000), admissionKey, true, nil)
	assess(admission, e, nil)
	var pinnedCommit int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_facility_capacity_reservations
		WHERE allocation_id=$1 AND domain_id=$2 AND domain_revision=2 AND commit_domain_revision=2 AND watts=10000`,
		admission.AllocationID, ac.Domain.ID).Scan(&pinnedCommit); err != nil || pinnedCommit != 1 {
		t.Fatalf("assessment rewrote history: %d %v", pinnedCommit, err)
	}
	t.Log("facility_telemetry_refresh=PASS postgres=real expired_hold_revalidated=true immutable_origin=true source_change_denied=true derate_denied=true admission_rechecked=true production=false")
	// Exact snapshots are not reusable after expiration, even if the
	// original assessment succeeded. A fresh source signature is needed.
	receipt := sign(sourceObservation(e))
	assessSigned(admission, receipt, nil)
	expiringID, created, err := repo.recordFacilityAdmissionDecisionCandidate(ctx, admission, receipt)
	if err != nil || !created {
		t.Fatalf("record before expiration: %s %t %v", expiringID, created, err)
	}
	assertDecisionCount(3)
	tampered := sign(sourceObservation(e))
	tampered.Observation.Evidence.KueueWorkload.ResourceVersion = "altered-rv"
	assessSigned(admission, tampered, provider.ErrInvalidFacilityAdmissionEvidence)
	forged := sign(sourceObservation(e))
	forged.Signature[0] ^= 1
	assessSigned(admission, forged, provider.ErrInvalidFacilityAdmissionEvidence)
	badSource := sourceObservation(e)
	badSource.SourceID = "unregistered"
	assessSigned(admission, sign(badSource), provider.ErrInvalidFacilityAdmissionEvidence)
	badSource = sourceObservation(e)
	badSource.ClusterScope = "foreign-cluster"
	assessSigned(admission, sign(badSource), provider.ErrInvalidFacilityAdmissionEvidence)
	badSource = sourceObservation(e)
	badSource.CheckName = "other-check"
	badSource.Evidence.KueueAdmissionChecksJSON = `[{"name":"other-check","state":"Pending"}]`
	assessSigned(admission, sign(badSource), provider.ErrInvalidFacilityAdmissionEvidence)
	badSource = sourceObservation(e)
	badSource.ObservedAt = badSource.ObservedAt.Add(time.Second)
	assessSigned(admission, sign(badSource), provider.ErrInvalidFacilityAdmissionEvidence)
	badSource = sourceObservation(e)
	badSource.ObservedAt = badSource.ObservedAt.Add(-3 * time.Second)
	assessSigned(admission, sign(badSource), provider.ErrInvalidFacilityAdmissionEvidence)
	badSource = sourceObservation(e)
	badSource.CreateOperationID = "different-create"
	assessSigned(admission, sign(badSource), errFacilityFence)

	// Hold a live domain lock after initial credential verification.
	// Observe the real PostgreSQL wait, then wait for the assertion to
	// age out. A pre-lock check alone would incorrectly return eligible.
	domainBlocker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer domainBlocker.Rollback()
	if _, err := domainBlocker.ExecContext(ctx, `SELECT revision FROM public.compute_facility_capacity_domains
		WHERE domain_id=$1 AND kind=$2 FOR UPDATE`, ac.Domain.ID, ac.Domain.Kind); err != nil {
		t.Fatal(err)
	}
	pendingObservation := sign(sourceObservation(e))
	admissionResults := make(chan result, 1)
	go func() {
		ok, err := repo.assessFacilityAdmissionCandidate(ctx, admission, pendingObservation)
		admissionResults <- result{admission, ok, err}
	}()
	waitForAdmissionLock := func(pattern string) {
		t.Helper()
		for {
			var waiting int
			if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_stat_activity
				WHERE datname=current_database() AND pid<>pg_backend_pid() AND wait_event_type='Lock'
				AND query LIKE $1`, pattern).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting > 0 {
				return
			}
			select {
			case out := <-admissionResults:
				t.Fatalf("assessment returned before expected lock: %t %v", out.created, out.err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	waitForAdmissionLock("%FROM public.compute_facility_capacity_domains%")
	if _, err := db.ExecContext(ctx, "SELECT pg_sleep(2.1)"); err != nil {
		t.Fatal(err)
	}
	if err := domainBlocker.Commit(); err != nil {
		t.Fatal(err)
	}
	if out := <-admissionResults; out.created || !errors.Is(out.err, provider.ErrInvalidFacilityAdmissionEvidence) {
		t.Fatalf("expired locked assertion accepted: %t %v", out.created, out.err)
	}
	assessSigned(admission, receipt, provider.ErrInvalidFacilityAdmissionEvidence)
	if err := reconnected.recheckFacilityAdmissionDecisionCandidate(ctx, admission, receipt, expiringID); !errors.Is(err, provider.ErrInvalidFacilityAdmissionEvidence) {
		t.Fatalf("expired journal reused: %v", err)
	}
	if id, created, err := repo.recordFacilityAdmissionDecisionCandidate(ctx, admission, receipt); id != "" || created || !errors.Is(err, provider.ErrInvalidFacilityAdmissionEvidence) {
		t.Fatalf("expired journal replay: %s %t %v", id, created, err)
	}
	assertDecisionCount(3)
	assess(admission, e, nil)
	// Even the pinned suspended Job cannot turn a stale topology receipt into
	// a fresh quota-pending decision. The commitment remains fully charged.
	exec("UPDATE public.compute_facility_placement_envelopes SET topology_revision=2 WHERE allocation_id=$1", admission.AllocationID)
	assess(admission, e, errFacilityFence)
	exec("UPDATE public.compute_facility_placement_envelopes SET topology_revision=1,state='REVOKED' WHERE allocation_id=$1", admission.AllocationID)
	assess(admission, e, errFacilityFence)
	exec("UPDATE public.compute_facility_placement_envelopes SET state='ACTIVE' WHERE allocation_id=$1", admission.AllocationID)
	assess(admission, e, nil)
	assertState(admission, "COMMITTED", 2)
	wrong := e
	wrong.Job.UID, wrong.KueueOwnerJobUID = "another-job", "another-job"
	assess(admission, wrong, errFacilityFence)
	wrong = e
	wrong.KueueAdmissionCondition.Status = "Unknown"
	assess(admission, wrong, provider.ErrInvalidKueueObservation)
	wrong = e
	wrong.KueueAdmissionCondition.Status = "True"
	wrong.KueueAdmitted = true
	assess(admission, wrong, provider.ErrInvalidKueueObservation)
	wrong = e
	wrong.TenantID, wrong.JobTenantID = "foreign-tenant", "foreign-tenant"
	assess(admission, wrong, errFacilityFence)
	incomplete := admission
	incomplete.Demands = []facilityDemand{ap}
	assess(incomplete, e, errFacilityFence)
	exec(`UPDATE public.compute_facility_capacity_domains SET operational_watts=9000 WHERE domain_id=$1`, ap.Domain.ID)
	assess(admission, e, errFacilityCapacity)
	exec(`UPDATE public.compute_facility_capacity_domains SET operational_watts=10000,actual_managed_watts=NULL WHERE domain_id=$1`, ap.Domain.ID)
	assess(admission, e, errFacilityCapacity)
	exec(`UPDATE public.compute_facility_capacity_domains SET actual_managed_watts=0 WHERE domain_id=$1`, ap.Domain.ID)
	exec(`UPDATE public.compute_facility_capacity_domains SET evidence_digest='sha256:' || repeat('c',64) WHERE domain_id=$1`, ap.Domain.ID)
	assess(admission, e, errFacilityFence)
	exec(`UPDATE public.compute_facility_capacity_domains SET evidence_digest='sha256:' || repeat('a',64) WHERE domain_id=$1`, ap.Domain.ID)
	exec(`UPDATE public.compute_facility_capacity_domains SET qualification_state='REVOKED' WHERE domain_id=$1`, ac.Domain.ID)
	assess(admission, e, errFacilityFence)
	// Revocation wins the registry row lock. A newly signed, structurally
	// valid observation must see the committed revocation, not an earlier
	// policy snapshot. This changes no Allocation or capacity lifecycle.
	exec(`UPDATE public.compute_facility_capacity_domains SET qualification_state='QUALIFIED' WHERE domain_id=$1`, ac.Domain.ID)
	assess(admission, e, nil)
	revokingDecision := sign(sourceObservation(e))
	revokingID, created, err := repo.recordFacilityAdmissionDecisionCandidate(ctx, admission, revokingDecision)
	if err != nil || !created {
		t.Fatalf("record before revocation: %s %t %v", revokingID, created, err)
	}
	revokeTelemetry(ac)
	assess(admission, e, errFacilityFence)
	if err := repo.recheckFacilityAdmissionDecisionCandidate(ctx, admission, revokingDecision, revokingID); !errors.Is(err, errFacilityFence) {
		t.Fatalf("revoked telemetry decision reused: %v", err)
	}
	sourceBlocker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sourceBlocker.Rollback()
	if _, err := sourceBlocker.ExecContext(ctx, `UPDATE public.compute_facility_admission_sources SET state='REVOKED'
		WHERE tenant_id=$1 AND provider_id=$2`, admission.TenantID, admission.ProviderID); err != nil {
		t.Fatal(err)
	}
	revokedObservation := sign(sourceObservation(e))
	go func() {
		ok, err := repo.assessFacilityAdmissionCandidate(ctx, admission, revokedObservation)
		admissionResults <- result{admission, ok, err}
	}()
	waitForAdmissionLock("%FROM public.compute_facility_admission_sources%")
	if err := sourceBlocker.Commit(); err != nil {
		t.Fatal(err)
	}
	if out := <-admissionResults; out.created || !errors.Is(out.err, provider.ErrInvalidFacilityAdmissionEvidence) {
		t.Fatalf("revoked source accepted: %t %v", out.created, out.err)
	}
	assess(admission, e, provider.ErrInvalidFacilityAdmissionEvidence)
	for _, forbidden := range []string{
		"UPDATE public.compute_facility_admission_sources SET state='ACTIVE'",
		"UPDATE public.compute_facility_admission_sources SET public_key=decode(repeat('ab',32),'hex')",
		"DELETE FROM public.compute_facility_admission_sources",
		// Include the referencing table so the immutability trigger, rather
		// than the ordinary FK restriction, is exercised.
		"TRUNCATE public.compute_facility_admission_sources, public.compute_facility_admission_decisions",
	} {
		var refusal *pgconn.PgError
		if _, err := db.ExecContext(ctx, forbidden); !errors.As(err, &refusal) || refusal.Code != "55000" {
			t.Fatalf("source identity/revocation was mutable: %s: %v", forbidden, err)
		}
	}
	assertCount(admission.AllocationID, 2)
	var committed int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_facility_capacity_reservations
		WHERE allocation_id=$1 AND state='COMMITTED'`, admission.AllocationID).Scan(&committed); err != nil || committed != 2 {
		t.Fatalf("assessment changed committed budget: %d %v", committed, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT phase,version FROM public.compute_allocations WHERE allocation_id=$1`,
		admission.AllocationID).Scan(&phase, &version); err != nil || phase != "PENDING" || version != 1 {
		t.Fatalf("assessment changed Allocation: %s %d %v", phase, version, err)
	}
	assertDecisionCount(4)
	if err := repo.recheckFacilityAdmissionDecisionCandidate(ctx, admission, revokingDecision, revokingID); !errors.Is(err, provider.ErrInvalidFacilityAdmissionEvidence) {
		t.Fatalf("revoked source decision reused: %v", err)
	}
	t.Log("facility_admission_decision=PASS postgres=real exact_snapshot=bound replay=non_actuating basis_change=denied immutable=verified reconnect=verified rollback=verified revocation=denied production=false")
	t.Log("facility_admission_source=PASS postgres=real signed_scope=verified tampering=denied lock_expiry=denied concurrent_revocation=denied held_retained=true production=false")
	t.Log("facility_admission_candidate=PASS postgres=real committed_reused=true uid_pin=required denied_retained=true no_status_write=true production=false")

	releaseCreate := finishCreate(release)
	competitor := newRequest(rp, rc)
	eventID := "sha256:" + strings.Repeat("c", 64)
	assertReleaseDenied := func(p facilityReserveRequest, event string, want error) {
		t.Helper()
		if changed, err := repo.releaseFacilityCandidate(ctx, p, event); changed || !errors.Is(err, want) {
			t.Fatalf("release expected %v: %t %v", want, changed, err)
		}
	}
	assertReleaseDenied(release, eventID, errFacilityFence)
	source := prepareFacilityReleaseFixture(t, ctx, db, repo, dsn, release, releaseCreate)
	eventID = source.eventID
	assertReleaseDenied(release, eventID, errFacilityFence)
	exec("UPDATE public.compute_workloads SET observed_phase='RELEASED',observed_generation=2,version=3 WHERE workload_id=$1", release.WorkloadID)
	exec("UPDATE public.compute_allocations SET phase='RELEASED',version=3 WHERE allocation_id=$1", release.AllocationID)
	assertReleaseDenied(release, eventID, errFacilityFence)
	insertReleaseEvent := func(p facilityReserveRequest, source facilityReleaseFixture, providerID string) {
		t.Helper()
		exec(`INSERT INTO public.compute_outbox_events(event_id,producer,event_type,schema_version,tenant_id,aggregate_type,aggregate_id,aggregate_version,occurred_at,correlation_id,causation_id,payload)
		VALUES($1,'compute-control-panel','compute.allocation.released.v1',1,$2,'compute_allocation',$3,1,clock_timestamp(),$6,$7,
		jsonb_build_object('workload_id',$4::text,'allocation_id',$3::text,'provider_id',$5::text,'allocation_generation',1,'desired_generation',2,
		'allocation_version',3,'workload_version',3,'phase','RELEASED','evidence_digest','sha256:' || repeat('d',64),
		'create_operation_id',(SELECT create_operation_id FROM public.compute_facility_capacity_reservations WHERE allocation_id=$3 LIMIT 1),
		'delete_operation_id',$8::text,'driver_event_id',$9::text,'driver_payload_digest',$10::text,'predelete_snapshot_digest',$11::text))`,
			source.eventID, p.TenantID, p.AllocationID, p.WorkloadID, providerID, source.correlationID, source.causationID,
			source.deleteID, source.driverEventID, source.driverDigest, source.snapshotDigest)
	}
	insertReleaseEvent(release, source, "wrong-provider")
	assertReleaseDenied(release, eventID, errFacilityFence)
	exec("UPDATE public.compute_outbox_events SET payload=jsonb_set(payload,'{provider_id}',to_jsonb($2::text)) WHERE event_id=$1", eventID, release.ProviderID)
	exec("UPDATE public.compute_outbox_events SET payload=jsonb_set(payload,'{allocation_version}','2') WHERE event_id=$1", eventID)
	assertReleaseDenied(release, eventID, errFacilityFence)
	exec("UPDATE public.compute_outbox_events SET payload=jsonb_set(payload,'{allocation_version}','3') WHERE event_id=$1", eventID)
	exec("UPDATE public.compute_outbox_events SET payload=payload-'evidence_digest' WHERE event_id=$1", eventID)
	assertReleaseDenied(release, eventID, errFacilityFence)
	exec("UPDATE public.compute_outbox_events SET payload=jsonb_set(payload,'{evidence_digest}',to_jsonb('sha256:' || repeat('d',64))) WHERE event_id=$1", eventID)
	exec("UPDATE public.compute_outbox_events SET payload=jsonb_set(payload,'{create_operation_id}',to_jsonb('another-create'::text)) WHERE event_id=$1", eventID)
	assertReleaseDenied(release, eventID, errFacilityFence)
	exec("UPDATE public.compute_outbox_events SET payload=jsonb_set(payload,'{create_operation_id}',to_jsonb((SELECT create_operation_id FROM public.compute_facility_capacity_reservations WHERE allocation_id=$2 LIMIT 1))) WHERE event_id=$1", eventID, release.AllocationID)
	// Even a terminal-shaped event must have the producer's stable event
	// identity, the reconciled DELETE causation, and exact receipt digests.
	forgedID := "sha256:" + strings.Repeat("f", 64)
	exec("UPDATE public.compute_outbox_events SET event_id=$2 WHERE event_id=$1", eventID, forgedID)
	assertReleaseDenied(release, forgedID, errFacilityFence)
	exec("UPDATE public.compute_outbox_events SET event_id=$2 WHERE event_id=$1", forgedID, eventID)
	exec("UPDATE public.compute_outbox_events SET causation_id='forged-delete-absence' WHERE event_id=$1", eventID)
	assertReleaseDenied(release, eventID, errFacilityFence)
	exec("UPDATE public.compute_outbox_events SET causation_id=$2 WHERE event_id=$1", eventID, source.causationID)
	exec("UPDATE public.compute_outbox_events SET correlation_id='forged-correlation' WHERE event_id=$1", eventID)
	assertReleaseDenied(release, eventID, errFacilityFence)
	exec("UPDATE public.compute_outbox_events SET correlation_id=$2 WHERE event_id=$1", eventID, source.correlationID)
	exec("UPDATE public.compute_outbox_events SET payload=jsonb_set(payload,'{driver_event_id}',to_jsonb('missing-receipt'::text)) WHERE event_id=$1", eventID)
	assertReleaseDenied(release, eventID, errFacilityFence)
	exec("UPDATE public.compute_outbox_events SET payload=jsonb_set(payload,'{driver_event_id}',to_jsonb($2::text)) WHERE event_id=$1", eventID, source.driverEventID)
	exec("UPDATE public.compute_outbox_events SET payload=jsonb_set(payload,'{driver_payload_digest}',to_jsonb('sha256:' || repeat('0',64))) WHERE event_id=$1", eventID)
	assertReleaseDenied(release, eventID, errFacilityFence)
	exec("UPDATE public.compute_outbox_events SET payload=jsonb_set(payload,'{driver_payload_digest}',to_jsonb($2::text)) WHERE event_id=$1", eventID, source.driverDigest)
	exec("UPDATE public.compute_outbox_events SET payload=jsonb_set(payload,'{predelete_snapshot_digest}',to_jsonb('sha256:' || repeat('0',64))) WHERE event_id=$1", eventID)
	assertReleaseDenied(release, eventID, errFacilityFence)
	exec("UPDATE public.compute_outbox_events SET payload=jsonb_set(payload,'{predelete_snapshot_digest}',to_jsonb($2::text)) WHERE event_id=$1", eventID, source.snapshotDigest)
	// A newer DELETE version without a matching durable reconciliation
	// cannot authorize accounting release, even with a recorded receipt.
	exec("UPDATE public.compute_operations SET version=version+1 WHERE compute_operation_id=$1", source.deleteID)
	assertReleaseDenied(release, eventID, operation.ErrObservation)
	exec("UPDATE public.compute_operations SET version=version-1 WHERE compute_operation_id=$1", source.deleteID)

	// The valid event alone cannot authorize a release with nonterminal rows.
	exec("UPDATE public.compute_workloads SET observed_phase='RELEASING' WHERE workload_id=$1", release.WorkloadID)
	assertReleaseDenied(release, eventID, errFacilityFence)
	exec("UPDATE public.compute_workloads SET observed_phase='RELEASED' WHERE workload_id=$1", release.WorkloadID)

	partial := release
	partial.Demands = release.Demands[:1]
	assertReleaseDenied(partial, eventID, ErrIdempotencyConflict)
	foreignRelease := release
	foreignRelease.ProjectID += "-foreign"
	assertReleaseDenied(foreignRelease, eventID, errFacilityFence)
	assertDenied(competitor, errFacilityCapacity)
	assertState(release, "COMMITTED", 2)
	deleteBlocker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer deleteBlocker.Rollback()
	if err := deleteBlocker.QueryRowContext(ctx, "SELECT version FROM public.compute_operations WHERE compute_operation_id=$1 FOR UPDATE", source.deleteID).Scan(&version); err != nil {
		t.Fatal(err)
	}
	pgErr = nil
	if changed, err := repo.releaseFacilityCandidate(ctx, release, eventID); changed || !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("release consumer must not wait on busy DELETE: %t %v", changed, err)
	}
	if err := deleteBlocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	assertState(release, "COMMITTED", 2)

	// The original authority's terminal publication is historical; later key
	// revocation does not undo an already committed release event.
	exec(`INSERT INTO public.dra_unprepare_source_revocations(cluster_id,source_id,key_id,reason)
		VALUES($1,$2,$3,'fixture historical source retired')`, source.receipt.ClusterID, source.receipt.SourceID, source.receipt.KeyID)

	// Evidence expiry does not waive the terminal fence, nor does it prevent
	// consuming a durable terminal result. New admission still fails closed.
	exec("UPDATE public.compute_facility_capacity_domains SET revision=2,valid_until=clock_timestamp()-interval '1 second',qualification_state='REVOKED' WHERE domain_id=$1", rp.Domain.ID)
	exec("UPDATE public.compute_facility_placement_envelopes SET state='REVOKED',valid_until=clock_timestamp()-interval '1 second' WHERE allocation_id=$1", release.AllocationID)
	revokeTelemetry(rc)
	exec(`ALTER TABLE public.compute_facility_capacity_reservations ADD CONSTRAINT fixture_release_failure
		CHECK (domain_id<>'i-release-cooling' OR state<>'RELEASED')`)
	pgErr = nil
	if changed, err := repo.releaseFacilityCandidate(ctx, release, eventID); changed || !errors.As(err, &pgErr) || pgErr.ConstraintName != "fixture_release_failure" {
		t.Fatalf("expected actual release constraint failure: %t %v", changed, err)
	}
	assertState(release, "COMMITTED", 2)
	exec("ALTER TABLE public.compute_facility_capacity_reservations DROP CONSTRAINT fixture_release_failure")
	releaseResults := make(chan result, 2)
	for range 2 {
		go func() {
			changed, err := reconnected.releaseFacilityCandidate(ctx, release, eventID)
			releaseResults <- result{release, changed, err}
		}()
	}
	releases := 0
	for range 2 {
		got := <-releaseResults
		if got.err != nil {
			t.Fatal(got.err)
		}
		if got.created {
			releases++
		}
	}
	if releases != 1 {
		t.Fatalf("expected one durable release, got %d", releases)
	}
	var releasedCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_facility_capacity_reservations
		WHERE allocation_id=$1 AND state='RELEASED' AND release_event_id=$2 AND release_evidence_digest='sha256:' || repeat('d',64)
		AND released_at>=committed_at AND ((kind='POWER' AND evidence_digest='sha256:' || repeat('a',64)) OR (kind='COOLING' AND evidence_digest=$3))
		AND qualification_evidence_type='REAL' AND qualification_revision=1 AND qualification_evidence_digest='sha256:' || repeat('b',64)`, release.AllocationID, eventID, telemetryDigest(releasePayload)).Scan(&releasedCount); err != nil || releasedCount != 2 {
		t.Fatalf("release receipts %d: %v", releasedCount, err)
	}
	if changed, err := repo.releaseFacilityCandidate(ctx, release, eventID); changed || err != nil {
		t.Fatalf("historical release replay: %t %v", changed, err)
	}
	assertReleaseDenied(release, "sha256:"+strings.Repeat("a", 64), errFacilityFence)
	assertDenied(release, errFacilityFence)
	assertCommitDenied(release, errFacilityFence)
	if changed, err := repo.observeFacilityCandidate(ctx, release, releaseCreate.Version); changed || !errors.Is(err, errFacilityFence) {
		t.Fatalf("released receipt cannot be observed as a live claim: %t %v", changed, err)
	}
	competitor.Demands[0].Revision = 2
	assertDenied(competitor, errFacilityFence)
	exec("UPDATE public.compute_facility_capacity_domains SET revision=3,valid_until=clock_timestamp()+interval '1 minute' WHERE domain_id=$1", rp.Domain.ID)
	competitor.Demands[0].Revision = 3
	assertDenied(competitor, errFacilityFence)
	exec("UPDATE public.compute_facility_capacity_domains SET qualification_state='QUALIFIED',qualification_revision=2 WHERE domain_id=$1", rp.Domain.ID)
	assertDenied(competitor, errFacilityFence) // signed source still revoked
	releaseSuccessor := provisionTelemetrySource(rc, "meter-"+rc.Domain.ID+"-v2")
	newReleaseSample := makeSample(rc, 3, 10_000)
	newReleaseSample.SourceID += "-v2"
	applyTelemetry(newReleaseSample, releaseSuccessor, true, nil)
	competitor.Demands[1].Revision = 3
	// An unexpected physical load still blocks reuse even after the
	// accounting release. Only a new proven budget can authorize a claim.
	exec("UPDATE public.compute_facility_capacity_domains SET actual_managed_watts=1 WHERE domain_id=$1", rp.Domain.ID)
	assertDenied(competitor, errFacilityCapacity)
	exec("UPDATE public.compute_facility_capacity_domains SET actual_managed_watts=0 WHERE domain_id=$1", rp.Domain.ID)
	if changed, err := repo.reserveFacilityCandidate(ctx, competitor); !changed || err != nil {
		t.Fatalf("released headroom available after fresh evidence: %t %v", changed, err)
	}
	assertState(competitor, "RESERVED", 2)
	if err := db.QueryRowContext(ctx, "SELECT phase,version FROM public.compute_allocations WHERE allocation_id=$1", release.AllocationID).Scan(&phase, &version); err != nil || phase != "RELEASED" || version != 3 {
		t.Fatalf("consumer changed source allocation: phase=%s version=%d err=%v", phase, version, err)
	}
	// A reservation that never reached COMMITTED is still charged until a
	// terminal result, then released with no invented commitment timestamp.
	reservedCreate := finishCreate(competitor)
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_facility_capacity_accounting WHERE allocation_id=$1 AND accounting_state='UNKNOWN'`, competitor.AllocationID).Scan(&releasedCount); err != nil || releasedCount != 2 {
		t.Fatalf("pre-terminal reserved UNKNOWN must remain charged: %d %v", releasedCount, err)
	}
	reservedSource := prepareFacilityReleaseFixture(t, ctx, db, repo, dsn, competitor, reservedCreate)
	reservedEvent := reservedSource.eventID
	exec("UPDATE public.compute_workloads SET observed_phase='RELEASED',observed_generation=2,version=3 WHERE workload_id=$1", competitor.WorkloadID)
	exec("UPDATE public.compute_allocations SET phase='RELEASED',version=3 WHERE allocation_id=$1", competitor.AllocationID)
	assertReleaseDenied(competitor, reservedEvent, errFacilityFence)
	insertReleaseEvent(competitor, reservedSource, competitor.ProviderID)
	if changed, err := repo.releaseFacilityCandidate(ctx, competitor, reservedEvent); !changed || err != nil {
		t.Fatalf("terminal reserved release: %t %v", changed, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_facility_capacity_reservations
		WHERE allocation_id=$1 AND state='RELEASED' AND committed_at IS NULL AND release_event_id=$2`,
		competitor.AllocationID, reservedEvent).Scan(&releasedCount); err != nil || releasedCount != 2 {
		t.Fatalf("reserved release receipts %d: %v", releasedCount, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_facility_capacity_accounting WHERE allocation_id=$1 AND accounting_state='RELEASED'`, competitor.AllocationID).Scan(&releasedCount); err != nil || releasedCount != 2 {
		t.Fatalf("terminal release must override derived UNKNOWN accounting: %d %v", releasedCount, err)
	}
	if changed, err := repo.reserveFacilityCandidate(ctx, newRequest(competitor.Demands...)); !changed || err != nil {
		t.Fatalf("released UNKNOWN capacity reusable only with fresh budget: %t %v", changed, err)
	}
	t.Log("facility_release_lineage=PASS deterministic_id=true durable_delete=true exact_receipt=true forged_denied=true historical_revocation=non_actuating production=false")
	t.Log("facility_release_candidate=PASS postgres=real terminal_outbox=verified rollback=verified exact_replay=verified fresh_reuse=verified production=false")
	// Existing restricted runtime logins must receive no raw facility grants.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SET LOCAL ROLE ccp_kueue_job_binding"); err != nil {
		t.Fatal(err)
	}
	pgErr = nil
	if _, err := tx.ExecContext(ctx, "SELECT count(*) FROM public.compute_facility_capacity_reservations"); !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("restricted role unexpectedly allowed raw facility access: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"SELECT count(*) FROM public.compute_facility_placement_envelopes",
		"SELECT count(*) FROM public.compute_facility_admission_sources",
		"SELECT count(*) FROM public.compute_facility_admission_decisions",
		"SELECT count(*) FROM public.compute_facility_telemetry_samples",
		"SELECT count(*) FROM public.compute_facility_telemetry_sources",
		"UPDATE public.compute_facility_telemetry_sources SET state='REVOKED'",
		"SELECT count(*) FROM public.compute_facility_capacity_accounting",
		"SELECT count(*) FROM public.compute_facility_capacity_observations",
	} {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, "SET LOCAL ROLE ccp_kueue_job_binding"); err != nil {
			t.Fatal(err)
		}
		pgErr = nil
		if _, err := tx.ExecContext(ctx, query); !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Fatalf("restricted role unexpectedly allowed facility projection access: %v", err)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
	}
	t.Log("facility_ledger_candidate=PASS postgres=real global_lock=observed atomic_rollback=verified replay=verified expired_retained=true restricted_read=denied production=false")
}
