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
	case "clear", "stale":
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
