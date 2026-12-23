package provider

import "testing"

func TestNativeJobStatusClassification(t *testing.T) {
	for _, tt := range []struct {
		name                        string
		stage                       KueueObservationStage
		e                           KueueJobEvidence
		suspended, complete, failed bool
		want                        string
	}{
		{name: "no data", want: "UNKNOWN"},
		{name: "suspended before Workload", suspended: true, want: "JOB_SUSPENDED"},
		{name: "waiting", suspended: true, e: KueueJobEvidence{KueueQuotaCondition: KueueConditionEvidence{Status: "False", Reason: "WaitingForQuota"}, KueueAdmissionCondition: KueueConditionEvidence{Status: "False"}}, want: "WAITING_FOR_QUOTA"},
		{name: "not confirmed quota", suspended: true, e: KueueJobEvidence{KueueQuotaCondition: KueueConditionEvidence{Status: "Unknown"}}, want: "JOB_SUSPENDED"},
		{name: "admission pending", suspended: true, e: KueueJobEvidence{KueueQuotaReserved: true}, want: "KUEUE_ADMISSION_PENDING"},
		{name: "admitted", stage: KueueAdmitted, e: KueueJobEvidence{KueueAdmitted: true, KueueQuotaReserved: true}, want: "KUEUE_ADMITTED"},
		{name: "admitted suspended", stage: KueueAdmitted, suspended: true, e: KueueJobEvidence{KueueAdmitted: true, KueueQuotaReserved: true}, want: "KUEUE_ADMITTED_PENDING_START"},
		{name: "pod placed", stage: KueuePodPlaced, e: KueueJobEvidence{KueueAdmitted: true, KueueQuotaReserved: true}, want: "POD_PLACED"},
		{name: "terminal complete", complete: true, want: "JOB_SUCCEEDED"},
		{name: "terminal failed", failed: true, want: "JOB_FAILED"},
		{name: "terminal contradiction", complete: true, failed: true, want: "UNKNOWN"},
		{name: "evicted", e: KueueJobEvidence{KueueEvicted: true}, want: "KUEUE_EVICTED"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := classifyNativeJobStatus(KueueJobCollection{Stage: tt.stage, Evidence: tt.e}, tt.suspended, tt.complete, tt.failed); got != tt.want {
				t.Fatalf("got %q want %q", got, tt.want)
			}
		})
	}
}

func TestNativeStatusPublicProjectionValidation(t *testing.T) {
	for _, tt := range []struct {
		v    NativeWorkloadObservation
		want bool
	}{
		{UnknownNativeWorkloadObservation(), true},
		{NativeWorkloadObservation{State: "CREATE_UNCONFIRMED", Source: "JOURNAL"}, true},
		{NativeWorkloadObservation{State: "JOB_DELETION_CONFIRMED", Source: "JOURNAL"}, true},
		{NativeWorkloadObservation{State: "KUEUE_ADMITTED", Source: "KUBERNETES", ObservedAt: "2026-12-23T06:00:00Z"}, true},
		{NativeWorkloadObservation{State: "POD_RUNNING", Source: "KUBERNETES", ObservedAt: "2026-12-23T06:00:00Z"}, true},
		{NativeWorkloadObservation{State: "RELEASED", Source: "JOURNAL"}, false},
		{NativeWorkloadObservation{State: "RUNNING", Source: "KUBERNETES", ObservedAt: "2026-12-23T06:00:00Z"}, false},
		{NativeWorkloadObservation{State: "KUEUE_ADMITTED", Source: "KUBERNETES"}, false},
		{NativeWorkloadObservation{State: "UNKNOWN", Source: "UNKNOWN", ObservedAt: "2026-12-23T06:00:00Z"}, false},
	} {
		if tt.v.Valid() != tt.want {
			t.Fatalf("unexpected validity: %+v", tt.v)
		}
	}
}

func TestNativePlacedPodState(t *testing.T) {
	e := KueueJobEvidence{Job: KubernetesResourceRef{Namespace: "ns", Name: "job", UID: "job-uid", ResourceVersion: "1"}, Pod: KubernetesResourceRef{Namespace: "ns", Name: "pod", UID: "pod-uid", ResourceVersion: "2"}, PodScheduled: true, PodNodeName: "node-a"}
	makePod := func() kubeObject {
		var p kubeObject
		p.Metadata = kubeMeta{Namespace: "ns", Name: "pod", UID: "pod-uid", ResourceVersion: "2", Labels: map[string]string{"batch.kubernetes.io/controller-uid": "job-uid"}, OwnerReferences: []kubeOwner{{APIVersion: "batch/v1", Kind: "Job", UID: "job-uid", Controller: true}}}
		p.Spec.NodeName = "node-a"
		p.Status.Conditions = []kubeCondition{{Type: "PodScheduled", Status: "True"}}
		p.Status.Phase = "Running"
		return p
	}
	for _, tt := range []struct {
		name   string
		change func(*kubeObject)
		want   string
	}{
		{"running", func(*kubeObject) {}, "POD_RUNNING"},
		{"pending", func(p *kubeObject) { p.Status.Phase = "Pending" }, "POD_PLACED"},
		{"pod completed not Job confirmation", func(p *kubeObject) { p.Status.Phase = "Succeeded" }, "POD_PLACED"},
		{"wrong owner", func(p *kubeObject) { p.Metadata.OwnerReferences[0].UID = "foreign" }, "UNKNOWN"},
		{"different revision", func(p *kubeObject) { p.Metadata.ResourceVersion = "3" }, "UNKNOWN"},
		{"deleting", func(p *kubeObject) { p.Metadata.DeletionTimestamp = "now" }, "UNKNOWN"},
		{"different node", func(p *kubeObject) { p.Spec.NodeName = "node-other" }, "UNKNOWN"},
		{"not scheduled", func(p *kubeObject) { p.Status.Conditions[0].Status = "False" }, "UNKNOWN"},
	} {
		p := makePod()
		tt.change(&p)
		got, err := nativePlacedPodState(e, kubeObjectList{Items: []kubeObject{p}})
		if got != tt.want || (err != nil) != (tt.want == "UNKNOWN") {
			t.Fatalf("%s got=%s err=%v", tt.name, got, err)
		}
	}
}
