package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/recovery"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

// TestAcceptedDeleteDispatchPostgres drives the same dispatcher as the
// real-kind relist smoke through the durable journal, with a fake Provider
// and a separate database connection that witnesses the committed lease.
func TestAcceptedDeleteDispatchPostgres(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("requires disposable migrated PostgreSQL")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	observer, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close()
	repo, err := postgres.NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	for _, scenario := range []string{"concurrent_redelivery", "lost_ack", "wrong_ack", "changed_event_before_start", "stale_generation", "released_projection"} {
		t.Run(scenario, func(t *testing.T) {
			var b [12]byte
			if _, err := rand.Read(b[:]); err != nil {
				t.Fatal(err)
			}
			suffix := "-" + hex.EncodeToString(b[:])
			p, err := relistAcceptanceParams()
			if err != nil {
				t.Fatal(err)
			}
			p.Workload.TenantID += suffix
			p.Workload.WorkloadID += suffix
			p.Workload.EventID += suffix
			p.AllocationID += suffix
			p.ProviderID += suffix
			p.Operation.TenantID = p.Workload.TenantID
			p.Operation.WorkloadID = p.Workload.WorkloadID
			p.Operation.AllocationID = p.AllocationID
			p.Operation.ProviderID = p.ProviderID
			p.Operation.ID += suffix
			p.OperationEventID += suffix
			reg := relistProviderRegistration()
			reg.ProviderID = p.ProviderID
			if _, created, err := repo.RegisterProvider(ctx, reg); err != nil || !created {
				t.Fatalf("register fixture: created=%t err=%v", created, err)
			}
			fake := provider.NewFakeProvider()
			req, _, err := submitRelistCreate(ctx, repo, fake, p)
			if err != nil {
				t.Fatal(err)
			}
			config := func(adapter provider.Adapter) map[string]recovery.RegisteredProvider {
				return map[string]recovery.RegisteredProvider{p.ProviderID: {
					Adapter: adapter, ClusterScope: reg.ClusterScope, Source: reg.AdapterSource,
					AdapterVersion: reg.AdapterVersion, CapabilityDigest: reg.CapabilityDigest,
				}}
			}
			worker, err := recovery.NewWorker(repo, config(journalReadOnly{Adapter: fake}))
			if err != nil {
				t.Fatal(err)
			}
			create, err := worker.RecoverUnknown(ctx, req.TenantID, req.OperationID, "delete-test-create-reconcile", time.Minute)
			if err != nil || create.Status != operation.Succeeded {
				t.Fatalf("CREATE recovery: %v %v", create.Status, err)
			}
			// A draining provider remains eligible for teardown, not new capacity.
			if _, err := repo.BeginProviderDrain(ctx, p.ProviderID, 1, "TEST_DRAIN"); err != nil {
				t.Fatal(err)
			}
			intent := postgres.AcceptWorkloadDeleteParams{
				Scope: postgres.WorkloadDeleteScope{ProjectID: p.Workload.ProjectID, OwnerService: p.Workload.OwnerService,
					OwnerResourceType: p.Workload.OwnerResourceType, OwnerResourceID: p.Workload.OwnerResourceID},
				Operation: operation.Operation{
					ID: "delete" + suffix, TenantID: req.TenantID, WorkloadID: req.WorkloadID, ProviderID: req.ProviderID,
					IdempotencyKey: "delete-key" + suffix, RequestDigest: req.RequestDigest,
					Generation: create.Generation + 1, Version: 1, Kind: operation.Delete, Status: operation.Pending,
					TargetResourceID: create.ProviderResourceID, TargetResourceUID: create.ProviderResourceUID,
				},
				CreateOperationID: create.ID, WorkloadEventID: "delete-workload" + suffix,
				OperationEventID: "delete-operation" + suffix, CorrelationID: "delete-correlation" + suffix,
			}
			remove, created, err := repo.AcceptWorkloadDelete(ctx, intent)
			if err != nil || !created {
				t.Fatalf("accept DELETE: %t %v", created, err)
			}
			var calls atomic.Int32
			probe := relistApplyProbe{Adapter: fake, apply: func(ctx context.Context, req provider.Request) (provider.Acknowledgement, error) {
				calls.Add(1)
				var state, allocationPhase, workloadPhase string
				var token, events, allocationGeneration int64
				err := observer.QueryRowContext(ctx, `SELECT o.status,o.fence_token,a.phase,a.desired_generation,w.observed_phase,
					(SELECT count(*) FROM public.compute_outbox_events WHERE tenant_id=o.tenant_id AND event_id IN ($3,$4))
					FROM public.compute_operations o JOIN public.compute_workloads w ON w.tenant_id=o.tenant_id AND w.workload_id=o.workload_id
					JOIN public.compute_allocations a ON a.tenant_id=w.tenant_id AND a.allocation_id=w.latest_allocation_id
					WHERE o.tenant_id=$1 AND o.compute_operation_id=$2`, req.TenantID, req.OperationID, intent.WorkloadEventID, intent.OperationEventID).
					Scan(&state, &token, &allocationPhase, &allocationGeneration, &workloadPhase, &events)
				if err != nil || state != "IN_FLIGHT" || token == 0 || allocationPhase != "RELEASING" ||
					workloadPhase != "RELEASING" || allocationGeneration != int64(create.Generation) || events != 2 ||
					req.TargetResourceUID != remove.TargetResourceUID || req.TargetResourceID != remove.TargetResourceID ||
					req.OperationID != remove.ID || req.RequestDigest != remove.RequestDigest || req.DesiredGeneration != remove.Generation ||
					req.ProviderID != remove.ProviderID || req.Kind != operation.Delete {
					return provider.Acknowledgement{}, fmt.Errorf("Apply without committed exact DELETE lease: state=%s fence=%d phase=%s/%s events=%d err=%v", state, token, allocationPhase, workloadPhase, events, err)
				}
				ack, err := fake.Apply(ctx, req)
				if scenario == "wrong_ack" && err == nil {
					ack.OperationID += "-wrong"
				}
				return ack, err
			}}
			dispatcher, err := recovery.NewDeleteDispatcher(repo, config(probe))
			if err != nil {
				t.Fatal(err)
			}
			for _, bad := range []struct{ tenant, event string }{
				{remove.TenantID + "-foreign", intent.OperationEventID},
				{remove.TenantID, intent.WorkloadEventID},
				{remove.TenantID, p.OperationEventID},
				{remove.TenantID, "missing" + suffix},
			} {
				if _, err := dispatcher.Dispatch(ctx, bad.tenant, bad.event, "bad", time.Minute); err == nil || calls.Load() != 0 {
					t.Fatalf("unaccepted wake-up allowed: %v calls=%d", err, calls.Load())
				}
			}
			badConfig := config(probe)
			binding := badConfig[p.ProviderID]
			binding.Source += "-wrong"
			badConfig[p.ProviderID] = binding
			badDispatcher, err := recovery.NewDeleteDispatcher(repo, badConfig)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := badDispatcher.Dispatch(ctx, remove.TenantID, intent.OperationEventID, "wrong-fingerprint", time.Minute); !errors.Is(err, recovery.ErrProviderFingerprintMismatch) || calls.Load() != 0 {
				t.Fatalf("fingerprint mismatch allowed: %v calls=%d", err, calls.Load())
			}

			if scenario == "changed_event_before_start" {
				claimed, err := repo.ClaimAcceptedDelete(ctx, remove.TenantID, remove.ID, intent.OperationEventID, remove.Version, "before-start", time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.ExecContext(ctx, `UPDATE public.compute_outbox_events SET payload=jsonb_set(payload,'{target_resource_uid}','"changed"') WHERE event_id=$1`, intent.WorkloadEventID); err != nil {
					t.Fatal(err)
				}
				if _, err := repo.StartAcceptedDelete(ctx, remove.TenantID, remove.ID, intent.OperationEventID, claimed.Version, "before-start", claimed.FenceToken); !errors.Is(err, postgres.ErrAcceptanceIncomplete) {
					t.Fatalf("corrupted acceptance permitted Start: %v", err)
				}
				stored, err := repo.GetOperation(ctx, remove.TenantID, remove.ID)
				if err != nil || stored.Status != claimed.Status || stored.Version != claimed.Version || stored.FenceToken != claimed.FenceToken ||
					stored.LeaseOwner != claimed.LeaseOwner || !stored.LeaseExpiresAt.Equal(claimed.LeaseExpiresAt) || calls.Load() != 0 {
					t.Fatalf("failed Start changed lease or reached Apply: %v", err)
				}
				return
			}
			if scenario == "stale_generation" || scenario == "released_projection" {
				if scenario == "stale_generation" {
					if _, err := db.ExecContext(ctx, `UPDATE public.compute_workloads SET desired_generation=desired_generation+1 WHERE tenant_id=$1 AND workload_id=$2`, remove.TenantID, remove.WorkloadID); err != nil {
						t.Fatal(err)
					}
				} else if _, err := db.ExecContext(ctx, `UPDATE public.compute_allocations SET phase='RELEASED' WHERE tenant_id=$1 AND allocation_id=$2`, remove.TenantID, p.AllocationID); err != nil {
					t.Fatal(err)
				}
				if _, err := dispatcher.Dispatch(ctx, remove.TenantID, intent.OperationEventID, "stale", time.Minute); !errors.Is(err, operation.ErrStale) {
					t.Fatalf("stale generation allowed: %v", err)
				}
				stored, err := repo.GetOperation(ctx, remove.TenantID, remove.ID)
				if err != nil || stored != remove || calls.Load() != 0 {
					t.Fatalf("stale generation changed operation or reached Apply: %v", err)
				}
				return
			}
			if scenario == "lost_ack" {
				fake.LoseNextAcknowledgement()
			}
			if scenario == "concurrent_redelivery" {
				var wg sync.WaitGroup
				errs := make([]error, 2)
				for i := range errs {
					wg.Add(1)
					go func() {
						defer wg.Done()
						_, errs[i] = dispatcher.Dispatch(ctx, remove.TenantID, intent.OperationEventID, fmt.Sprintf("duplicate-%d", i), time.Minute)
					}()
				}
				wg.Wait()
				for _, err := range errs {
					if err != nil && !errors.Is(err, operation.ErrStale) {
						t.Fatalf("unexpected concurrent result: %v", err)
					}
				}
			} else {
				unknown, err := dispatcher.Dispatch(ctx, remove.TenantID, intent.OperationEventID, "delete-worker", time.Minute)
				if err == nil || unknown.Status != operation.Unknown || (scenario == "lost_ack" && !errors.Is(err, provider.ErrAcknowledgementLost)) {
					t.Fatalf("ambiguous ACK not UNKNOWN: %v %v", unknown.Status, err)
				}
			}
			stored, err := repo.GetOperation(ctx, remove.TenantID, remove.ID)
			if err != nil || stored.Status != operation.Unknown || calls.Load() != 1 || stored.TargetResourceUID != remove.TargetResourceUID {
				t.Fatalf("expected one Apply and UNKNOWN: %+v calls=%d err=%v", stored, calls.Load(), err)
			}
			if replay, err := dispatcher.Dispatch(ctx, remove.TenantID, intent.OperationEventID, "redelivery", time.Minute); err != nil || replay != stored || calls.Load() != 1 {
				t.Fatalf("redelivery repeated Apply or changed UNKNOWN: %v", err)
			}
			recovered, err := worker.RecoverUnknown(ctx, remove.TenantID, remove.ID, "delete-reconcile", time.Minute)
			if err != nil || recovered.Status != operation.Succeeded || recovered.TargetResourceUID != remove.TargetResourceUID || calls.Load() != 1 {
				t.Fatalf("inspect-only recovery: %v calls=%d err=%v", recovered.Status, calls.Load(), err)
			}
			if replay, err := dispatcher.Dispatch(ctx, remove.TenantID, intent.OperationEventID, "after-recovery", time.Minute); err != nil || replay != recovered || calls.Load() != 1 {
				t.Fatalf("terminal replay repeated Apply: %v", err)
			}
			details, err := repo.GetWorkloadDetails(ctx, remove.TenantID, remove.WorkloadID)
			if err != nil || details.Workload.ObservedPhase != "RELEASING" || len(details.Allocations) != 1 || details.Allocations[0].Phase != "RELEASING" {
				t.Fatalf("provider absence became release: %v", err)
			}
			// A low-level recorded DELETE has no dispatchable causal event.
			recorded := remove
			recorded.ID += "-recorded"
			recorded.IdempotencyKey += "-recorded"
			recorded.RequestDigest, err = postgres.DigestRequest([]byte(`{"fixture":"recorded-only"}`))
			if err != nil {
				t.Fatal(err)
			}
			event := intent.OperationEventID + "-recorded"
			if _, created, err := repo.CreateOperation(ctx, recorded, event, intent.CorrelationID); err != nil || !created {
				t.Fatalf("recorded-only fixture: %t %v", created, err)
			}
			if _, err := dispatcher.Dispatch(ctx, remove.TenantID, event, "recorded-only", time.Minute); err == nil || calls.Load() != 1 {
				t.Fatalf("recorded-only event allowed Apply: %v", err)
			}
		})
	}
	if !t.Failed() {
		t.Log("accepted_delete_dispatch_pg=PASS postgres=real event=durable causal=verified claim_start=fenced fingerprint=verified drain=teardown duplicate=one_apply lost_wrong_ack=UNKNOWN stale=denied inspect=SUCCEEDED allocation=RELEASING adapter=fixture physical_gpu=false")
	}
}
