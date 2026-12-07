package provider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"
)

// Invoked only by the separate v0.21 disposable Kind smoke. The test gets
// a short-lived, read-only ServiceAccount token and CA, not admin credentials.
// The shell fixture creates/deletes the Job; this test only reads API objects.
func TestKueueV1Beta2QueueCandidateKind(t *testing.T) {
	phase := os.Getenv("CCP_KUEUE_V21_CANDIDATE_PHASE")
	if phase == "" {
		t.Skip("requires explicit disposable v0.21 Kind fixture")
	}
	if os.Getenv("CCP_DISPOSABLE_KIND_SMOKE") != "1" {
		t.Fatal("explicit disposable opt-in required")
	}
	candidate, err := NewServiceAccountKueueV1Beta2QueueCandidate(
		os.Getenv("CCP_KUEUE_V21_API"), os.Getenv("CCP_KUEUE_V21_CA"), os.Getenv("CCP_KUEUE_V21_TOKEN"),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	query := KueueQueueBindingQuery{
		Job: KubernetesJobQuery{
			TenantID: "tenant-a", WorkloadID: "workload-a", DesiredGeneration: 7,
			Namespace: "ccp-kueue-v21", JobName: "ccp-job", ExpectedJobUID: os.Getenv("CCP_KUEUE_V21_JOB_UID"),
		},
		LocalQueueName: "ccp-v21", LocalQueueUID: os.Getenv("CCP_KUEUE_V21_LQ_UID"),
		ClusterQueueName: "ccp-v21", ClusterQueueUID: os.Getenv("CCP_KUEUE_V21_CQ_UID"),
	}
	priorPath := os.Getenv("CCP_KUEUE_V21_PRIOR")
	if query.validate() != nil || priorPath == "" || os.Getenv("CCP_KUEUE_V21_WL_UID") == "" {
		t.Fatal("fixture identity missing")
	}
	// Wait for a bounded stable UID/RV read, allowing controller status churn.
	retry := func(read func() error) {
		t.Helper()
		for {
			if err := read(); err == nil {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatal("stable candidate observation did not converge")
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
	switch phase {
	case "binding":
		var prior KueueV1Beta2QueueBindingCandidate
		retry(func() error {
			var err error
			prior, err = candidate.ReadBinding(ctx, query)
			if err == nil && prior.Binding.Stage != KueuePodPlaced {
				return ErrInvalidKueueObservation
			}
			return err
		})
		if prior.APIVersion != KueueAPIV1Beta2 ||
			prior.Binding.Job.KueueWorkload.UID != os.Getenv("CCP_KUEUE_V21_WL_UID") ||
			prior.Binding.LocalQueue.UID != query.LocalQueueUID || prior.Binding.ClusterQueue.UID != query.ClusterQueueUID ||
			!prior.Binding.Job.KueueQuotaReserved {
			t.Fatal("binding did not preserve pinned reservation identity")
		}
		if result, err := candidate.ReadQuotaCleared(ctx, prior); !errors.Is(err, ErrInvalidKueueObservation) || result != (KueueV1Beta2QuotaClearedCandidate{}) {
			t.Fatalf("live reservation incorrectly clears: %+v %v", result, err)
		}
		body, err := json.Marshal(prior)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(priorPath, body, 0600); err != nil {
			t.Fatal(err)
		}
		t.Log("PASS: v1beta2 pinned queue binding and live-reservation rejection")
	case "recovered", "clear", "stale":
		body, err := os.ReadFile(priorPath)
		if err != nil {
			t.Fatal(err)
		}
		var prior KueueV1Beta2QueueBindingCandidate
		if err := json.Unmarshal(body, &prior); err != nil {
			t.Fatal(err)
		}
		if prior.Binding.Job.Job.UID != query.Job.ExpectedJobUID ||
			prior.Binding.Job.KueueWorkload.UID != os.Getenv("CCP_KUEUE_V21_WL_UID") ||
			prior.Binding.LocalQueue.UID != query.LocalQueueUID || prior.Binding.ClusterQueue.UID != query.ClusterQueueUID {
			t.Fatal("prior fixture identity mismatch")
		}
		if phase == "recovered" {
			before, err := ProjectRelistSnapshot(prior.Binding.Job)
			if err != nil || before.Phase != "NOT_READY" || !inactiveRelistProjection(before) {
				t.Fatal("invalid predecessor relist projection")
			}
			// These sequence values belong to this disposable test, not
			// Kubernetes resourceVersions or a production durable CAS.
			before.ReadSequence = 1
			fence, err := AdvanceRelistFence(RelistFence{}, before)
			if err != nil {
				t.Fatal(err)
			}
			var current KueueV1Beta2QueueBindingCandidate
			retry(func() error {
				var err error
				current, err = candidate.ReadBinding(ctx, query)
				if err == nil && current.Binding.Stage != KueuePodPlaced {
					return ErrInvalidKueueObservation
				}
				return err
			})
			old, now := prior.Binding, current.Binding
			if current.APIVersion != KueueAPIV1Beta2 ||
				!sameKubeResourceIdentity(old.Job.Job, now.Job.Job) ||
				!sameKubeResourceIdentity(old.Job.KueueWorkload, now.Job.KueueWorkload) ||
				!sameKubeResourceIdentity(old.Job.Pod, now.Job.Pod) ||
				!sameKubeResourceIdentity(old.LocalQueue, now.LocalQueue) ||
				!sameKubeResourceIdentity(old.ClusterQueue, now.ClusterQueue) ||
				old.Job.PodNodeName != now.Job.PodNodeName ||
				old.Job.KueueClusterQueue != now.Job.KueueClusterQueue ||
				old.Job.KueuePodSetAssignmentsJSON != now.Job.KueuePodSetAssignmentsJSON ||
				!now.Job.KueueQuotaReserved || !now.Job.KueueAdmitted {
				t.Fatal("controller restart changed pinned reservation/placement identity")
			}
			after, err := ProjectRelistSnapshot(now.Job)
			if err != nil || after.Phase != "NOT_READY" || !inactiveRelistProjection(after) {
				t.Fatal("controller restart promoted or lost structural projection")
			}
			after.ReadSequence = 2
			next, err := AdvanceRelistFence(fence, after)
			if err != nil || next.ReadSequence != 2 || next.Phase != "NOT_READY" ||
				next.JobUID != fence.JobUID || next.WorkloadUID != fence.WorkloadUID || next.PodUID != fence.PodUID {
				t.Fatalf("relist fence did not recover exact historical identity: %+v %v", next, err)
			}
			if result, err := candidate.ReadQuotaCleared(ctx, prior); !errors.Is(err, ErrInvalidKueueObservation) || result != (KueueV1Beta2QuotaClearedCandidate{}) {
				t.Fatalf("controller restart incorrectly cleared live reservation: %+v %v", result, err)
			}
			t.Log("PASS: v1beta2 controller restart retains pinned reservation and bounded relist fence")
			return
		}
		if phase == "stale" {
			if result, err := candidate.ReadBinding(ctx, query); !errors.Is(err, ErrInvalidKueueObservation) || result != (KueueV1Beta2QueueBindingCandidate{}) {
				t.Fatalf("stale Job binding accepted: %+v %v", result, err)
			}
			t.Log("PASS: v1beta2 candidate rejects predecessor Job UID")
			return
		}
		var result KueueV1Beta2QuotaClearedCandidate
		retry(func() error {
			var err error
			result, err = candidate.ReadQuotaCleared(ctx, prior)
			return err
		})
		if result.APIVersion != KueueAPIV1Beta2 || result.Observation.PreviousWorkload != prior.Binding.Job.KueueWorkload ||
			result.Observation.LocalQueue.UID != query.LocalQueueUID || result.Observation.ClusterQueue.UID != query.ClusterQueueUID ||
			result.Observation.WorkloadListResourceVersion == "" {
			t.Fatal("clear observation did not preserve queue/Workload identity")
		}
		t.Log("PASS: v1beta2 pinned structural quota-clear observation; no release authority")
	default:
		t.Fatal("unsupported disposable candidate phase")
	}
}
