package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

// The runner starts this test in a different process from canonical staging,
// with a separate name-scoped ServiceAccount. It reads the original CREATE
// pin from PostgreSQL; no in-memory binding or caller-supplied UID adoption.
// The DELETE request is a disposable fixture, not an authorized product
// cleanup Operation or a physical GPU release receipt.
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
		"CCP_PD_KIND_JOBSET_NAME",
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
		OperationID: "pd-delete-operation-" + plan.IntentID,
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
		ack, err := writer.Apply(ctx, req)
		if err != nil || ack.OperationID != req.OperationID || ack.RequestDigest != req.RequestDigest {
			t.Fatalf("real foreground DELETE: %+v %v", ack, err)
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
		replay, err := writer.Apply(ctx, req)
		if err != nil || replay != ack {
			t.Fatalf("already-absent DELETE replay: %+v %v", replay, err)
		}
	} else {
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
