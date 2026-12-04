package postgres

import (
	"context"
	"database/sql"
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
	if _, err := db.ExecContext(ctx, `UPDATE public.compute_allocations SET phase='RELEASING', version=version+1
		WHERE tenant_id=$1 AND allocation_id=$2`, c.TenantID, accepted.Allocation.AllocationID); err != nil {
		t.Fatal(err)
	}
	t.Run("fenced_same_transaction", func(t *testing.T) {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		fence, err := ResolveReleaseCommitFence(ctx, tx, c.TenantID, c.WorkloadID, accepted.Allocation.AllocationID, c.ID, d.ID)
		if err != nil {
			t.Fatal(err)
		}
		history, err := ReadFencedHistoricalReleaseOperations(ctx, tx, pin, fence)
		if err != nil || history.Create.ID != c.ID || history.Delete.ID != d.ID ||
			history.Absence.ObservationID != evidence.ObservationID {
			t.Fatalf("fenced history: %+v err=%v", history, err)
		}
		changed := pin
		changed.Job.UID = "successor"
		if h, err := ReadFencedHistoricalReleaseOperations(ctx, tx, changed, fence); !errors.Is(err, ErrReleaseCommitFence) || h.Create.ID != "" {
			t.Fatalf("successor UID accepted: %+v %v", h, err)
		}
		// A mutation visible only inside this caller transaction must
		// invalidate the old fence. Reading via another DB connection
		// would see the earlier version and incorrectly accept it.
		if _, err := tx.ExecContext(ctx, `UPDATE public.compute_operations SET version=version+1
			WHERE tenant_id=$1 AND compute_operation_id=$2`, c.TenantID, c.ID); err != nil {
			t.Fatal(err)
		}
		if h, err := ReadFencedHistoricalReleaseOperations(ctx, tx, pin, fence); !errors.Is(err, ErrReleaseCommitFence) || h.Create.ID != "" {
			t.Fatalf("stale fence accepted: %+v %v", h, err)
		}
		newFence, err := ResolveReleaseCommitFence(ctx, tx, c.TenantID, c.WorkloadID, accepted.Allocation.AllocationID, c.ID, d.ID)
		if err != nil {
			t.Fatal(err)
		}
		history, err = ReadFencedHistoricalReleaseOperations(ctx, tx, pin, newFence)
		if err != nil || int64(history.Create.Version) != newFence.CreateOperationVersion ||
			newFence.CreateOperationVersion != fence.CreateOperationVersion+1 {
			t.Fatalf("caller transaction version not observed: %+v %v", history, err)
		}
	})
	t.Run("fixed_snapshot_rejected", func(t *testing.T) {
		for _, level := range []sql.IsolationLevel{sql.LevelRepeatableRead, sql.LevelSerializable} {
			t.Run(level.String(), func(t *testing.T) {
				tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: level})
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				fence, err := ResolveReleaseCommitFence(ctx, tx, c.TenantID, c.WorkloadID, accepted.Allocation.AllocationID, c.ID, d.ID)
				if err != nil {
					t.Fatal(err)
				}
				if h, err := ReadFencedHistoricalReleaseOperations(ctx, tx, pin, fence); !errors.Is(err, ErrReleaseCommitFence) || h.Create.ID != "" || h.Delete.ID != "" {
					t.Fatalf("fixed snapshot accepted: %+v %v", h, err)
				}
			})
		}
	})
	t.Run("stale_delete_version_rejected", func(t *testing.T) {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		fence, err := ResolveReleaseCommitFence(ctx, tx, c.TenantID, c.WorkloadID, accepted.Allocation.AllocationID, c.ID, d.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE public.compute_operations SET version=version+1
			WHERE tenant_id=$1 AND compute_operation_id=$2`, c.TenantID, d.ID); err != nil {
			t.Fatal(err)
		}
		if h, err := ReadFencedHistoricalReleaseOperations(ctx, tx, pin, fence); !errors.Is(err, ErrReleaseCommitFence) || h.Create.ID != "" || h.Delete.ID != "" {
			t.Fatalf("stale DELETE fence accepted: %+v %v", h, err)
		}
		// Even a newly resolved fence cannot manufacture an observation
		// for a DELETE version with no corresponding reconciliation event.
		current, err := ResolveReleaseCommitFence(ctx, tx, c.TenantID, c.WorkloadID, accepted.Allocation.AllocationID, c.ID, d.ID)
		if err != nil {
			t.Fatal(err)
		}
		if h, err := ReadFencedHistoricalReleaseOperations(ctx, tx, pin, current); !errors.Is(err, operation.ErrObservation) || h.Create.ID != "" || h.Delete.ID != "" {
			t.Fatalf("unattested DELETE version accepted: %+v %v", h, err)
		}
	})
	pin.DeleteGeneration++
	if got, err := repo.ReadHistoricalReleaseOperations(ctx, pin); err == nil || got.Create.ID != "" || got.Delete.ID != "" {
		t.Fatalf("mismatched DELETE generation escaped as partial history: %+v err=%v", got, err)
	}
}
