package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/outbox"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/recovery"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

// The broker fixture ACKs publication without delivering a wake-up. The
// durable Operation, not this test double's process memory, must drive work.
type deleteSweepPublisher struct{ events map[string]bool }

func (p deleteSweepPublisher) Publish(_ context.Context, e postgres.OutboxEvent) error {
	p.events[e.ID] = true
	return nil
}

type deleteSweepAdapter struct {
	provider.Adapter
	applies, inspections map[string]int
}

func (a deleteSweepAdapter) Apply(ctx context.Context, req provider.Request) (provider.Acknowledgement, error) {
	a.applies[req.OperationID]++
	return a.Adapter.Apply(ctx, req)
}

func (a deleteSweepAdapter) Inspect(ctx context.Context, req provider.Request) (operation.Observation, error) {
	a.inspections[req.OperationID]++
	return a.Adapter.Inspect(ctx, req)
}

func TestAcceptedDeleteSweepPostgres(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("requires disposable migrated PostgreSQL")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	repo, err := postgres.NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	suffix := "-" + hex.EncodeToString(random[:])
	tenant := "delete-sweep" + suffix
	reg := relistProviderRegistration()
	reg.ProviderID += suffix
	if _, created, err := repo.RegisterProvider(ctx, reg); err != nil || !created {
		t.Fatalf("register: %t %v", created, err)
	}
	fake := provider.NewFakeProvider()
	adapter := deleteSweepAdapter{Adapter: fake, applies: map[string]int{}, inspections: map[string]int{}}
	config := map[string]recovery.RegisteredProvider{reg.ProviderID: {
		Adapter: adapter, ClusterScope: reg.ClusterScope, Source: reg.AdapterSource,
		AdapterVersion: reg.AdapterVersion, CapabilityDigest: reg.CapabilityDigest,
	}}
	worker, err := recovery.NewWorker(repo, config)
	if err != nil {
		t.Fatal(err)
	}
	type fixture struct {
		o                      operation.Operation
		eventID, workloadEvent string
		req                    provider.Request
	}
	accept := func(label, tenantID string) fixture {
		t.Helper()
		name := label + suffix
		p, err := relistAcceptanceParams()
		if err != nil {
			t.Fatal(err)
		}
		p.Workload.TenantID = tenantID
		p.Workload.WorkloadID += name
		p.Workload.EventID += name
		p.Workload.IdempotencyKey += name
		p.AllocationID += name
		p.ProviderID = reg.ProviderID
		p.Operation.TenantID = tenantID
		p.Operation.WorkloadID = p.Workload.WorkloadID
		p.Operation.AllocationID = p.AllocationID
		p.Operation.ProviderID = p.ProviderID
		p.Operation.ID += name
		p.Operation.IdempotencyKey += name
		p.OperationEventID += name
		created, _, err := submitRelistCreate(ctx, repo, fake, p)
		if err != nil {
			t.Fatal(err)
		}
		create, err := worker.RecoverUnknown(ctx, tenantID, created.OperationID, "fixture-create", time.Minute)
		if err != nil || create.Status != operation.Succeeded {
			t.Fatalf("CREATE recover: %s %v", create.Status, err)
		}
		input := postgres.AcceptWorkloadDeleteParams{
			Scope: postgres.WorkloadDeleteScope{ProjectID: p.Workload.ProjectID, OwnerService: p.Workload.OwnerService,
				OwnerResourceType: p.Workload.OwnerResourceType, OwnerResourceID: p.Workload.OwnerResourceID},
			Operation: operation.Operation{
				ID: "sweep-delete-" + name, TenantID: tenantID, WorkloadID: create.WorkloadID, ProviderID: create.ProviderID,
				IdempotencyKey: "sweep-delete-key-" + name, RequestDigest: create.RequestDigest,
				Generation: create.Generation + 1, Version: 1, Kind: operation.Delete, Status: operation.Pending,
				TargetResourceID: create.ProviderResourceID, TargetResourceUID: create.ProviderResourceUID,
			},
			CreateOperationID: create.ID, WorkloadEventID: "sweep-workload-" + name,
			OperationEventID: "sweep-event-" + name, CorrelationID: "sweep-correlation-" + name,
		}
		o, accepted, err := repo.AcceptWorkloadDelete(ctx, input)
		if err != nil || !accepted {
			t.Fatalf("DELETE accept: %t %v", accepted, err)
		}
		return fixture{o: o, eventID: input.OperationEventID, workloadEvent: input.WorkloadEventID, req: provider.Request{
			OperationID: o.ID, TenantID: o.TenantID, WorkloadID: o.WorkloadID, ProviderID: o.ProviderID,
			IdempotencyKey: o.IdempotencyKey, RequestDigest: o.RequestDigest, Kind: o.Kind, DesiredGeneration: o.Generation,
			TargetResourceID: o.TargetResourceID, TargetResourceUID: o.TargetResourceUID,
		}}
	}
	corrupt := accept("a-corrupt", tenant)
	published := accept("b-published", tenant)
	unknown := accept("c-unknown", tenant)
	expired := accept("d-expired", tenant)
	active := accept("e-active", tenant)
	noEffect := accept("f-no-effect", tenant)
	foreign := accept("x-foreign", tenant+"-foreign")

	// Exercise the real Outbox publisher: its ACK is not a consumer ACK.
	broker := deleteSweepPublisher{events: map[string]bool{}}
	publisher, err := outbox.NewDispatcher(repo, broker, 0)
	if err != nil {
		t.Fatal(err)
	}
	drained := false
	for range 100 {
		worked, err := publisher.DispatchOnce(ctx, tenant, "fixture-publisher", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if !worked {
			drained = true
			break
		}
	}
	if !drained || !broker.events[published.eventID] || broker.events[foreign.eventID] {
		t.Fatal("outbox did not ACK exactly the intended tenant's publication")
	}
	unpublished := accept("g-unpublished", tenant)
	if _, err := repo.BeginProviderDrain(ctx, reg.ProviderID, 1, "TEST_DRAIN"); err != nil {
		t.Fatal(err)
	}
	old, err := recovery.NewDeleteDispatcher(repo, config)
	if err != nil {
		t.Fatal(err)
	}
	fake.LoseNextAcknowledgement()
	lost, err := old.ReconcileEvent(ctx, tenant, unknown.eventID, "lost-ack", time.Minute)
	if !errors.Is(err, provider.ErrAcknowledgementLost) || lost.Status != operation.Unknown {
		t.Fatalf("lost ACK: %s %v", lost.Status, err)
	}
	claim := func(f fixture, owner string) operation.Operation {
		t.Helper()
		o, err := repo.ClaimAcceptedDelete(ctx, tenant, f.o.ID, f.eventID, f.o.Version, owner, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	start := func(f fixture, owner string) operation.Operation {
		t.Helper()
		claimed := claim(f, owner)
		o, err := repo.StartAcceptedDelete(ctx, tenant, f.o.ID, f.eventID, claimed.Version, owner, claimed.FenceToken)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	inflight := start(expired, "crashed-after-effect")
	if _, err := adapter.Apply(ctx, expired.req); err != nil {
		t.Fatal(err)
	}
	// Simulate the passage of the database lease after a process dies between
	// the external effect and journal write. No second Apply is allowed.
	if _, err := db.ExecContext(ctx, `UPDATE public.compute_operations SET lease_expires_at=clock_timestamp()-interval '1 second'
		WHERE tenant_id=$1 AND compute_operation_id=$2`, tenant, expired.o.ID); err != nil {
		t.Fatal(err)
	}
	activeLease := claim(active, "still-live")
	unapplied := start(noEffect, "no-effect")
	if err := fake.DeclareNotAppliedFinal(noEffect.req); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.MarkOperationUnknown(ctx, tenant, noEffect.o.ID, unapplied.Version, "no-effect", unapplied.FenceToken); err != nil {
		t.Fatal(err)
	}
	// A malformed early event must be reported, without starving later IDs.
	if _, err := db.ExecContext(ctx, `UPDATE public.compute_outbox_events SET payload=jsonb_set(payload,'{target_resource_uid}','"changed"')
		WHERE event_id=$1`, corrupt.workloadEvent); err != nil {
		t.Fatal(err)
	}
	recorded := published.o
	recorded.ID += "-recorded"
	recorded.IdempotencyKey += "-recorded"
	recorded.RequestDigest, err = postgres.DigestRequest([]byte(`{"fixture":"recorded-only"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, created, err := repo.CreateOperation(ctx, recorded, "recorded"+suffix, "recorded"+suffix); err != nil || !created {
		t.Fatalf("recorded-only: %t %v", created, err)
	}

	// New repository connection and dispatcher: nothing relies on the old
	// worker surviving, or on a broker replay.
	freshDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer freshDB.Close()
	fresh, err := postgres.NewRepository(freshDB)
	if err != nil {
		t.Fatal(err)
	}
	d, err := recovery.NewDeleteDispatcher(fresh, config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ReconcileEvent(ctx, tenant, active.eventID, "other", time.Minute); !errors.Is(err, operation.ErrLeaseActive) {
		t.Fatalf("active lease was not fenced: %v", err)
	}
	for _, limit := range []int{0, 101} {
		if _, err := d.SweepPage(ctx, tenant, "", "sweep", time.Minute, limit); !errors.Is(err, operation.ErrInvalid) {
			t.Fatalf("invalid page limit: %v", err)
		}
	}
	page := func(cursor string, limit int) []recovery.DeleteWakeupResult {
		t.Helper()
		rows, err := d.SweepPage(ctx, tenant, cursor, "sweep", time.Minute, limit)
		if err != nil || len(rows) > limit {
			t.Fatalf("sweep page: %d %v", len(rows), err)
		}
		return rows
	}
	check := func(row recovery.DeleteWakeupResult, f fixture, status operation.Status) {
		t.Helper()
		if row.EventID != f.eventID || row.Err != nil || row.Operation.ID != f.o.ID || row.Operation.Status != status {
			t.Fatalf("event %s: got %s/%s/%v want %s", f.eventID, row.EventID, row.Operation.Status, row.Err, status)
		}
	}
	first := page("", 2)
	if len(first) != 2 || first[0].EventID != corrupt.eventID || !errors.Is(first[0].Err, postgres.ErrAcceptanceIncomplete) {
		t.Fatalf("corrupt event blocked or escaped validation: %+v", first)
	}
	check(first[1], published, operation.Unknown)
	second := page(first[1].EventID, 2)
	if len(second) != 2 {
		t.Fatalf("second page: %d", len(second))
	}
	check(second[0], unknown, operation.Succeeded)
	check(second[1], expired, operation.Succeeded)
	if second[1].Operation.FenceToken <= inflight.FenceToken {
		t.Fatal("expired lease recovered without a new fence")
	}
	third := page(second[1].EventID, 2)
	if len(third) != 2 {
		t.Fatalf("third page: %d", len(third))
	}
	check(third[0], noEffect, operation.Pending)
	check(third[1], unpublished, operation.Unknown)
	if adapter.applies[noEffect.o.ID] != 0 || len(page(third[1].EventID, 2)) != 0 {
		t.Fatal("same-page retry or out-of-scope event")
	}

	// Rewind only at the next sweep. A provider-confirmed no-effect may
	// dispatch now, whereas UNKNOWN/expired work above is inspect-only.
	next := page("", 100)
	if len(next) != 4 || !errors.Is(next[0].Err, postgres.ErrAcceptanceIncomplete) {
		t.Fatalf("next sweep: %+v", next)
	}
	check(next[1], published, operation.Succeeded)
	check(next[2], noEffect, operation.Unknown)
	check(next[3], unpublished, operation.Succeeded)
	last := page("", 100)
	if len(last) != 2 || !errors.Is(last[0].Err, postgres.ErrAcceptanceIncomplete) {
		t.Fatalf("last sweep: %+v", last)
	}
	check(last[1], noEffect, operation.Succeeded)
	remaining := page("", 100)
	if len(remaining) != 1 || remaining[0].EventID != corrupt.eventID {
		t.Fatalf("terminal/active/recorded-only event resurfaced: %+v", remaining)
	}
	for _, f := range []fixture{published, unknown, expired, noEffect, unpublished} {
		if adapter.applies[f.o.ID] != 1 {
			t.Fatalf("operation %s Apply count=%d", f.o.ID, adapter.applies[f.o.ID])
		}
		details, err := repo.GetWorkloadDetails(ctx, tenant, f.o.WorkloadID)
		if err != nil || details.Workload.ObservedPhase != "RELEASING" || len(details.Allocations) != 1 || details.Allocations[0].Phase != "RELEASING" {
			t.Fatalf("absence falsely became RELEASED for %s: %v", f.o.ID, err)
		}
	}
	for _, f := range []fixture{corrupt, foreign, active} {
		stored, err := repo.GetOperation(ctx, f.o.TenantID, f.o.ID)
		want := f.o
		if f.o.ID == active.o.ID {
			want = activeLease
		}
		if err != nil || stored.Status != want.Status || stored.Version != want.Version || stored.FenceToken != want.FenceToken ||
			adapter.applies[f.o.ID] != 0 || adapter.inspections[f.o.ID] != 0 {
			t.Fatalf("ineligible operation mutated: %s %v", f.o.ID, err)
		}
	}
	var delivery string
	if err := db.QueryRowContext(ctx, "SELECT delivery_state FROM public.compute_outbox_events WHERE event_id=$1", unpublished.eventID).Scan(&delivery); err != nil || delivery != "PENDING" {
		t.Fatalf("sweep forged publisher ACK: %q %v", delivery, err)
	}
	// The periodic runner must survive a real query deadline, advance past
	// the corrupt event, and revisit a recovered PENDING operation only
	// after the cursor wraps. Let the previously active lease expire and
	// provide authoritative no-effect evidence. No broker replay is used.
	if err := fake.DeclareNotAppliedFinal(active.req); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE public.compute_operations SET lease_expires_at=clock_timestamp()-interval '1 second'
		WHERE tenant_id=$1 AND compute_operation_id=$2`, tenant, active.o.ID); err != nil {
		t.Fatal(err)
	}
	cfg := recovery.DeleteSweepConfig{
		TenantID: tenant, Owner: "periodic-sweep", LeaseTTL: time.Minute,
		PageTimeout: time.Second, Interval: 10 * time.Millisecond, PageSize: 1,
	}
	for _, bad := range []recovery.DeleteSweepConfig{
		{}, {TenantID: tenant, Owner: cfg.Owner, LeaseTTL: cfg.LeaseTTL, PageTimeout: 2 * time.Minute, Interval: cfg.Interval, PageSize: 1},
		{TenantID: tenant, Owner: cfg.Owner, LeaseTTL: cfg.LeaseTTL, PageTimeout: cfg.PageTimeout, Interval: 0, PageSize: 1},
		{TenantID: tenant, Owner: cfg.Owner, LeaseTTL: cfg.LeaseTTL, PageTimeout: cfg.PageTimeout, Interval: cfg.Interval, PageSize: 101},
	} {
		if err := d.RunSweep(ctx, bad, func([]recovery.DeleteWakeupResult, error) { t.Fatal("invalid runner called report") }); !errors.Is(err, recovery.ErrInvalidConfiguration) {
			t.Fatalf("invalid sweep config: %v", err)
		}
	}
	if err := d.RunSweep(ctx, cfg, nil); !errors.Is(err, recovery.ErrInvalidConfiguration) {
		t.Fatalf("missing reporter: %v", err)
	}
	lock, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(ctx, "LOCK TABLE public.compute_outbox_events IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	sweepCtx, stop := context.WithCancel(ctx)
	defer stop()
	reports := 0
	var lastReport time.Time
	err = d.RunSweep(sweepCtx, cfg, func(rows []recovery.DeleteWakeupResult, err error) {
		if !lastReport.IsZero() && time.Since(lastReport) < cfg.Interval {
			t.Fatal("periodic scan skipped its post-page delay")
		}
		lastReport = time.Now()
		reports++
		switch reports {
		case 1:
			if !errors.Is(err, context.DeadlineExceeded) || len(rows) != 0 {
				t.Fatalf("locked database did not produce a bounded query deadline: %v/%d", err, len(rows))
			}
			if err := lock.Rollback(); err != nil {
				t.Fatal(err)
			}
		case 2, 5, 8:
			if err != nil || len(rows) != 1 || rows[0].EventID != corrupt.eventID || !errors.Is(rows[0].Err, postgres.ErrAcceptanceIncomplete) {
				t.Fatalf("report %d: corrupt candidate was not isolated: %+v/%v", reports, rows, err)
			}
		case 3, 6, 9:
			if err != nil || len(rows) != 1 {
				t.Fatalf("report %d: active candidate not found: %+v/%v", reports, rows, err)
			}
			want := map[int]operation.Status{3: operation.Pending, 6: operation.Unknown, 9: operation.Succeeded}[reports]
			check(rows[0], active, want)
			if reports == 3 && (adapter.applies[active.o.ID] != 0 || rows[0].Operation.FenceToken <= activeLease.FenceToken) {
				t.Fatal("expired LEASED operation dispatched instead of inspecting with a new fence")
			}
			if reports == 9 {
				stop()
			}
		case 4, 7:
			if err != nil || len(rows) != 0 {
				t.Fatalf("report %d: cursor did not reach the end: %+v/%v", reports, rows, err)
			}
		default:
			t.Fatal("runner ignored cancellation")
		}
	})
	if !errors.Is(err, context.Canceled) || reports != 9 || adapter.applies[active.o.ID] != 1 || adapter.inspections[active.o.ID] != 2 {
		t.Fatalf("periodic runner did not stop safely: %v reports=%d Apply=%d Inspect=%d", err, reports, adapter.applies[active.o.ID], adapter.inspections[active.o.ID])
	}
	details, err := repo.GetWorkloadDetails(ctx, tenant, active.o.WorkloadID)
	if err != nil || details.Workload.ObservedPhase != "RELEASING" || len(details.Allocations) != 1 || details.Allocations[0].Phase != "RELEASING" {
		t.Fatalf("periodic sweep falsely committed resource release: %v", err)
	}
	t.Log("accepted_delete_runner_pg=PASS postgres=real query_deadline=bounded retry=delayed cursor=rotated corrupt=isolated expired=inspect_first no_effect=retry cancellation=stopped release=RELEASING physical_gpu=false")
	t.Log("accepted_delete_sweep_pg=PASS postgres=real publication=ACKED fixture_broker=true pending_published=processed unpublished=processed expired=inspect_only active=excluded corrupt=isolated pagination=bounded no_effect=retry tenant=isolated release=RELEASING physical_gpu=false")
}
