package provider

import (
	"context"
	"fmt"
	"strings"
)

// KueueQueueBindingQuery comes from an already-authorized queue mapping,
// not an untrusted tenant request. Until a server-owned QuotaBinding resolves
// its UID fences, this reader remains a structural, non-production proof.
type KueueQueueBindingQuery struct {
	Job              KubernetesJobQuery
	LocalQueueName   string
	LocalQueueUID    string
	ClusterQueueName string
	ClusterQueueUID  string
}

// KueueQueueBindingEvidence proves the observed Kueue routing object chain,
// not GPU allocation, tenant policy enforcement, quota-release finality or
// the authority to mark an Allocation READY/RELEASED.
type KueueQueueBindingEvidence struct {
	Job          KueueJobEvidence
	Stage        KueueObservationStage
	LocalQueue   KubernetesResourceRef
	ClusterQueue KubernetesResourceRef
}

type kueueQueueObject struct {
	APIVersion string   `json:"apiVersion"`
	Kind       string   `json:"kind"`
	Metadata   kubeMeta `json:"metadata"`
	Spec       struct {
		QueueName      string `json:"queueName"`
		ClusterQueue   string `json:"clusterQueue"`
		ResourceGroups []struct {
			CoveredResources []string `json:"coveredResources"`
			Flavors          []struct {
				Name string `json:"name"`
			} `json:"flavors"`
		} `json:"resourceGroups"`
	} `json:"spec"`
}

func validPinnedQueueUID(uid string) bool {
	return uid != "" && uid == strings.TrimSpace(uid) && !strings.ContainsAny(uid, "/\\ \t\r\n\x00")
}

func (q KueueQueueBindingQuery) validate() error {
	if q.Job.validate() != nil || !validKubeName(q.LocalQueueName) ||
		!validKubeName(q.ClusterQueueName) || !validPinnedQueueUID(q.LocalQueueUID) ||
		!validPinnedQueueUID(q.ClusterQueueUID) {
		return ErrInvalidKueueObservation
	}
	return nil
}

func sameKueueObjectIdentity(a, b kubeMeta) bool {
	return a.Namespace == b.Namespace && a.Name == b.Name &&
		a.UID == b.UID && a.ResourceVersion == b.ResourceVersion
}

// ObserveQueueBinding resolves one immutable Job -> Kueue Workload ->
// LocalQueue -> ClusterQueue path. Reads are not a Kubernetes transaction:
// all observed queue objects are re-GETed and must remain on the same UID/RV.
// A stale, missing, untrusted, or conflicting source returns zero evidence.
// This optional observer is intentionally not wired into Allocation state.
func (r *KubernetesObservationReader) ObserveQueueBinding(
	ctx context.Context, q KueueQueueBindingQuery,
) (KueueQueueBindingEvidence, error) {
	reject := func() (KueueQueueBindingEvidence, error) {
		return KueueQueueBindingEvidence{}, ErrInvalidKueueObservation
	}
	if r == nil || r.kueueAPIVersion != KueueAPIV1Beta1 {
		return reject()
	}
	return r.observeQueueBinding(ctx, q)
}

func (r *KubernetesObservationReader) observeQueueBinding(
	ctx context.Context, q KueueQueueBindingQuery,
) (KueueQueueBindingEvidence, error) {
	reject := func() (KueueQueueBindingEvidence, error) {
		return KueueQueueBindingEvidence{}, ErrInvalidKueueObservation
	}
	if r == nil || q.validate() != nil {
		return reject()
	}
	jobEvidence, stage, err := r.ObserveJob(ctx, q.Job)
	if err != nil || !validKubernetesRef(jobEvidence.KueueWorkload) {
		return reject()
	}
	if jobEvidence.KueueQuotaReserved && jobEvidence.KueueClusterQueue != q.ClusterQueueName {
		return reject()
	}

	workloadPath := fmt.Sprintf("/apis/kueue.x-k8s.io/%s/namespaces/%s/workloads/%s",
		r.kueueAPIVersion, q.Job.Namespace, jobEvidence.KueueWorkload.Name)
	localPath := fmt.Sprintf("/apis/kueue.x-k8s.io/%s/namespaces/%s/localqueues/%s",
		r.kueueAPIVersion, q.Job.Namespace, q.LocalQueueName)
	clusterPath := fmt.Sprintf("/apis/kueue.x-k8s.io/%s/clusterqueues/%s", r.kueueAPIVersion, q.ClusterQueueName)

	var wl, local, cluster kueueQueueObject
	if r.read(ctx, workloadPath, &wl) != nil || r.read(ctx, localPath, &local) != nil ||
		r.read(ctx, clusterPath, &cluster) != nil ||
		!r.validKueueCandidateObjectType(wl.APIVersion, wl.Kind, "Workload") ||
		!r.validKueueCandidateObjectType(local.APIVersion, local.Kind, "LocalQueue") ||
		!r.validKueueCandidateObjectType(cluster.APIVersion, cluster.Kind, "ClusterQueue") {
		return reject()
	}
	if !sameKueueObjectIdentity(wl.Metadata, kubeMeta{
		Namespace:       jobEvidence.KueueWorkload.Namespace,
		Name:            jobEvidence.KueueWorkload.Name,
		UID:             jobEvidence.KueueWorkload.UID,
		ResourceVersion: jobEvidence.KueueWorkload.ResourceVersion,
	}) || wl.Spec.QueueName != q.LocalQueueName {
		return reject()
	}
	localRef, clusterRef, err := validateKueueQueuePair(q.Job.Namespace, q.LocalQueueName, q.LocalQueueUID, q.ClusterQueueName, q.ClusterQueueUID, local, cluster)
	if err != nil {
		return reject()
	}
	// Re-list exact resources to fence name reuse, altered queue mappings, or
	// a Workload changing admission while the dependent queues are observed.
	var wlAgain, localAgain, clusterAgain kueueQueueObject
	if r.read(ctx, workloadPath, &wlAgain) != nil ||
		r.read(ctx, localPath, &localAgain) != nil ||
		r.read(ctx, clusterPath, &clusterAgain) != nil ||
		!r.validKueueCandidateObjectType(wlAgain.APIVersion, wlAgain.Kind, "Workload") ||
		!r.validKueueCandidateObjectType(localAgain.APIVersion, localAgain.Kind, "LocalQueue") ||
		!r.validKueueCandidateObjectType(clusterAgain.APIVersion, clusterAgain.Kind, "ClusterQueue") {
		return reject()
	}
	if !sameKueueObjectIdentity(wl.Metadata, wlAgain.Metadata) ||
		!sameKueueObjectIdentity(local.Metadata, localAgain.Metadata) ||
		!sameKueueObjectIdentity(cluster.Metadata, clusterAgain.Metadata) ||
		wlAgain.Spec.QueueName != q.LocalQueueName ||
		localAgain.Spec.ClusterQueue != q.ClusterQueueName {
		return reject()
	}
	// Confirm the pinned Job has not been replaced after queue reads.
	var jobAgain kubeObject
	jobPath := fmt.Sprintf("/apis/batch/v1/namespaces/%s/jobs/%s",
		q.Job.Namespace, q.Job.JobName)
	if r.read(ctx, jobPath, &jobAgain) != nil ||
		!sameKueueObjectIdentity(jobAgain.Metadata, kubeMeta{
			Namespace: jobEvidence.Job.Namespace, Name: jobEvidence.Job.Name,
			UID: jobEvidence.Job.UID, ResourceVersion: jobEvidence.Job.ResourceVersion,
		}) {
		return reject()
	}
	return KueueQueueBindingEvidence{
		Job: jobEvidence, Stage: stage, LocalQueue: localRef, ClusterQueue: clusterRef,
	}, nil
}

// validateKueueQueuePair is the existing UID/name/namespace mapping predicate,
// shared by the post-Job observer and the unmounted pre-Job route observation.
func validateKueueQueuePair(namespace, localName, localUID, clusterName, clusterUID string, local, cluster kueueQueueObject) (KubernetesResourceRef, KubernetesResourceRef, error) {
	localRef := refFromKube(local.Metadata)
	if !validKubernetesRef(localRef) || localRef.Namespace != namespace ||
		localRef.Name != localName || localRef.UID != localUID ||
		local.Spec.ClusterQueue != clusterName {
		return KubernetesResourceRef{}, KubernetesResourceRef{}, ErrInvalidKueueObservation
	}
	clusterRef := refFromKube(cluster.Metadata)
	if clusterRef.Namespace != "" || clusterRef.Name != clusterName ||
		clusterRef.UID != clusterUID || clusterRef.ResourceVersion == "" ||
		clusterRef.ResourceVersion != strings.TrimSpace(clusterRef.ResourceVersion) ||
		strings.ContainsRune(clusterRef.ResourceVersion, 0) {
		return KubernetesResourceRef{}, KubernetesResourceRef{}, ErrInvalidKueueObservation
	}
	return localRef, clusterRef, nil
}
