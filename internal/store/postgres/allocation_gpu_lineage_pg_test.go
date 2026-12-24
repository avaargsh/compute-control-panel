package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// Real PostgreSQL fixture: exercise the existing repeatable-read repository
// and durable Kueue pin table, not a synthetic Allocation-to-GPU mapping.
func TestReadAllocationGPUCreateLineagePostgres(t *testing.T) {
	db := openIntegrationDB(t)
	repo, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	pins, err := provider.NewPostgresKueueJobBindingStore(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	p := registeredAcceptanceFixture(t, repo, ctx, "tenant-gpu-"+randomSuffix(t), "wk-"+randomSuffix(t), "op-"+randomSuffix(t), "event-"+randomSuffix(t))
	a, created, err := repo.AcceptWorkload(ctx, p)
	if err != nil || !created {
		t.Fatalf("acceptance created=%t err=%v", created, err)
	}
	s := AllocationGPUReadScope{TenantID: a.Workload.TenantID, ProjectID: a.Workload.ProjectID, WorkloadID: a.Workload.WorkloadID, AllocationID: a.Allocation.AllocationID, ProviderID: a.Allocation.ProviderID, PoolID: a.Allocation.PoolID, Namespace: "gpu-" + randomSuffix(t)}
	job, uid := "job-"+randomSuffix(t), "uid-"+randomSuffix(t)
	requireRejected := func(scope AllocationGPUReadScope) {
		t.Helper()
		if got, err := repo.ReadAllocationGPUCreateLineage(ctx, scope, pins); err == nil || got != (AllocationGPUCreateLineage{}) {
			t.Fatalf("accepted unproven lineage %+v %v", got, err)
		}
	}
	requireRejected(s)
	execOne := func(query string, args ...any) {
		t.Helper()
		result, err := db.ExecContext(ctx, query, args...)
		if err != nil {
			t.Fatal(err)
		}
		n, err := result.RowsAffected()
		if err != nil || n != 1 {
			t.Fatalf("rows=%d err=%v", n, err)
		}
	}
	// Fixture-only setup of the already existing successful CREATE state.
	execOne("UPDATE public.compute_operations SET status='SUCCEEDED',provider_resource_id=$3,provider_resource_uid=$4,version=version+1 WHERE tenant_id=$1 AND compute_operation_id=$2", s.TenantID, a.Operation.ID, s.Namespace+"/"+job, uid)
	execOne("UPDATE public.compute_allocations SET phase='BOUND',version=version+1 WHERE tenant_id=$1 AND allocation_id=$2", s.TenantID, s.AllocationID)
	requireRejected(s) // a successful Operation alone does not prove the pin
	req := provider.Request{OperationID: a.Operation.ID, TenantID: s.TenantID, WorkloadID: s.WorkloadID, ProviderID: s.ProviderID, IdempotencyKey: a.Operation.IdempotencyKey, RequestDigest: a.Operation.RequestDigest, DesiredGeneration: a.Operation.Generation, Kind: operation.Create}
	if err := pins.PutCreatePin(s.Namespace, req, job, uid); err != nil {
		t.Fatal(err)
	}
	got, err := repo.ReadAllocationGPUCreateLineage(ctx, s, pins)
	if err != nil || got.Scope != s || got.JobUID != uid || got.JobName != job || got.Request != req || got.AllocationVersion != a.Allocation.Version+1 || got.CreateVersion != a.Operation.Version+1 {
		t.Fatalf("unexpected persisted lineage %+v %v", got, err)
	}
	wrong := s
	wrong.ProjectID = "foreign-project"
	requireRejected(wrong)
	wrong = s
	wrong.TenantID = "foreign-tenant"
	requireRejected(wrong)
	execOne("UPDATE public.compute_allocations SET phase='RELEASING',version=version+1 WHERE tenant_id=$1 AND allocation_id=$2", s.TenantID, s.AllocationID)
	requireRejected(s)
}
