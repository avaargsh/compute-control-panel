package provider

import (
	"context"
	"strings"
	"testing"
)

func TestFacilityAdmissionPendingNativeRead(t *testing.T) {
	job := strings.TrimSuffix(testKubeJob, "}") + `,"spec":{"suspend":true}}`
	workload := strings.Replace(nativePendingReservation, `"status":{`, `"status":{"admissionChecks":[{"name":"ccp-facility","state":"Pending"}],`, 1)
	tests := []struct {
		name, job, workload, pods string
		want                      bool
	}{
		{"pending", job, workload, `{"items":[]}`, true},
		{"missing check", job, nativePendingReservation, `{"items":[]}`, false},
		{"not suspended", testKubeJob, workload, `{"items":[]}`, false},
		{"already ready", job, strings.Replace(workload, `"state":"Pending"`, `"state":"Ready"`, 1), `{"items":[]}`, false},
		{"retry", job, strings.Replace(workload, `"state":"Pending"`, `"state":"Retry"`, 1), `{"items":[]}`, false},
		{"duplicate check", job, strings.Replace(workload, `"state":"Pending"}]`, `"state":"Pending"},{"name":"ccp-facility","state":"Pending"}]`, 1), `{"items":[]}`, false},
		{"pod exists", job, workload, `{"items":[{}]}`, false},
		{"missing items", job, workload, `{}`, false},
		{"partial pod list", job, workload, `{"metadata":{"continue":"more"},"items":[]}`, false},
		{"admitted", job, nativeAdmittedReservation, `{"items":[]}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reader, reads, closeReader := testKubeReader(t, tt.job, tt.workload, tt.pods, 0)
			defer closeReader()
			e, stage, err := reader.ObserveJob(context.Background(), observedJobQuery())
			eligible := err == nil && AssessFacilityAdmissionPending(e, "ccp-facility", "cq-a") == nil
			if eligible != tt.want {
				t.Fatalf("eligible=%t want=%t stage=%s err=%v evidence=%+v", eligible, tt.want, stage, err, e)
			}
			if tt.want {
				if reads.Load() != 4 || stage != KueueUnproven {
					t.Fatalf("expected read-only Job/Workload/Pod observation, reads=%d stage=%s", reads.Load(), stage)
				}
				if AssessFacilityAdmissionPending(e, "different-check", "cq-a") == nil ||
					AssessFacilityAdmissionPending(e, "ccp-facility", "different-queue") == nil {
					t.Fatal("incorrect configured check or queue accepted")
				}
				e.KueueEvictedCondition = KueueConditionEvidence{Status: "Unknown"}
				if AssessFacilityAdmissionPending(e, "ccp-facility", "cq-a") == nil {
					t.Fatal("unknown eviction accepted")
				}
			}
		})
	}
}
