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
	"github.com/avaargsh/compute-control-panel/internal/provider"
	"github.com/avaargsh/compute-control-panel/internal/recovery"
	"github.com/avaargsh/compute-control-panel/internal/store/postgres"
)

type relistApplyProbe struct {
	provider.Adapter
	apply func(context.Context, provider.Request) (provider.Acknowledgement, error)
}

func (p relistApplyProbe) Apply(ctx context.Context, req provider.Request) (provider.Acknowledgement, error) {
	return p.apply(ctx, req)
}

func TestRelistAcceptedCreatePostgres(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("requires disposable migrated PostgreSQL")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo, err := postgres.NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	// An independent connection must see the commit before the external call.
	observer, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for _, tc := range []struct {
		name                       string
		registered, drain, lostACK bool
		wantErr                    error
	}{
		{name: "accepted", registered: true},
		{name: "lost_ack", registered: true, lostACK: true, wantErr: provider.ErrAcknowledgementLost},
		{name: "unknown_provider", wantErr: postgres.ErrProviderNotRegistered},
		{name: "draining_provider", registered: true, drain: true, wantErr: postgres.ErrProviderDraining},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			if tc.registered {
				reg := relistProviderRegistration()
				reg.ProviderID = p.ProviderID
				if _, created, err := repo.RegisterProvider(ctx, reg); err != nil || !created {
					t.Fatalf("register fixture: created=%t err=%v", created, err)
				}
				if tc.drain {
					if _, err := repo.BeginProviderDrain(ctx, p.ProviderID, 1, "TEST_DRAIN"); err != nil {
						t.Fatal(err)
					}
				}
			}
			fake := provider.NewFakeProvider()
			if tc.lostACK {
				fake.LoseNextAcknowledgement()
			}
			calls := 0
			probe := relistApplyProbe{Adapter: fake, apply: func(ctx context.Context, req provider.Request) (provider.Acknowledgement, error) {
				calls++
				var state, allocation, phase, workload, digest string
				var fence uint64
				var events int
				err := observer.QueryRowContext(ctx, `SELECT o.status,o.allocation_id,a.phase,w.observed_phase,o.provider_request_digest,o.fence_token,
					(SELECT count(*) FROM public.compute_outbox_events WHERE tenant_id=o.tenant_id AND event_id IN ($3,$4))
					FROM public.compute_operations o JOIN public.compute_allocations a ON a.tenant_id=o.tenant_id AND a.allocation_id=o.allocation_id
					JOIN public.compute_workloads w ON w.tenant_id=a.tenant_id AND w.workload_id=a.workload_id
					WHERE o.tenant_id=$1 AND o.compute_operation_id=$2`, req.TenantID, req.OperationID, p.Workload.EventID, p.OperationEventID).
					Scan(&state, &allocation, &phase, &workload, &digest, &fence, &events)
				if err != nil || state != "IN_FLIGHT" || allocation != p.AllocationID || phase != "PENDING" || workload != "ACCEPTED" ||
					digest != req.RequestDigest || fence == 0 || events != 2 || req.ProviderID != p.ProviderID || req.WorkloadID != p.Workload.WorkloadID {
					t.Fatalf("Apply before durable acceptance/lease: state=%s allocation=%s phase=%s workload=%s fence=%d events=%d err=%v", state, allocation, phase, workload, fence, events, err)
				}
				return fake.Apply(ctx, req)
			}}
			req, got, err := submitRelistCreate(ctx, repo, probe, p)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("submit err=%v want=%v", err, tc.wantErr)
			}
			if !tc.registered || tc.drain {
				if calls != 0 {
					t.Fatalf("rejected acceptance called provider %d times", calls)
				}
				var count int
				if err := observer.QueryRowContext(ctx, `SELECT count(*) FROM public.compute_workloads WHERE tenant_id=$1`, p.Workload.TenantID).Scan(&count); err != nil || count != 0 {
					t.Fatalf("rejected acceptance persisted workload: %d err=%v", count, err)
				}
				return
			}
			if got.Status != operation.Unknown || got.AllocationID != p.AllocationID || calls != 1 || req.OperationID != p.Operation.ID {
				t.Fatalf("expected one Apply and durable UNKNOWN: %+v calls=%d", got, calls)
			}
			if _, _, err := submitRelistCreate(ctx, repo, probe, p); err == nil || calls != 1 {
				t.Fatalf("replay permitted another Apply: calls=%d err=%v", calls, err)
			}
			stored, err := repo.GetOperation(ctx, req.TenantID, req.OperationID)
			if err != nil || stored.Status != operation.Unknown || stored.ProviderResourceUID != "" {
				t.Fatalf("acknowledgement became terminal or lost UNKNOWN: %+v err=%v", stored, err)
			}
			// Re-use the real recovery worker, with the fixture adapter explicitly
			// wrapped to deny Apply, then verify the public Workload read projection.
			worker, err := recovery.NewWorker(repo, map[string]recovery.RegisteredProvider{
				p.ProviderID: {Adapter: journalReadOnly{Adapter: probe}, ClusterScope: smokeNamespace,
					Source: relistSource, AdapterVersion: relistVersion, CapabilityDigest: relistCapability},
			})
			if err != nil {
				t.Fatal(err)
			}
			recovered, err := worker.RecoverUnknown(ctx, req.TenantID, req.OperationID, "relist-test-recover", time.Minute)
			if err != nil || recovered.Status != operation.Succeeded || recovered.ProviderResourceUID == "" || calls != 1 {
				t.Fatalf("inspect-only recovery failed: %+v calls=%d err=%v", recovered, calls, err)
			}
			details, err := repo.GetWorkloadDetails(ctx, req.TenantID, req.WorkloadID)
			if err != nil || len(details.Allocations) != 1 || len(details.Operations) != 1 ||
				details.Allocations[0].Phase != "PENDING" || details.Workload.ObservedPhase != "ACCEPTED" ||
				details.Operations[0].Status != operation.Succeeded || details.Operations[0].ProviderResourceUID != recovered.ProviderResourceUID {
				t.Fatalf("recovered CREATE promoted allocation or lost journal: %+v err=%v", details, err)
			}
		})
	}
	if !t.Failed() {
		t.Log("relist_acceptance_pg=PASS postgres=real apply_after_commit=true unknown_provider=denied drain=denied replay=no_apply lost_ack=UNKNOWN recovery=SUCCEEDED allocation=PENDING adapter=fixture physical_gpu=false")
	}
}
