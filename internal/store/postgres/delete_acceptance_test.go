package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

func acceptDeleteFixture(t *testing.T, repo *Repository, ctx context.Context, complete bool) (WorkloadAcceptance, AcceptWorkloadDeleteParams) {
	t.Helper()
	suffix := randomSuffix(t)
	p := registeredAcceptanceFixture(t, repo, ctx, "tenant-delete-"+suffix,
		"workload-"+suffix, "create-"+suffix, "event-create-"+suffix)
	a, created, err := repo.AcceptWorkload(ctx, p)
	if err != nil || !created {
		t.Fatalf("accept create: %v %v", created, err)
	}
	o := a.Operation
	obs := trustedObservation(o, operation.ResourcePresent)
	if complete {
		o = reconcileDeleteFixture(t, repo, ctx, o, operation.ResourcePresent)
		obs.ResourceID, obs.ResourceUID = o.ProviderResourceID, o.ProviderResourceUID
	}
	return a, AcceptWorkloadDeleteParams{
		Scope: WorkloadDeleteScope{ProjectID: p.Workload.ProjectID, OwnerService: p.Workload.OwnerService,
			OwnerResourceType: p.Workload.OwnerResourceType, OwnerResourceID: p.Workload.OwnerResourceID},
		CreateOperationID: a.Operation.ID, WorkloadEventID: "event-workload-delete-" + suffix,
		OperationEventID: "event-operation-delete-" + suffix, CorrelationID: "corr-" + suffix,
		Operation: operation.Operation{
			ID: "operation-delete-" + suffix, TenantID: a.Workload.TenantID,
			WorkloadID: a.Workload.WorkloadID, ProviderID: a.Allocation.ProviderID,
			IdempotencyKey: "delete-" + suffix, RequestDigest: "sha256:" + strings.Repeat("d", 64),
			Generation: 2, Version: 1, Kind: operation.Delete, Status: operation.Pending,
			TargetResourceID: obs.ResourceID, TargetResourceUID: obs.ResourceUID,
		},
	}
}

func reconcileDeleteFixture(t *testing.T, repo *Repository, ctx context.Context, o operation.Operation, result operation.ObservationResult) operation.Operation {
	t.Helper()
	claimed, err := repo.ClaimOperation(ctx, o.TenantID, o.ID, o.Version, "fixture-worker", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	started, err := repo.StartOperation(ctx, o.TenantID, o.ID, claimed.Version, "fixture-worker", claimed.FenceToken)
	if err != nil {
		t.Fatal(err)
	}
	unknown, err := repo.MarkOperationUnknown(ctx, o.TenantID, o.ID, started.Version, "fixture-worker", started.FenceToken)
	if err != nil {
		t.Fatal(err)
	}
	reconciling, err := repo.BeginOperationReconciliation(ctx, o.TenantID, o.ID, unknown.Version, "", 0, "reconciler", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	obs := trustedObservation(reconciling, result)
	if result == operation.TargetAbsent {
		obs.TargetResourceID, obs.TargetResourceUID = o.TargetResourceID, o.TargetResourceUID
	}
	next, err := repo.ReconcileOperation(ctx, o.TenantID, o.ID, reconciling.Version, "reconciler", reconciling.FenceToken, inspectionEvidence(o, obs))
	if err != nil || next.Status != operation.Succeeded {
		t.Fatalf("reconcile: %+v %v", next, err)
	}
	return next
}

func checkDeleteProjection(t *testing.T, db *sql.DB, ctx context.Context, a WorkloadAcceptance, generation int64, desired, workloadPhase, allocationPhase string, version int64) {
	t.Helper()
	var gen, allocGen, wVersion, aVersion int64
	var state, wPhase, aPhase, latestID string
	err := db.QueryRowContext(ctx, `SELECT w.desired_generation,w.desired_state,w.observed_phase,w.version,
		w.latest_allocation_id,a.desired_generation,a.phase,a.version
		FROM public.compute_workloads w JOIN public.compute_allocations a
		ON a.tenant_id=w.tenant_id AND a.workload_id=w.workload_id
		WHERE w.tenant_id=$1 AND w.workload_id=$2 AND a.allocation_id=$3`,
		a.Workload.TenantID, a.Workload.WorkloadID, a.Allocation.AllocationID).
		Scan(&gen, &state, &wPhase, &wVersion, &latestID, &allocGen, &aPhase, &aVersion)
	if err != nil || gen != generation || allocGen != 1 || latestID != a.Allocation.AllocationID ||
		state != desired || wPhase != workloadPhase || aPhase != allocationPhase || wVersion != version || aVersion != version {
		t.Fatalf("projection gen=%d/%d phases=%s/%s/%s versions=%d/%d latest=%s err=%v", gen, allocGen, state, wPhase, aPhase, wVersion, aVersion, latestID, err)
	}
}

func checkDeleteEvents(t *testing.T, db *sql.DB, ctx context.Context, p AcceptWorkloadDeleteParams, expected int) {
	t.Helper()
	var n int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_outbox_events
		WHERE tenant_id=$1 AND payload->>'operation_id'=$2 AND event_type IN ($3,$4)`,
		p.Operation.TenantID, p.Operation.ID, workloadDeleteRequestedV1, operationPendingV1).Scan(&n)
	if err != nil || n != expected {
		t.Fatalf("delete events=%d expected=%d err=%v", n, expected, err)
	}
}

func TestAcceptWorkloadDeleteAtomicAndReconcilesWithoutRelease(t *testing.T) {
	db := openIntegrationDB(t)
	repo, _ := NewRepository(db)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a, p := acceptDeleteFixture(t, repo, ctx, true)
	// Drain must reject new capacity, not prevent teardown of existing Jobs.
	if _, err := repo.BeginProviderDrain(ctx, a.Allocation.ProviderID, 1, "PLANNED_MAINTENANCE"); err != nil {
		t.Fatal(err)
	}
	checkDeleteProjection(t, db, ctx, a, 1, "ACTIVE", "ACCEPTED", "PENDING", 1)
	got, created, err := repo.AcceptWorkloadDelete(ctx, p)
	if err != nil || !created || got != p.Operation {
		t.Fatalf("delete acceptance: %+v %v %v", got, created, err)
	}
	checkDeleteProjection(t, db, ctx, a, 2, "DELETE_REQUESTED", "RELEASING", "RELEASING", 2)
	checkDeleteEvents(t, db, ctx, p, 2)
	var eventSequence, opSequence int64
	var allocationID, createID, targetUID string
	err = db.QueryRowContext(ctx, `SELECT w.aggregate_version,d.aggregate_version,
		d.payload->>'historical_allocation_id', d.payload->>'create_operation_id', d.payload->>'target_resource_uid'
		FROM public.compute_outbox_events d JOIN public.compute_outbox_events w
		ON w.event_id=d.causation_id AND w.tenant_id=d.tenant_id
		WHERE d.event_id=$1 AND w.event_id=$2`, p.OperationEventID, p.WorkloadEventID).
		Scan(&eventSequence, &opSequence, &allocationID, &createID, &targetUID)
	if err != nil || eventSequence != 2 || opSequence != 1 || allocationID != a.Allocation.AllocationID ||
		createID != p.CreateOperationID || targetUID != got.TargetResourceUID {
		t.Fatalf("outbox sequence/link %d/%d %s %s %s err=%v", eventSequence, opSequence, allocationID, createID, targetUID, err)
	}

	// Recovery identifies exact target absence, not physical release.
	finished := reconcileDeleteFixture(t, repo, ctx, got, operation.TargetAbsent)
	checkDeleteProjection(t, db, ctx, a, 2, "DELETE_REQUESTED", "RELEASING", "RELEASING", 2)
	absent, evidence, err := repo.ReadDurableDeleteAbsence(ctx, got.TenantID, got.ID)
	if err != nil || absent.Status != operation.Succeeded || evidence.Observation.TargetResourceUID != got.TargetResourceUID {
		t.Fatalf("durable absence: %+v %+v %v", absent, evidence, err)
	}
	create, err := repo.GetOperation(ctx, a.Operation.TenantID, a.Operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	fence := ReleaseCommitFence{TenantID: got.TenantID, WorkloadID: got.WorkloadID, AllocationID: a.Allocation.AllocationID,
		ProviderID: got.ProviderID, CreateOperationID: create.ID, DeleteOperationID: got.ID,
		TargetResourceID: got.TargetResourceID, TargetResourceUID: got.TargetResourceUID, AllocationGeneration: 1,
		DeleteGeneration: 2, WorkloadVersion: 2, AllocationVersion: 2, CreateOperationVersion: int64(create.Version),
		DeleteOperationVersion: int64(finished.Version)}
	if err := ValidateReleaseCommitFence(ctx, tx, fence); err != nil {
		t.Fatalf("release fence not consumable: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	// The same idempotency key remains replayable after successful Inspect,
	// even when a new request process generated fresh IDs.
	restarted, _ := NewRepository(db)
	replay := p
	replay.Operation.ID += "-retry"
	replay.WorkloadEventID += "-retry"
	replay.OperationEventID += "-retry"
	got, created, err = restarted.AcceptWorkloadDelete(ctx, replay)
	if err != nil || created || got != finished {
		t.Fatalf("delete replay: %+v %v %v", got, created, err)
	}
	checkDeleteEvents(t, db, ctx, p, 2)
	p.Operation.RequestDigest = "sha256:" + strings.Repeat("b", 64)
	if _, created, err := repo.AcceptWorkloadDelete(ctx, p); created || !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("digest conflict: %v %v", created, err)
	}
}

func TestAcceptWorkloadDeleteRejectsUnprovenOrConflictingTarget(t *testing.T) {
	db := openIntegrationDB(t)
	repo, _ := NewRepository(db)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a, p := acceptDeleteFixture(t, repo, ctx, true)
	for _, tc := range []struct {
		name   string
		mutate func(*AcceptWorkloadDeleteParams)
		want   error
	}{
		{"successor UID", func(p *AcceptWorkloadDeleteParams) { p.Operation.TargetResourceUID += "other" }, operation.ErrObservation},
		{"wrong name", func(p *AcceptWorkloadDeleteParams) { p.Operation.TargetResourceID += "other" }, operation.ErrObservation},
		{"foreign provider", func(p *AcceptWorkloadDeleteParams) { p.Operation.ProviderID += "other" }, operation.ErrObservation},
		{"unknown CREATE", func(p *AcceptWorkloadDeleteParams) { p.CreateOperationID += "other" }, operation.ErrObservation},
		{"cross tenant", func(p *AcceptWorkloadDeleteParams) { p.Operation.TenantID += "other" }, sql.ErrNoRows},
		{"stale future generation", func(p *AcceptWorkloadDeleteParams) { p.Operation.Generation++ }, operation.ErrStale},
		{"stale authorization project", func(p *AcceptWorkloadDeleteParams) { p.Scope.ProjectID += "other" }, ErrDeleteScopeChanged},
		{"stale authorization owner", func(p *AcceptWorkloadDeleteParams) { p.Scope.OwnerResourceID += "other" }, ErrDeleteScopeChanged},
		{"wrong historical FK", func(p *AcceptWorkloadDeleteParams) { p.Operation.AllocationID = a.Allocation.AllocationID }, operation.ErrInvalid},
		{"PD source", func(p *AcceptWorkloadDeleteParams) { p.CreateOperationID = "pd-operation-x" }, operation.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := p
			tc.mutate(&bad)
			if _, created, err := repo.AcceptWorkloadDelete(ctx, bad); created || !errors.Is(err, tc.want) {
				t.Fatalf("bad delete: %v %v", created, err)
			}
			checkDeleteProjection(t, db, ctx, a, 1, "ACTIVE", "ACCEPTED", "PENDING", 1)
			checkDeleteEvents(t, db, ctx, p, 0)
		})
	}
	b, pending := acceptDeleteFixture(t, repo, ctx, false)
	if _, created, err := repo.AcceptWorkloadDelete(ctx, pending); created || !errors.Is(err, operation.ErrObservation) {
		t.Fatalf("pending create delete: %v %v", created, err)
	}
	checkDeleteProjection(t, db, ctx, b, 1, "ACTIVE", "ACCEPTED", "PENDING", 1)
	checkDeleteEvents(t, db, ctx, pending, 0)

	// An unrelated current operation means we cannot prove that this is
	// the sole active resource. Leave the existing generation alone.
	competing := a.Operation
	competing.ID += "-competing"
	competing.IdempotencyKey += "-competing"
	competing.RequestDigest = "sha256:" + strings.Repeat("c", 64)
	if _, created, err := repo.CreateOperation(ctx, competing, "event-"+competing.ID, "corr-compete"); !created || err != nil {
		t.Fatalf("competing fixture: %v %v", created, err)
	}
	if _, created, err := repo.AcceptWorkloadDelete(ctx, p); created || !errors.Is(err, operation.ErrObservation) {
		t.Fatalf("competing create delete: %v %v", created, err)
	}
	checkDeleteProjection(t, db, ctx, a, 1, "ACTIVE", "ACCEPTED", "PENDING", 1)
	checkDeleteEvents(t, db, ctx, p, 0)
}

func TestAcceptWorkloadDeleteOutboxFailureRollsBackAndConcurrentReplay(t *testing.T) {
	db := openIntegrationDB(t)
	repo, _ := NewRepository(db)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a, p := acceptDeleteFixture(t, repo, ctx, true)
	bad := p
	bad.OperationEventID = a.OperationEventID
	if _, created, err := repo.AcceptWorkloadDelete(ctx, bad); created || err == nil {
		t.Fatalf("duplicate outbox must fail: %v %v", created, err)
	}
	checkDeleteProjection(t, db, ctx, a, 1, "ACTIVE", "ACCEPTED", "PENDING", 1)
	checkDeleteEvents(t, db, ctx, p, 0)
	if _, err := repo.GetOperation(ctx, p.Operation.TenantID, p.Operation.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("partial delete persisted: %v", err)
	}
	const n = 8
	var wg sync.WaitGroup
	results := make([]operation.Operation, n)
	created := make([]bool, n)
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			copy := p
			copy.Operation.ID += fmt.Sprintf("-%d", i)
			copy.WorkloadEventID += fmt.Sprintf("-%d", i)
			copy.OperationEventID += fmt.Sprintf("-%d", i)
			results[i], created[i], errs[i] = repo.AcceptWorkloadDelete(ctx, copy)
		}()
	}
	wg.Wait()
	winners := 0
	for i := range n {
		if errs[i] != nil || results[i] != results[0] {
			t.Fatalf("concurrent result %d %+v err=%v", i, results[i], errs[i])
		}
		if created[i] {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("winners=%d", winners)
	}
	p.Operation = results[0]
	checkDeleteProjection(t, db, ctx, a, 2, "DELETE_REQUESTED", "RELEASING", "RELEASING", 2)
	checkDeleteEvents(t, db, ctx, p, 2)
	other := p
	other.Operation.ID += "-other"
	other.Operation.IdempotencyKey += "-other"
	if _, created, err := repo.AcceptWorkloadDelete(ctx, other); created || !errors.Is(err, operation.ErrStale) {
		t.Fatalf("second delete: %v %v", created, err)
	}
}

func TestAcceptWorkloadDeleteRequiresDurableCausalEvents(t *testing.T) {
	db := openIntegrationDB(t)
	repo, _ := NewRepository(db)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	t.Run("missing source acceptance", func(t *testing.T) {
		a, p := acceptDeleteFixture(t, repo, ctx, true)
		if _, err := db.ExecContext(ctx, `UPDATE public.compute_outbox_events
			SET event_type='compute.operation.recorded.v1' WHERE event_id=$1`, a.OperationEventID); err != nil {
			t.Fatal(err)
		}
		if _, created, err := repo.AcceptWorkloadDelete(ctx, p); created || !errors.Is(err, ErrAcceptanceIncomplete) {
			t.Fatalf("unrecorded source acceptance: %v %v", created, err)
		}
		checkDeleteProjection(t, db, ctx, a, 1, "ACTIVE", "ACCEPTED", "PENDING", 1)
		checkDeleteEvents(t, db, ctx, p, 0)
	})

	t.Run("replay requires causal outbox", func(t *testing.T) {
		a, p := acceptDeleteFixture(t, repo, ctx, true)
		if _, created, err := repo.AcceptWorkloadDelete(ctx, p); !created || err != nil {
			t.Fatalf("initial delete: %v %v", created, err)
		}
		bad := p
		bad.CreateOperationID += "-different"
		if _, created, err := repo.AcceptWorkloadDelete(ctx, bad); created || !errors.Is(err, ErrIdempotencyConflict) {
			t.Fatalf("different CREATE replay: %v %v", created, err)
		}
		if _, err := db.ExecContext(ctx, `UPDATE public.compute_outbox_events
			SET payload=jsonb_set(payload,'{historical_allocation_id}','"different"')
			WHERE event_id IN ($1,$2)`, p.WorkloadEventID, p.OperationEventID); err != nil {
			t.Fatal(err)
		}
		if _, created, err := repo.AcceptWorkloadDelete(ctx, p); created || !errors.Is(err, ErrAcceptanceIncomplete) {
			t.Fatalf("matching but false historical allocation: %v %v", created, err)
		}
		if _, err := db.ExecContext(ctx, `UPDATE public.compute_outbox_events
			SET payload=jsonb_set(payload,'{historical_allocation_id}',to_jsonb($3::text))
			WHERE event_id IN ($1,$2)`, p.WorkloadEventID, p.OperationEventID, a.Allocation.AllocationID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `UPDATE public.compute_outbox_events
			SET payload=jsonb_set(payload,'{target_resource_uid}','"different"') WHERE event_id=$1`, p.WorkloadEventID); err != nil {
			t.Fatal(err)
		}
		if _, created, err := repo.AcceptWorkloadDelete(ctx, p); created || !errors.Is(err, ErrAcceptanceIncomplete) {
			t.Fatalf("corrupted acceptance replay: %v %v", created, err)
		}
		checkDeleteProjection(t, db, ctx, a, 2, "DELETE_REQUESTED", "RELEASING", "RELEASING", 2)
		checkDeleteEvents(t, db, ctx, p, 2)
	})
}

// Recovery is a read-only historical observation, not a new delete acceptance.
func TestGetDeleteAcceptanceByIdempotencyReadOnlyRecovery(t *testing.T) {
	db := openIntegrationDB(t)
	repo, _ := NewRepository(db)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a, p := acceptDeleteFixture(t, repo, ctx, true)
	lookup := DeleteAcceptanceLookup{
		Scope: p.Scope, Operation: p.Operation, CreateOperationID: p.CreateOperationID,
	}
	checkMissing := func(q DeleteAcceptanceLookup) {
		t.Helper()
		got, found, err := repo.GetDeleteAcceptanceByIdempotency(ctx, q)
		if err != nil || found || got != (operation.Operation{}) {
			t.Fatalf("unexpected historical acceptance: %+v %v %v", got, found, err)
		}
	}
	checkMissing(lookup)
	checkDeleteProjection(t, db, ctx, a, 1, "ACTIVE", "ACCEPTED", "PENDING", 1)
	checkDeleteEvents(t, db, ctx, p, 0)
	accepted, created, err := repo.AcceptWorkloadDelete(ctx, p)
	if err != nil || !created {
		t.Fatalf("accept delete: %v %v", created, err)
	}
	restarted, _ := NewRepository(db)
	checkExact := func(want operation.Operation) {
		t.Helper()
		got, found, err := restarted.GetDeleteAcceptanceByIdempotency(ctx, lookup)
		if err != nil || !found || got != want {
			t.Fatalf("historical acceptance: %+v %v %v", got, found, err)
		}
		checkDeleteProjection(t, db, ctx, a, 2, "DELETE_REQUESTED", "RELEASING", "RELEASING", 2)
		checkDeleteEvents(t, db, ctx, p, 2)
	}
	// A fresh request process may generate a new proposal ID.
	lookup.Operation.ID += "-retry"
	checkExact(accepted)
	finished := reconcileDeleteFixture(t, repo, ctx, accepted, operation.TargetAbsent)
	checkExact(finished)
	foreign := lookup
	foreign.Operation.TenantID += "-other"
	checkMissing(foreign)
	for _, tc := range []struct {
		name   string
		mutate func(*DeleteAcceptanceLookup)
		want   error
	}{
		{"digest", func(q *DeleteAcceptanceLookup) {
			q.Operation.RequestDigest = "sha256:" + strings.Repeat("b", 64)
		}, ErrIdempotencyConflict},
		{"target UID", func(q *DeleteAcceptanceLookup) { q.Operation.TargetResourceUID += "-other" }, ErrIdempotencyConflict},
		{"generation", func(q *DeleteAcceptanceLookup) { q.Operation.Generation++ }, ErrIdempotencyConflict},
		{"project", func(q *DeleteAcceptanceLookup) { q.Scope.ProjectID += "-other" }, ErrDeleteScopeChanged},
		{"owner", func(q *DeleteAcceptanceLookup) { q.Scope.OwnerResourceID += "-other" }, ErrDeleteScopeChanged},
		{"CREATE", func(q *DeleteAcceptanceLookup) { q.CreateOperationID += "-other" }, ErrIdempotencyConflict},
		{"invalid scope", func(q *DeleteAcceptanceLookup) { q.Scope.ProjectID = "" }, operation.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := lookup
			tc.mutate(&bad)
			got, found, err := restarted.GetDeleteAcceptanceByIdempotency(ctx, bad)
			if found || got != (operation.Operation{}) || !errors.Is(err, tc.want) {
				t.Fatalf("invalid historical acceptance: %+v %v %v", got, found, err)
			}
		})
	}
	if _, err := db.ExecContext(ctx, `UPDATE public.compute_outbox_events
		SET payload=jsonb_set(payload,'{historical_allocation_id}','"different"')
		WHERE event_id IN ($1,$2)`, p.WorkloadEventID, p.OperationEventID); err != nil {
		t.Fatal(err)
	}
	got, found, err := restarted.GetDeleteAcceptanceByIdempotency(ctx, lookup)
	if found || got != (operation.Operation{}) || !errors.Is(err, ErrAcceptanceIncomplete) {
		t.Fatalf("corrupt causal receipt accepted: %+v %v %v", got, found, err)
	}
	checkDeleteProjection(t, db, ctx, a, 2, "DELETE_REQUESTED", "RELEASING", "RELEASING", 2)
	checkDeleteEvents(t, db, ctx, p, 2)
	t.Log("CCP_DELETE_READ_ONLY_RECOVERY_CANDIDATE_PASS postgres=real effect=false permit=false")
}
