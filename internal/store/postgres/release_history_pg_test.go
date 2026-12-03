package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

func TestReadHistoricalReleaseOperations(t *testing.T) {
	db := openIntegrationDB(t)
	repo, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	suffix := randomSuffix(t)
	params := registeredAcceptanceFixture(t, repo, ctx, "tenant-joined-"+suffix,
		"workload-joined-"+suffix, "create-joined-"+suffix, "event-joined-"+suffix)
	accepted, created, err := repo.AcceptWorkload(ctx, params)
	if err != nil || !created {
		t.Fatalf("accept: created=%t err=%v", created, err)
	}
	c := accepted.Operation
	jobName, jobUID := "job-"+suffix, "uid-"+suffix
	resourceID := "tenant-a/" + jobName
	if _, err := db.ExecContext(ctx, `UPDATE public.compute_operations SET status='SUCCEEDED',
		provider_resource_id=$3, provider_resource_uid=$4, version=version+1
		WHERE tenant_id=$1 AND compute_operation_id=$2`, c.TenantID, c.ID, resourceID, jobUID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE public.compute_workloads SET desired_generation=2,
		desired_state='DELETE_REQUESTED', observed_phase='RELEASING', version=version+1
		WHERE tenant_id=$1 AND workload_id=$2`, c.TenantID, c.WorkloadID); err != nil {
		t.Fatal(err)
	}
	d := operation.Operation{
		ID: "delete-joined-" + suffix, TenantID: c.TenantID, WorkloadID: c.WorkloadID,
		ProviderID: c.ProviderID, Generation: 2, Version: 1, Kind: operation.Delete,
		Status: operation.Pending, RequestDigest: "sha256:" + strings.Repeat("d", 64),
		IdempotencyKey: "delete-key-" + suffix, TargetResourceID: resourceID, TargetResourceUID: jobUID,
	}
	d, _, err = repo.CreateOperation(ctx, d, "event-delete-"+suffix, "corr-joined")
	if err != nil {
		t.Fatal(err)
	}
	pin := provider.KueuePreDeleteDRASnapshot{
		Namespace: "tenant-a", TenantID: c.TenantID, WorkloadID: c.WorkloadID, ProviderID: c.ProviderID,
		CreateOperationID: c.ID, DeleteOperationID: d.ID, CreateGeneration: c.Generation, DeleteGeneration: d.Generation,
		Job: provider.KubernetesResourceRef{Namespace: "tenant-a", Name: jobName, UID: jobUID},
	}
	if _, err := repo.ReadHistoricalReleaseOperations(ctx, pin); !errors.Is(err, operation.ErrObservation) {
		t.Fatalf("pending DELETE accepted: %v", err)
	}
	d, err = repo.ClaimOperation(ctx, d.TenantID, d.ID, d.Version, "worker", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	d, err = repo.StartOperation(ctx, d.TenantID, d.ID, d.Version, "worker", d.FenceToken)
	if err != nil {
		t.Fatal(err)
	}
	d, err = repo.MarkOperationUnknown(ctx, d.TenantID, d.ID, d.Version, "worker", d.FenceToken)
	if err != nil {
		t.Fatal(err)
	}
	d, err = repo.BeginOperationReconciliation(ctx, d.TenantID, d.ID, d.Version, "", 0, "reconciler", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	obs := trustedObservation(d, operation.TargetAbsent)
	obs.TargetResourceID, obs.TargetResourceUID = resourceID, jobUID
	evidence := inspectionEvidence(d, obs)
	d, err = repo.ReconcileOperation(ctx, d.TenantID, d.ID, d.Version, "reconciler", d.FenceToken, evidence)
	if err != nil || d.Status != operation.Succeeded {
		t.Fatalf("reconcile DELETE: %+v %v", d, err)
	}
	got, err := repo.ReadHistoricalReleaseOperations(ctx, pin)
	if err != nil || got.Create.ID != c.ID || got.Create.AllocationID != accepted.Allocation.AllocationID ||
		got.Delete.ID != d.ID || got.Absence.ObservationID != evidence.ObservationID {
		t.Fatalf("joined history: %+v err=%v", got, err)
	}
	pin.DeleteGeneration++
	if got, err := repo.ReadHistoricalReleaseOperations(ctx, pin); err == nil || got.Create.ID != "" || got.Delete.ID != "" {
		t.Fatalf("mismatched DELETE generation escaped as partial history: %+v err=%v", got, err)
	}
}
