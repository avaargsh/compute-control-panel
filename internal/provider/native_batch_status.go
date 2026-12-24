package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// NativeWorkloadObservation is an explicitly bounded user-facing status, not
// a new operation, Allocation state, permit, device claim or quota release.
// The source distinguishes a journal fact from a fresh Kubernetes observation.
type NativeWorkloadObservation struct {
	State      string `json:"state"`
	Source     string `json:"source"`
	ObservedAt string `json:"observed_at,omitempty"`
}

// Valid protects the public projection from arbitrary status strings or
// accidental leakage of provider payloads. Only Kubernetes facts carry
// an observation timestamp; a journal status is not a live cluster read.
func (o NativeWorkloadObservation) Valid() bool {
	switch o.Source {
	case "UNKNOWN":
		return o.State == "UNKNOWN" && o.ObservedAt == ""
	case "JOURNAL":
		return o.ObservedAt == "" && (o.State == "CREATE_UNCONFIRMED" || o.State == "DELETE_UNCONFIRMED" || o.State == "JOB_DELETION_CONFIRMED")
	case "KUBERNETES":
		if _, err := time.Parse(time.RFC3339Nano, o.ObservedAt); err != nil || !strings.HasSuffix(o.ObservedAt, "Z") {
			return false
		}
		switch o.State {
		case "JOB_SUCCEEDED", "JOB_FAILED", "KUEUE_EVICTED", "POD_PLACED", "POD_RUNNING", "KUEUE_ADMITTED", "KUEUE_ADMITTED_PENDING_START", "WAITING_FOR_QUOTA", "KUEUE_ADMISSION_PENDING", "JOB_SUSPENDED":
			return true
		}
	}
	return false
}

func UnknownNativeWorkloadObservation() NativeWorkloadObservation {
	return NativeWorkloadObservation{State: "UNKNOWN", Source: "UNKNOWN"}
}

// NativeJobStatus is read-only. It reuses the exact CREATE pin, current
// bounded class/route, complete Job verification and existing collector.
// Sequential resource reads are not an atomic cluster snapshot.
func (a *KueueJobAdapter) NativeJobStatus(ctx context.Context, req Request) (NativeWorkloadObservation, error) {
	deny := func() (NativeWorkloadObservation, error) {
		return UnknownNativeWorkloadObservation(), ErrInvalidKueueObservation
	}
	if a == nil || a.boundedBatch == nil || a.verifyBatchRoute(ctx) != nil {
		return deny()
	}
	collected, err := a.CollectCreate(ctx, req)
	if err != nil {
		return deny()
	}
	e := collected.Evidence
	if e.KueueQuotaReserved && !a.boundedReservationMatches(e) {
		return deny()
	}
	// Re-list the namespace's bounded Workloads and compare the same owned
	// object UID/RV. A missing, replaced, duplicated or changed Workload
	// cannot be reported as a current admission observation.
	var workloads kubeObjectList
	if err := a.reader.readKueueWorkloads(ctx, a.namespace, &workloads); err != nil || workloads.Items == nil || workloads.Metadata.Continue != "" {
		return deny()
	}
	var matches int
	for _, w := range workloads.Items {
		if !isControlledBy(w.Metadata, e.Job.UID) {
			continue
		}
		matches++
		if refFromKube(w.Metadata) != e.KueueWorkload || w.Metadata.DeletionTimestamp != "" {
			return deny()
		}
	}
	if (presentKubernetesRef(e.KueueWorkload) && matches != 1) || (!presentKubernetesRef(e.KueueWorkload) && matches != 0) {
		return deny()
	}

	// This is an additional read of the same exact pinned Job and RV, not
	// a separate status authority. Read native Job terminal conditions here,
	// without altering the shared structural collector's contract.
	code, raw, err := a.exchange(ctx, http.MethodGet, a.jobPath(e.Job.Name), nil)
	var job kubeObject
	if err != nil || code != http.StatusOK || json.Unmarshal(raw, &job) != nil ||
		!a.exactWireJobSpec(raw, job, false) || refFromKube(job.Metadata) != e.Job ||
		job.Metadata.DeletionTimestamp != "" || job.Spec.Suspend == nil {
		return deny()
	}
	if _, bad, err := a.jobConflictReason(req, e.Job.Name, job.Metadata); err != nil || bad {
		return deny()
	}
	complete, err := conditionIsTrue(job.Status.Conditions, "Complete")
	if err != nil {
		return deny()
	}
	failed, err := conditionIsTrue(job.Status.Conditions, "Failed")
	if err != nil || (complete && failed) {
		return deny()
	}
	state := classifyNativeJobStatus(collected, *job.Spec.Suspend, complete, failed)
	if state == "POD_PLACED" {
		// A placed Pod is not necessarily running. Confirm the same
		// Pod UID/RV, owner and node on a second bounded list before
		// projecting the native Kubernetes-reported phase.
		var pods kubeObjectList
		selector := url.QueryEscape("batch.kubernetes.io/controller-uid=" + e.Job.UID)
		if err := a.reader.read(ctx, fmt.Sprintf("/api/v1/namespaces/%s/pods?labelSelector=%s", a.namespace, selector), &pods); err != nil {
			return deny()
		}
		state, err = nativePlacedPodState(e, pods)
		if err != nil || a.verifyBoundedCollection(ctx, req, e.Job.UID, e.Job.ResourceVersion) != nil {
			return deny()
		}
	}

	if state == "UNKNOWN" || ctx.Err() != nil {
		return deny()
	}
	return NativeWorkloadObservation{State: state, Source: "KUBERNETES", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)}, nil
}

func (a *KueueJobAdapter) boundedReservationMatches(e KueueJobEvidence) bool {
	b := a.boundedBatch
	if b == nil || e.KueueClusterQueue != b.route.ClusterQueueName || len(b.job.Spec.Template.Spec.Containers) != 1 || b.job.Spec.Template.Spec.Containers[0].Resources == nil {
		return false
	}
	var assignments []kubePodSetAssignment
	if json.Unmarshal([]byte(e.KueuePodSetAssignmentsJSON), &assignments) != nil || len(assignments) != 1 {
		return false
	}
	p := assignments[0]
	req := b.job.Spec.Template.Spec.Containers[0].Resources.Requests
	if p.Name != "main" || p.Count == nil || *p.Count != 1 || len(p.Flavors) != len(req) || len(p.ResourceUsage) != len(req) {
		return false
	}
	for key, value := range req {
		if p.Flavors[key] != b.route.FlavorName || quantityCanonical(key, p.ResourceUsage[key]) != quantityCanonical(key, value) {
			return false
		}
	}
	return true
}

// This reports only the Kubernetes phase, not device assignment, health,
// container readiness, or an Allocation state.
func nativePlacedPodState(e KueueJobEvidence, pods kubeObjectList) (string, error) {
	if pods.Metadata.Continue != "" || len(pods.Items) != 1 || !e.PodScheduled || e.PodNodeName == "" || !validKubernetesRef(e.Pod) {
		return "UNKNOWN", ErrInvalidKueueObservation
	}
	p := pods.Items[0]
	scheduled, err := conditionIsTrue(p.Status.Conditions, "PodScheduled")
	if err != nil || !scheduled || refFromKube(p.Metadata) != e.Pod || p.Metadata.DeletionTimestamp != "" ||
		p.Metadata.Labels["batch.kubernetes.io/controller-uid"] != e.Job.UID ||
		!isControlledBy(p.Metadata, e.Job.UID) || p.Spec.NodeName != e.PodNodeName {
		return "UNKNOWN", ErrInvalidKueueObservation
	}
	switch p.Status.Phase {
	case "Running":
		return "POD_RUNNING", nil
	case "Pending", "Succeeded", "Failed", "Unknown", "":
		return "POD_PLACED", nil
	default:
		return "UNKNOWN", ErrInvalidKueueObservation
	}
}

func classifyNativeJobStatus(c KueueJobCollection, suspended, complete, failed bool) string {
	e := c.Evidence
	switch {
	case complete && failed:
		return "UNKNOWN"
	case complete:
		return "JOB_SUCCEEDED"
	case failed:
		return "JOB_FAILED"
	case e.KueueEvicted || e.KueuePreempted:
		return "KUEUE_EVICTED"
	case c.Stage == KueuePodPlaced && !suspended:
		return "POD_PLACED"
	case e.KueueAdmitted && e.KueueQuotaReserved && !suspended:
		return "KUEUE_ADMITTED"
	case e.KueueAdmitted && e.KueueQuotaReserved && suspended:
		return "KUEUE_ADMITTED_PENDING_START"
	case suspended && e.KueueQuotaCondition.Status == "False" && e.KueueAdmissionCondition.Status == "False" && e.KueueQuotaCondition.Reason == "WaitingForQuota":
		return "WAITING_FOR_QUOTA"
	case suspended && e.KueueQuotaReserved && !e.KueueAdmitted:
		return "KUEUE_ADMISSION_PENDING"
	case suspended && !e.KueueAdmitted:
		return "JOB_SUSPENDED"
	default:
		return "UNKNOWN"
	}
}
