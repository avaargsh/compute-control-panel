package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

func TestReadHistoricalReleaseCreate(t *testing.T) {
	db := openIntegrationDB(t)
	repo, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	suffix := randomSuffix(t)
	params := registeredAcceptanceFixture(t, repo, ctx, "tenant-history-"+suffix,
		"idempotency-w-history-"+suffix, "idempotency-c-history-"+suffix,
		"event-create-history-"+suffix)
	accepted, created, err := repo.AcceptWorkload(ctx, params)
	if err != nil || !created {
		t.Fatalf("accept: created=%t err=%v", created, err)
	}
	o := accepted.Operation
	pin := provider.KueuePreDeleteDRASnapshot{
		Namespace: "tenant-a", TenantID: o.TenantID, WorkloadID: o.WorkloadID,
		ProviderID: o.ProviderID, CreateOperationID: o.ID, CreateGeneration: o.Generation,
		Job: provider.KubernetesResourceRef{Namespace: "tenant-a", Name: "job-" + suffix, UID: "uid-" + suffix},
	}
	if _, err := repo.ReadHistoricalReleaseCreate(ctx, pin); !errors.Is(err, operation.ErrObservation) {
		t.Fatalf("pending CREATE accepted: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE public.compute_operations SET status='SUCCEEDED',
		provider_resource_id=$3, provider_resource_uid=$4, version=version+1
		WHERE tenant_id=$1 AND compute_operation_id=$2`, o.TenantID, o.ID,
		pin.Namespace+"/"+pin.Job.Name, pin.Job.UID); err != nil {
		t.Fatal(err)
	}
	got, err := repo.ReadHistoricalReleaseCreate(ctx, pin)
	if err != nil || got.ID != o.ID || got.AllocationID != accepted.Allocation.AllocationID ||
		got.Status != operation.Succeeded || got.ProviderResourceUID != pin.Job.UID {
		t.Fatalf("historical CREATE: %+v err=%v", got, err)
	}
	for _, tc := range []struct {
		name string
		edit func(*provider.KueuePreDeleteDRASnapshot)
	}{
		{"tenant", func(p *provider.KueuePreDeleteDRASnapshot) { p.TenantID = "foreign" }},
		{"provider", func(p *provider.KueuePreDeleteDRASnapshot) { p.ProviderID = "foreign" }},
		{"workload", func(p *provider.KueuePreDeleteDRASnapshot) { p.WorkloadID = "foreign" }},
		{"generation", func(p *provider.KueuePreDeleteDRASnapshot) { p.CreateGeneration++ }},
		{"successor UID", func(p *provider.KueuePreDeleteDRASnapshot) { p.Job.UID = "successor" }},
		{"wrong Job", func(p *provider.KueuePreDeleteDRASnapshot) { p.Job.Name = "successor" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := pin
			tc.edit(&changed)
			got, err := repo.ReadHistoricalReleaseCreate(ctx, changed)
			if err == nil || got.ID != "" {
				t.Fatalf("foreign lineage accepted: %+v err=%v", got, err)
			}
		})
	}
}
