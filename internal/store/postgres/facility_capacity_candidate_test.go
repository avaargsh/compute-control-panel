package postgres

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity/facility"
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
			 unmanaged_watts,actual_managed_watts,evidence_digest,valid_until)
			VALUES($1,$2,1,$3,$3,$3,0,0,0,'sha256:' || repeat('a',64),clock_timestamp()+interval '10 minutes')`, id, kind, limit)
		return facilityDemand{Domain: facility.Domain{ID: id, Kind: kind}, Revision: 1, Watts: 10_000}
	}
	newRequest := func(demands ...facilityDemand) facilityReserveRequest {
		t.Helper()
		p := registeredAcceptanceFixture(t, repo, ctx, "tenant-facility-"+randomSuffix(t),
			"workload-"+randomSuffix(t), "op-"+randomSuffix(t), "event-"+randomSuffix(t))
		if _, created, err := repo.AcceptWorkload(ctx, p); err != nil || !created {
			t.Fatalf("accept fixture: %t %v", created, err)
		}
		w := p.Workload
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
	assertState(exact, "COMMITTED", 1)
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
	t.Log("facility_ledger_candidate=PASS postgres=real global_lock=observed atomic_rollback=verified replay=verified expired_retained=true restricted_read=denied production=false")
}
