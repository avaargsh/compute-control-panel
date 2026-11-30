package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestObserveBoundKubernetesReleaseEvidence(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func(*ReleaseEvidenceCandidate)
		valid bool
	}{
		{name: "exact historical identity", valid: true},
		{name: "foreign workload", edit: func(c *ReleaseEvidenceCandidate) { c.PriorQueue.Job.WorkloadID = "foreign" }},
		{name: "successor job", edit: func(c *ReleaseEvidenceCandidate) { c.PriorQueue.Job.Job.UID = "successor" }},
		{name: "missing admission", edit: func(c *ReleaseEvidenceCandidate) { c.PriorQueue.Job.KueueAdmitted = false }},
		{name: "missing queue pin", edit: func(c *ReleaseEvidenceCandidate) { c.PriorQueue.LocalQueue.UID = "" }},
		{name: "different device", edit: func(c *ReleaseEvidenceCandidate) { c.PriorPodClaim.Claim.Device.Device = "foreign" }},
		{name: "missing durable snapshot", edit: func(c *ReleaseEvidenceCandidate) { c.PreDeleteSnapshot = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads atomic.Int32
			claim := clearedDRAClaimJSON(t, nil)
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected mutation: %s", r.Method)
					http.Error(w, "read only", http.StatusMethodNotAllowed)
					return
				}
				reads.Add(1)
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.RequestURI() {
				case "/api/v1/namespaces/tenant-a/pods":
					_, _ = fmt.Fprint(w, absentPodList)
				case "/apis/kueue.x-k8s.io/v1beta1/namespaces/tenant-a/workloads":
					_, _ = fmt.Fprint(w, clearedWorkloadList)
				case "/apis/kueue.x-k8s.io/v1beta1/namespaces/tenant-a/localqueues/lq-a":
					_, _ = fmt.Fprint(w, queueLocalJSON)
				case "/apis/kueue.x-k8s.io/v1beta1/clusterqueues/cq-a":
					_, _ = fmt.Fprint(w, clearedClusterQueue)
				case "/apis/resource.k8s.io/v1/namespaces/tenant-a/resourceclaims/gpu-claim-a":
					_, _ = fmt.Fprint(w, claim)
				default:
					t.Errorf("unexpected read: %s", r.URL.RequestURI())
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			client := srv.Client()
			client.Timeout = 3 * time.Second
			reader, err := NewKubernetesObservationReader(srv.URL, client)
			if err != nil {
				t.Fatal(err)
			}
			c := releaseCandidateFixture()
			c.PodAbsent = KubernetesPodAbsentObservation{}
			c.QuotaCleared = KueueQuotaClearedObservation{}
			c.ClaimUnallocated = DRAClaimUnallocatedObservation{}
			c.ClaimAbsent = nil
			if tc.edit != nil {
				tc.edit(&c)
			}
			got, err := reader.ObserveBoundKubernetesReleaseEvidence(context.Background(), c)
			if tc.valid {
				if err != nil || reads.Load() != 20 || got.PodAbsent.PreviousPod != c.PriorQueue.Job.Pod ||
					got.ClaimUnallocated.CurrentClaim.UID != c.PriorPodClaim.Claim.Claim.UID {
					t.Fatalf("bound evidence: %+v err=%v reads=%d", got, err, reads.Load())
				}
			} else if err == nil || reads.Load() != 0 || got.Create.ID != "" || got.PreDeleteSnapshot != nil {
				t.Fatalf("invalid history escaped: %+v err=%v reads=%d", got, err, reads.Load())
			}
		})
	}
}
