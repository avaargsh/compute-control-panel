package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// The runner starts this test in a different process from canonical staging,
// with a separate name-scoped ServiceAccount. It reads the original CREATE
// pin from PostgreSQL; no in-memory binding or caller-supplied UID adoption.
// Fixture-only source revocation authorizes the canonical cleanup Operation.
// The real worker is killed before reconciliation; no GPU release is inferred.
func TestPDPostgresKubeJobSetCleanup(t *testing.T) {
	if os.Getenv("CCP_PD_KIND_CLEANUP_MODE") == "" {
		t.Skip("requires disposable Kind cleanup harness")
	}
	const ns = "ccp-pd-paired-smoke"
	mode := os.Getenv("CCP_PD_KIND_CLEANUP_MODE")
	if os.Getenv("CCP_DISPOSABLE_KIND_SMOKE") != "1" ||
		os.Getenv("CCP_PD_KIND_NAMESPACE") != ns ||
		(mode != "delete" && mode != "replay") {
		t.Fatal("requires explicit disposable cleanup fixture")
	}
	for _, key := range []string{
		"DATABASE_URL", "CCP_PD_KIND_BINDING_DSN", "CCP_PD_KIND_API_URL",
		"CCP_PD_KIND_CA_PATH", "CCP_PD_KIND_CLEANUP_TOKEN_PATH",
		"CCP_PD_KIND_RECEIPT_PATH", "CCP_PD_KIND_CLEANUP_RECEIPT_PATH",
		"CCP_PD_KIND_JOBSET_NAME", "CCP_PD_KIND_STAGE_BINARY",
	} {
		if os.Getenv(key) == "" {
			t.Fatalf("missing cleanup fixture field %s", key)
		}
	}
	db := openIntegrationDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if string(pdFaultKubectl(t, ctx, nil, "config", "current-context")) != "kind-ccp-kueue-smoke\n" {
		t.Fatal("not disposable Kind context")
	}
	var staged struct {
		IntentID string `json:"intent_id"`
		UID      string `json:"uid"`
	}
	raw, err := os.ReadFile(os.Getenv("CCP_PD_KIND_RECEIPT_PATH"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &staged); err != nil || len(staged.IntentID) != 64 || staged.UID == "" {
		t.Fatal("missing canonical staging receipt")
	}
	name := os.Getenv("CCP_PD_KIND_JOBSET_NAME")
	plan := provider.PDJobSetPlan{
		IntentID: staged.IntentID, PrefillReplicas: 1, DecodeReplicas: 1,
		PrefillGPUsPerReplica: 1, DecodeGPUsPerReplica: 1,
		ResourceClaimTemplateName: "pd-gpu",
	}
	var pinnedUID string
	if err := db.QueryRowContext(ctx, `SELECT tenant_id,workload_id,provider_id,desired_generation,job_uid
		FROM public.kueue_job_create_pins
		WHERE namespace=$1 AND operation_id=$2 AND job_name=$3 AND operation_kind='CREATE'
		  AND request_digest=$4`, ns, "pd-operation-"+staged.IntentID, name, "sha256:"+staged.IntentID).
		Scan(&plan.TenantID, &plan.WorkloadID, &plan.ProviderID, &plan.Generation, &pinnedUID); err != nil || pinnedUID != staged.UID {
		t.Fatalf("original CREATE pin not recovered: %v", err)
	}
	req := provider.Request{
		OperationID: pdCleanupID(plan.IntentID),
		TenantID:    plan.TenantID, WorkloadID: plan.WorkloadID, ProviderID: plan.ProviderID,
		IdempotencyKey: "pd-delete-" + plan.IntentID, RequestDigest: "sha256:" + plan.IntentID,
		DesiredGeneration: plan.Generation, Kind: operation.Delete,
		TargetResourceID: ns + "/" + name, TargetResourceUID: pinnedUID,
	}
	writer, err := provider.NewServiceAccountPDJobSetDeleteAdapter(
		os.Getenv("CCP_PD_KIND_API_URL"), os.Getenv("CCP_PD_KIND_CA_PATH"),
		os.Getenv("CCP_PD_KIND_CLEANUP_TOKEN_PATH"), ns, ns,
		os.Getenv("CCP_PD_KIND_BINDING_DSN"), plan,
	)
	if err != nil {
		t.Fatalf("dedicated cleanup adapter: %v", err)
	}
	repo, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	owner := PDIntentOwner{TenantID: plan.TenantID}
	var poolID string
	if err := db.QueryRowContext(ctx, `SELECT i.project_id,i.owner_service,i.owner_resource_type,i.owner_resource_id,p.pool_id
		FROM public.compute_pd_intents i JOIN public.compute_pd_promotions p ON p.intent_id=i.intent_id
		WHERE i.intent_id=$1 AND i.tenant_id=$2`, plan.IntentID, plan.TenantID).
		Scan(&owner.ProjectID, &owner.Service, &owner.ResourceType, &owner.ResourceID, &poolID); err != nil {
		t.Fatal(err)
	}
	var cleanup operation.Operation
	var result operation.Observation
	if mode == "delete" {
		// Inspect may not claim absence (or success) before a DELETE intent.
		before, err := writer.Inspect(ctx, req)
		if err != nil || before.Result != operation.ObservationConflict ||
			before.ReasonCode != "PD_JOBSET_DELETE_NOT_RECORDED" {
			t.Fatalf("unrecorded cleanup unexpectedly proved deletion: %+v %v", before, err)
		}
		wrong := req
		wrong.TargetResourceUID = "not-the-original-uid"
		if _, err := writer.Apply(ctx, wrong); !errors.Is(err, provider.ErrOperationConflict) {
			t.Fatalf("unbound DELETE was not denied: %v", err)
		}
		var count int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM public.kueue_job_delete_tombstones
			WHERE namespace=$1 AND tenant_id=$2 AND operation_id=$3`,
			ns, req.TenantID, req.OperationID).Scan(&count); err != nil || count != 0 {
			t.Fatalf("wrong UID wrote DELETE intent: count=%d err=%v", count, err)
		}
		// Cleanup requires an explicit independent revocation, not mere expiry
		// or a request from a mismatched owner.
		if _, _, err := repo.AcceptPDCleanupOperation(ctx, owner, plan.IntentID, "cleanup-kind"); !errors.Is(err, ErrPDCleanupBlocked) {
			t.Fatalf("unrevoked source accepted cleanup: %v", err)
		}
		setRevoked := func(revoked bool) {
			t.Helper()
			if _, err := db.ExecContext(ctx, `UPDATE public.compute_pd_intent_fences SET revoked=$2,fence_version=fence_version+1
				WHERE tenant_id=$1 AND workload_id=$3`, plan.TenantID, revoked, plan.WorkloadID); err != nil {
				t.Fatal(err)
			}
		}
		setRevoked(true)
		wrongOwner := owner
		wrongOwner.ResourceID += "wrong"
		if _, _, err := repo.AcceptPDCleanupOperation(ctx, wrongOwner, plan.IntentID, "cleanup-kind"); !errors.Is(err, ErrPDCleanupBlocked) {
			t.Fatalf("wrong owner accepted cleanup: %v", err)
		}
		accepted, created, err := repo.AcceptPDCleanupOperation(ctx, owner, plan.IntentID, "cleanup-kind")
		if err != nil || !created || accepted.Operation.ID != req.OperationID ||
			accepted.Operation.TargetResourceUID != req.TargetResourceUID || accepted.Operation.TargetResourceID != req.TargetResourceID ||
			accepted.Operation.Status != operation.Pending {
			t.Fatalf("canonical cleanup acceptance: %+v %t %v", accepted, created, err)
		}
		again, created, err := repo.AcceptPDCleanupOperation(ctx, owner, plan.IntentID, "cleanup-kind-replay")
		if err != nil || created || again != accepted {
			t.Fatalf("cleanup acceptance replay: %+v %t %v", again, created, err)
		}
		if _, err := repo.ClaimOperation(ctx, owner.TenantID, req.OperationID, 1, "generic-worker", time.Minute); !errors.Is(err, operation.ErrTransition) {
			t.Fatalf("generic worker acquired PD cleanup: %v", err)
		}
		const worker = "pd-cleanup-kind-worker"
		claimed, err := repo.ClaimPDCleanupOperation(ctx, owner, plan.IntentID, accepted.Operation.Version, worker, 10*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		setRevoked(false)
		if _, err := repo.StartPDCleanupOperation(ctx, owner, plan.IntentID, claimed.Operation.Version, worker, claimed.Operation.FenceToken); !errors.Is(err, ErrPDCleanupBlocked) {
			t.Fatalf("restored source crossed start fence: %v", err)
		}
		setRevoked(true)
		started, err := repo.StartPDCleanupOperation(ctx, owner, plan.IntentID, claimed.Operation.Version, worker, claimed.Operation.FenceToken)
		if err != nil {
			t.Fatal(err)
		}
		calls := 0
		probe := func(context.Context, PDCleanupLease) error { calls++; return nil }
		setRevoked(false)
		if _, err := repo.WithCurrentPDCleanupFence(ctx, owner, plan.IntentID, started.Operation.Version, worker, started.Operation.FenceToken, probe); !errors.Is(err, ErrPDCleanupBlocked) || calls != 0 {
			t.Fatalf("restored source crossed actual effect fence: %v calls=%d", err, calls)
		}
		setRevoked(true)
		if _, err := repo.WithCurrentPDCleanupFence(ctx, owner, plan.IntentID, started.Operation.Version, worker, started.Operation.FenceToken+1, probe); !errors.Is(err, operation.ErrStaleLease) || calls != 0 {
			t.Fatalf("stale token crossed effect fence: %v calls=%d", err, calls)
		}
		marker := filepath.Join(t.TempDir(), "deleted")
		input, err := json.Marshal(map[string]any{"Owner": owner, "IntentID": plan.IntentID,
			"Worker": worker, "ProviderID": plan.ProviderID, "PoolID": poolID,
			"Version": started.Operation.Version, "Token": started.Operation.FenceToken, "Marker": marker})
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, os.Getenv("CCP_PD_KIND_STAGE_BINARY"), "-test.run=^TestDisposablePDCleanupProcess$", "-test.v")
		cmd.Env = append(os.Environ(), "CCP_PD_KIND_CLEANUP_CHILD=1")
		cmd.Stdin = bytes.NewReader(input)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		finished := make(chan error, 1)
		go func() { finished <- cmd.Wait() }()
		waited := false
		defer func() {
			if !waited {
				_ = cmd.Process.Kill()
				<-finished
			}
		}()
		for {
			if raw, err := os.ReadFile(marker); err == nil && string(raw) == "deleted\n" {
				break
			}
			select {
			case err := <-finished:
				waited = true
				t.Fatalf("cleanup child exited before ACK marker: %v", err)
			case <-ctx.Done():
				t.Fatal("cleanup ACK marker timeout")
			case <-time.After(50 * time.Millisecond):
			}
		}
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		err = <-finished
		waited = true
		var exited *exec.ExitError
		if !errors.As(err, &exited) {
			t.Fatalf("expected killed cleanup child: %v", err)
		}
		status, ok := exited.Sys().(syscall.WaitStatus)
		if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
			t.Fatal("cleanup process did not receive SIGKILL")
		}
		for {
			var expired bool
			if err := db.QueryRowContext(ctx, "SELECT clock_timestamp()>=$1::timestamptz", started.Operation.LeaseExpiresAt).Scan(&expired); err != nil {
				t.Fatal(err)
			}
			if expired {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("cleanup lease expiry timeout")
			case <-time.After(100 * time.Millisecond):
			}
		}
		unknown, err := repo.ExpireOperationLease(ctx, owner.TenantID, req.OperationID, started.Operation.Version)
		if err != nil || unknown.Status != operation.Unknown || unknown.FenceToken <= started.Operation.FenceToken {
			t.Fatalf("cleanup lease not fenced UNKNOWN: %+v %v", unknown, err)
		}
		if _, err := repo.WithCurrentPDCleanupFence(ctx, owner, plan.IntentID, unknown.Version, worker, unknown.FenceToken, probe); err == nil || calls != 0 {
			t.Fatalf("UNKNOWN cleanup was able to repeat Apply: %v", err)
		}
		lease, err := repo.BeginOperationReconciliation(ctx, owner.TenantID, req.OperationID, unknown.Version, "", 0, "pd-cleanup-inspector", 10*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		for {
			result, err = writer.Inspect(ctx, req)
			if err != nil {
				t.Fatalf("cleanup inspect: %v", err)
			}
			if result.Result == operation.TargetAbsent {
				break
			}
			if result.Result != operation.ObservationConflict || result.ReasonCode != "PD_JOBSET_DELETE_IN_PROGRESS" {
				t.Fatalf("unexpected observation while waiting for foreground GC: %+v", result)
			}
			select {
			case <-ctx.Done():
				t.Fatal("foreground deletion did not converge")
			case <-time.After(200 * time.Millisecond):
			}
		}
		if result.TargetResourceUID != pinnedUID || result.ResourceVersion != "kubernetes-jobset/absent" {
			t.Fatalf("DELETE absence not scoped to original UID: %+v", result)
		}
		// An acknowledged tombstone plus actual absence makes replay
		// idempotent; no new object is synthesized to satisfy the request.
		cleanup, err = repo.ReconcileOperation(ctx, owner.TenantID, req.OperationID, lease.Version, "pd-cleanup-inspector", lease.FenceToken,
			InspectionEvidence{ObservationID: "pd-cleanup-inspect-" + randomSuffix(t), EventID: "pd-cleanup-reconcile-" + randomSuffix(t),
				CorrelationID: "pd-cleanup-corr-" + randomSuffix(t), Source: "jobset-controller-kind", AdapterVersion: "pd-jobset-v1alpha2", Observation: result})
		if err != nil || cleanup.Status != operation.Succeeded {
			t.Fatalf("cleanup failed independent reconciliation: %+v %v", cleanup, err)
		}
	} else {
		cleanup, err = repo.GetOperation(ctx, owner.TenantID, req.OperationID)
		if err != nil || cleanup.Status != operation.Succeeded {
			t.Fatalf("missing canonical cleanup history: %+v %v", cleanup, err)
		}
		if _, err := repo.ClaimPDCleanupOperation(ctx, owner, plan.IntentID, cleanup.Version, "replay-worker", time.Minute); !errors.Is(err, operation.ErrTransition) {
			t.Fatalf("terminal cleanup entered another lease: %v", err)
		}
		// Runner has created a same-name successor with a new UID after
		// foreground GC. A fresh process must neither adopt nor delete it.
		result, err = writer.Inspect(ctx, req)
		if err != nil || result.Result != operation.ObservationConflict || result.ReasonCode != "PD_JOBSET_UID_REPLACED" {
			t.Fatalf("same-name successor not detected: %+v %v", result, err)
		}
		if _, err := writer.Apply(ctx, req); !errors.Is(err, provider.ErrOperationConflict) {
			t.Fatalf("DELETE replay accepted successor: %v", err)
		}
	}
	var acknowledged bool
	var tombstoneUID string
	if err := db.QueryRowContext(ctx, `SELECT job_uid,acknowledged FROM public.kueue_job_delete_tombstones
		WHERE namespace=$1 AND tenant_id=$2 AND operation_id=$3 AND job_name=$4
		  AND target_resource_uid=$5 AND target_resource_id=$6 AND request_digest=$7`,
		ns, req.TenantID, req.OperationID, name, pinnedUID, req.TargetResourceID, req.RequestDigest).
		Scan(&tombstoneUID, &acknowledged); err != nil || !acknowledged || tombstoneUID != pinnedUID {
		t.Fatalf("missing original UID tombstone: %v", err)
	}
	var allocationPhase, operationStatus, createUID string
	if err := db.QueryRowContext(ctx, `SELECT a.phase,o.status,o.provider_resource_uid
		FROM public.compute_allocations a JOIN public.compute_operations o ON o.allocation_id=a.allocation_id
		WHERE a.tenant_id=$1 AND a.workload_id=$2 AND a.desired_generation=$3
		  AND o.compute_operation_id=$4`, plan.TenantID, plan.WorkloadID, plan.Generation,
		"pd-operation-"+plan.IntentID).Scan(&allocationPhase, &operationStatus, &createUID); err != nil ||
		allocationPhase != "PENDING" || operationStatus != "SUCCEEDED" || createUID != pinnedUID {
		t.Fatalf("cleanup changed canonical allocation or CREATE history: phase=%s status=%s err=%v", allocationPhase, operationStatus, err)
	}
	receipt, err := json.Marshal(map[string]any{
		"mode": mode, "uid": pinnedUID, "result": result.Result,
		"reason": result.ReasonCode, "durable_tombstone": acknowledged,
		"allocation_phase": allocationPhase, "physical_gpu_verified": false,
		"cleanup_operation_status": cleanup.Status, "canonical_cleanup": true, "cleanup_sigkill": mode == "delete",
		"released": false, "driver_unprepared": false, "cost_final": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("CCP_PD_KIND_CLEANUP_RECEIPT_PATH"), receipt, 0600); err != nil {
		t.Fatal(err)
	}
	t.Logf("PD inert cleanup %s: %s; original UID=%s Allocation=%s", mode, result.Result, pinnedUID, allocationPhase)
}
