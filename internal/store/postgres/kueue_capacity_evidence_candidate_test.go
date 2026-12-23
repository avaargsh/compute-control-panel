package postgres

import (
	"context"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/provider"
)

func kueueCapacityEvidenceFixture(req provider.Request, namespace, jobName, jobUID string) (provider.KueueV1Beta2QueueBindingCandidate, provider.KueueCapacityByteMapping) {
	ref := func(name, uid, rv string) provider.KubernetesResourceRef {
		return provider.KubernetesResourceRef{Namespace: namespace, Name: name, UID: uid, ResourceVersion: rv}
	}
	source := provider.KueueV1Beta2QueueBindingCandidate{
		APIVersion: provider.KueueAPIV1Beta2,
		Binding: provider.KueueQueueBindingEvidence{
			Stage: provider.KueueAdmitted,
			Job: provider.KueueJobEvidence{
				TenantID: req.TenantID, WorkloadID: req.WorkloadID, DesiredGeneration: req.DesiredGeneration,
				Job:         ref(jobName, jobUID, "job-rv"),
				JobTenantID: req.TenantID, JobWorkloadID: req.WorkloadID, JobDesiredGeneration: req.DesiredGeneration,
				KueueWorkload:    ref("workload-queue", "queue-workload-uid", "workload-rv"),
				KueueOwnerJobUID: jobUID, KueueQuotaReserved: true, KueueAdmitted: true, KueueClusterQueue: "cq-a",
				KueueQuotaCondition:        provider.KueueConditionEvidence{Status: "True"},
				KueueAdmissionCondition:    provider.KueueConditionEvidence{Status: "True"},
				KueueEvictedCondition:      provider.KueueConditionEvidence{Status: "MISSING"},
				KueuePreemptedCondition:    provider.KueueConditionEvidence{Status: "MISSING"},
				KueuePodSetAssignmentsJSON: `[{"name":"main","flavors":{"ccp.example.com/memory":"gpu-flavor"},"resourceUsage":{"ccp.example.com/memory":"24Gi"},"count":1}]`,
			},
			LocalQueue:   ref("lq-a", "local-queue-uid", "local-rv"),
			ClusterQueue: provider.KubernetesResourceRef{Name: "cq-a", UID: "cluster-queue-uid", ResourceVersion: "cluster-rv"},
		},
	}
	mapping := provider.KueueCapacityByteMapping{ClusterID: "cluster-a", Revision: "mapping-r1", ResourceName: "ccp.example.com/memory", FlavorName: "gpu-flavor", Unit: "bytes"}
	return source, mapping
}

func TestKueueCapacityEvidenceCodec(t *testing.T) {
	req := provider.Request{OperationID: "create-a", TenantID: "tenant-a", WorkloadID: "workload-a",
		ProviderID: "provider-a", IdempotencyKey: "idem-a", RequestDigest: "sha256:" + strings.Repeat("a", 64),
		DesiredGeneration: 1, Kind: operation.Create}
	const ns, name, uid = "tenant-a", "job-a", "job-uid-a"
	source, mapping := kueueCapacityEvidenceFixture(req, ns, name, uid)
	pins := lockedCapacityPin{pin: provider.KueueCreatePin{Namespace: ns, Name: name, UID: uid, Request: req}}
	want, err := provider.AdvancePinnedKueueCapacityReservation(context.Background(), pins, ns, req,
		provider.KueuePinnedCapacityReservation{}, source, mapping, 1)
	if err != nil {
		t.Fatal(err)
	}
	body, digest, err := encodeKueueCapacityEvidence(want)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := decodeKueueCapacityEvidence(body, digest, 1, 24<<30); err != nil || got != want {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	for _, tc := range []struct {
		name        string
		body        []byte
		digest      string
		seq, charge int64
	}{
		{"bad digest", body, "sha256:" + strings.Repeat("b", 64), 1, 24 << 30},
		{"wrong sequence", body, digest, 2, 24 << 30},
		{"wrong scalar", body, digest, 1, 16 << 30},
		{"missing body", nil, digest, 1, 24 << 30},
		{"oversize body", make([]byte, maxCapacityEvidenceBytes+1), digest, 1, 24 << 30},
		{"trailing document", append(append([]byte{}, body...), []byte("{}")...), digest, 1, 24 << 30},
		{"unknown field", append([]byte(`{"untrusted":true,`), body[1:]...), digest, 1, 24 << 30},
		{"forged source", []byte(strings.Replace(string(body), "job-uid-a", "successor", 1)), digest, 1, 24 << 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeKueueCapacityEvidence(tc.body, tc.digest, tc.seq, tc.charge)
			if err == nil || got != (provider.KueuePinnedCapacityReservation{}) {
				t.Fatalf("corrupt evidence accepted: %+v %v", got, err)
			}
		})
	}
}
