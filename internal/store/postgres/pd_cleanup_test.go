package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/jackc/pgx/v5/pgconn"
)

// This PG-only fixture verifies the repository boundary independently of the
// real Kind probe. CREATE observation is synthetic; it grants no GPU evidence.
func TestPDCleanupRequiresPinAndHoldsRevocationThroughUnknown(t *testing.T) {
	db := openIntegrationDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	repo, owner, stage := pdInFlightForFence(t, ctx, db)
	create := stage.Operation
	intentID := stage.Snapshot.Proposal.IntentID
	lease, err := repo.BeginOperationReconciliation(ctx, owner.TenantID, create.ID, create.Version, create.LeaseOwner, create.FenceToken, "fixture-inspector", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ns, name, uid := "pd-cleanup-test", "pd-"+randomSuffix(t), "uid-"+randomSuffix(t)
	obs := operation.Observation{
		OperationID: create.ID, TenantID: create.TenantID, WorkloadID: create.WorkloadID, ProviderID: create.ProviderID,
		DesiredGeneration: create.Generation, Result: operation.ResourcePresent, ResourceID: ns + "/" + name, ResourceUID: uid,
		ResourceOperationID: create.ID, ResourceGeneration: create.Generation, ResourceVersion: "1", ObservedAt: time.Now().UTC(),
	}
	final, err := repo.ReconcileOperation(ctx, owner.TenantID, create.ID, lease.Version, "fixture-inspector", lease.FenceToken,
		InspectionEvidence{ObservationID: "cleanup-fixture-" + randomSuffix(t), EventID: "cleanup-fixture-event-" + randomSuffix(t),
			CorrelationID: "cleanup-fixture-corr", Source: "synthetic", AdapterVersion: "test", Observation: obs})
	if err != nil || final.Status != operation.Succeeded {
		t.Fatalf("fixture CREATE: %+v %v", final, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE public.compute_pd_intent_fences SET revoked=true,fence_version=fence_version+1
		WHERE tenant_id=$1 AND workload_id=$2`, owner.TenantID, create.WorkloadID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.AcceptPDCleanupOperation(ctx, owner, intentID, "cleanup"); !errors.Is(err, ErrPDCleanupBlocked) {
		t.Fatalf("without pin accepted cleanup: %v", err)
	}
	store, err := provider.NewPostgresKueueJobBindingStore(db)
	if err != nil {
		t.Fatal(err)
	}
	req := provider.Request{OperationID: create.ID, TenantID: create.TenantID, WorkloadID: create.WorkloadID,
		ProviderID: create.ProviderID, IdempotencyKey: create.IdempotencyKey, RequestDigest: create.RequestDigest,
		DesiredGeneration: create.Generation, Kind: operation.Create}
	if err := store.PutCreatePin(ns, req, name, uid); err != nil {
		t.Fatal(err)
	}
	accepted, created, err := repo.AcceptPDCleanupOperation(ctx, owner, intentID, "cleanup")
	if err != nil || !created || accepted.Operation.TargetResourceUID != uid {
		t.Fatalf("accept: %+v %t %v", accepted, created, err)
	}
	claimed, err := repo.ClaimPDCleanupOperation(ctx, owner, intentID, 1, "cleanup", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	started, err := repo.StartPDCleanupOperation(ctx, owner, intentID, claimed.Operation.Version, "cleanup", claimed.Operation.FenceToken)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	unknown, err := repo.WithCurrentPDCleanupFence(ctx, owner, intentID, started.Operation.Version, "cleanup", started.Operation.FenceToken,
		func(callCtx context.Context, s PDCleanupLease) error {
			calls++
			if s != started {
				t.Fatalf("wrong canonical cleanup: %+v", s)
			}
			// Independent PostgreSQL connection must not acquire a lock that
			// could restore the source while the DELETE is in flight.
			var version int64
			err := db.QueryRowContext(callCtx, `SELECT fence_version FROM public.compute_pd_intent_fences
				WHERE tenant_id=$1 AND workload_id=$2 FOR UPDATE NOWAIT`, owner.TenantID, create.WorkloadID).Scan(&version)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
				t.Fatalf("revocation row was not held: %v", err)
			}
			return provider.ErrAcknowledgementLost
		})
	if !errors.Is(err, ErrPDCleanupUncertain) || !errors.Is(err, provider.ErrAcknowledgementLost) || calls != 1 ||
		unknown.Operation.Status != operation.Unknown {
		t.Fatalf("ambiguous callback: %+v calls=%d err=%v", unknown, calls, err)
	}
	durable, err := repo.GetOperation(ctx, owner.TenantID, unknown.Operation.ID)
	if err != nil || durable != unknown.Operation {
		t.Fatalf("UNKNOWN not durable: %+v %v", durable, err)
	}
	if _, err := repo.WithCurrentPDCleanupFence(ctx, owner, intentID, durable.Version, "cleanup", durable.FenceToken,
		func(context.Context, PDCleanupLease) error { calls++; return nil }); err == nil || calls != 1 {
		t.Fatalf("UNKNOWN repeated side effect: %v calls=%d", err, calls)
	}
	var phase string
	if err := db.QueryRowContext(ctx, "SELECT phase FROM public.compute_allocations WHERE allocation_id=$1", create.AllocationID).Scan(&phase); err != nil || phase != "PENDING" {
		t.Fatalf("cleanup modified Allocation: %s %v", phase, err)
	}
}
