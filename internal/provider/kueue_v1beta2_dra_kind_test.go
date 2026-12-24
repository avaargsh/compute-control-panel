package provider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"
)

// Test-only history: read from the same restricted API client, preserved
// across fresh processes in a private fixture file. Not a durable receipt.
type v1beta2DRAKindHistory struct {
	Queue    KueueV1Beta2QueueBindingCandidate
	PodClaim DRAPodClaimObservation
}

func TestKueueV1Beta2DRAReleaseKind(t *testing.T) {
	phase := os.Getenv("CCP_KUEUE_V21_DRA_PHASE")
	if phase == "" {
		t.Skip("requires explicit disposable v0.21 simulated DRA fixture")
	}
	if os.Getenv("CCP_DISPOSABLE_KIND_SMOKE") != "1" {
		t.Fatal("disposable opt-in required")
	}
	candidate, err := NewServiceAccountKueueV1Beta2QueueCandidate(
		os.Getenv("CCP_KUEUE_V21_API"), os.Getenv("CCP_KUEUE_V21_CA"), os.Getenv("CCP_KUEUE_V21_DRA_TOKEN"),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
	defer cancel()
	const namespace, queueName = "ccp-kueue-v21-dra", "ccp-v21-dra"
	queueQuery := KueueQueueBindingQuery{
		Job: KubernetesJobQuery{
			TenantID: "tenant-a", WorkloadID: "workload-dra", DesiredGeneration: 7,
			Namespace: namespace, JobName: "ccp-dra-job", ExpectedJobUID: os.Getenv("CCP_KUEUE_V21_DRA_JOB_UID"),
		},
		LocalQueueName: queueName, LocalQueueUID: os.Getenv("CCP_KUEUE_V21_DRA_LQ_UID"),
		ClusterQueueName: queueName, ClusterQueueUID: os.Getenv("CCP_KUEUE_V21_DRA_CQ_UID"),
	}
	claimQuery := DRAPodClaimQuery{
		Claim: DRAClaimQuery{
			Namespace: namespace, ClaimName: os.Getenv("CCP_KUEUE_V21_DRA_CLAIM_NAME"),
			ExpectedClaimUID: os.Getenv("CCP_KUEUE_V21_DRA_CLAIM_UID"),
			PodName:          os.Getenv("CCP_KUEUE_V21_DRA_POD_NAME"), ExpectedPodUID: os.Getenv("CCP_KUEUE_V21_DRA_POD_UID"),
			Request: "gpu", Driver: "gpu.example.com",
			Pool: os.Getenv("CCP_KUEUE_V21_DRA_POOL"), Device: os.Getenv("CCP_KUEUE_V21_DRA_DEVICE"),
		},
		ExpectedJobUID: queueQuery.Job.ExpectedJobUID, ExpectedNodeName: os.Getenv("CCP_KUEUE_V21_DRA_NODE"),
		PodClaimAlias: "gpu", ClaimTemplateName: "ccp-example-gpu",
	}
	priorPath := os.Getenv("CCP_KUEUE_V21_DRA_PRIOR")
	workloadUID := os.Getenv("CCP_KUEUE_V21_DRA_WORKLOAD_UID")
	if queueQuery.validate() != nil || claimQuery.validate() != nil || priorPath == "" || !validDRAIdentity(workloadUID) {
		t.Fatal("missing immutable test identity pins")
	}
	// The test permits bounded retry for opaque resourceVersion churn, not
	// for changed object identity, missing scope, or a different API pin.
	retry := func(read func() error) {
		t.Helper()
		var last error
		for {
			if last = read(); last == nil {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("stable DRA candidate did not converge: %v", last)
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
	checkHistory := func(prior v1beta2DRAKindHistory) bool {
		q, p := prior.Queue.Binding, prior.PodClaim
		return prior.Queue.APIVersion == KueueAPIV1Beta2 &&
			q.Stage == KueuePodPlaced &&
			q.Job.Job.UID == queueQuery.Job.ExpectedJobUID && q.Job.Job.Namespace == namespace &&
			q.Job.KueueWorkload.UID == workloadUID && q.Job.Pod.UID == claimQuery.Claim.ExpectedPodUID &&
			q.LocalQueue.UID == queueQuery.LocalQueueUID && q.ClusterQueue.UID == queueQuery.ClusterQueueUID &&
			q.Job.KueueQuotaReserved && q.Job.KueueAdmitted && q.Job.KueueClusterQueue == queueName &&
			q.Job.Pod == p.Pod && p.NodeName == claimQuery.ExpectedNodeName &&
			p.Claim.Claim.Name == claimQuery.Claim.ClaimName && p.Claim.Claim.UID == claimQuery.Claim.ExpectedClaimUID &&
			p.Claim.PodUID == claimQuery.Claim.ExpectedPodUID && p.PodClaimAlias == "gpu" && p.ConsumerContainer == "consumer" &&
			p.Claim.Device == (DRAAllocatedDevice{Request: "gpu", Driver: "gpu.example.com",
				Pool: claimQuery.Claim.Pool, Device: claimQuery.Claim.Device})
	}
	switch phase {
	case "capture":
		var history v1beta2DRAKindHistory
		retry(func() error {
			binding, err := candidate.ReadBinding(ctx, queueQuery)
			if err != nil {
				return err
			}
			// The DRA API is resource.k8s.io/v1 independently of the
			// Kueue API pin; use the same read-only client for both.
			claim, err := candidate.reader.ObserveDRAPodClaim(ctx, claimQuery)
			if err != nil {
				return err
			}
			if binding.Binding.Job.Pod != claim.Pod {
				return ErrInvalidDRAObservation
			}
			history = v1beta2DRAKindHistory{Queue: binding, PodClaim: claim}
			return nil
		})
		if !checkHistory(history) {
			t.Fatal("captured DRA history does not match immutable fixture pins")
		}
		var assignments []kubePodSetAssignment
		if err := json.Unmarshal([]byte(history.Queue.Binding.Job.KueuePodSetAssignmentsJSON), &assignments); err != nil ||
			len(assignments) != 1 || assignments[0].ResourceUsage["example.com/gpu"] != "1" {
			t.Fatal("candidate did not preserve actual logical device-count quota")
		}
		if got, err := candidate.ReadReleaseSnapshot(ctx, history.Queue, history.PodClaim); !errors.Is(err, ErrUncorrelatedReleaseEvidence) || got != (KueueV1Beta2ReleaseSnapshotCandidate{}) {
			t.Fatalf("live allocated simulated device incorrectly cleared: %+v %v", got, err)
		}
		body, err := json.Marshal(history)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(priorPath, body, 0600); err != nil {
			t.Fatal(err)
		}
		t.Log("PASS: v1beta2 DRA history captured; live reservation and allocated Claim cannot clear")
	case "released":
		body, err := os.ReadFile(priorPath)
		if err != nil {
			t.Fatal(err)
		}
		var history v1beta2DRAKindHistory
		if err := json.Unmarshal(body, &history); err != nil || !checkHistory(history) {
			t.Fatal("persisted test history mismatches exact fixture pins")
		}
		var result KueueV1Beta2ReleaseSnapshotCandidate
		retry(func() error {
			var err error
			result, err = candidate.ReadReleaseSnapshot(ctx, history.Queue, history.PodClaim)
			return err
		})
		got := result.Snapshot
		q := history.Queue.Binding
		if result.APIVersion != KueueAPIV1Beta2 ||
			got.PodAbsent.PreviousPod != q.Job.Pod || got.PodAbsent.PodListResourceVersion == "" ||
			got.QuotaCleared.PreviousWorkload != q.Job.KueueWorkload || got.QuotaCleared.WorkloadListResourceVersion == "" ||
			!sameKubeResourceIdentity(got.QuotaCleared.LocalQueue, q.LocalQueue) ||
			!sameKubeResourceIdentity(got.QuotaCleared.ClusterQueue, q.ClusterQueue) ||
			got.ClaimAbsent.PreviousClaim != history.PodClaim.Claim.Claim || got.ClaimAbsent.ClaimListResourceVersion == "" ||
			got.ClaimUnallocated != (DRAClaimUnallocatedObservation{}) {
			t.Fatalf("release snapshot did not preserve all three historical identities: %+v", result)
		}
		t.Log("PASS: v1beta2 stable Pod/Workload/Claim LIST absence and idle queue across two sweeps; NOT physical release")
	default:
		t.Fatal("unknown DRA fixture phase")
	}
}
