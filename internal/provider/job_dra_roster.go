package provider

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strconv"
)

// JobDRAClaimMember identifies one current directly owned Pod with exactly
// one controller-generated Claim. Claim UID and devices still require the
// existing independent Claim/ResourceSlice reader.
type JobDRAClaimMember struct {
	Pod                                                KubernetesResourceRef
	NodeName, ClaimName, ClaimAlias, ClaimTemplateName string
}

// JobDRAClaimRoster is the bounded current namespace LIST projection for a
// pinned batch/v1 Job, NOT a historical list, future replica count, device
// inventory, preparation or release proof.
type JobDRAClaimRoster struct {
	Job                    KubernetesResourceRef
	PodListResourceVersion string
	Members                []JobDRAClaimMember
}

const MaxJobDRAClaimMembers = 16

type jobDRAIdentity struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   draDeviceReadMeta `json:"metadata"`
}

type jobDRAPodList struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   kubeMeta          `json:"metadata"`
	Items      []draDeviceSetPod `json:"items"`
}

func (j jobDRAIdentity) matches(q KubernetesJobQuery) bool {
	m := j.Metadata
	return j.APIVersion == "batch/v1" && j.Kind == "Job" && m.DeletionTimestamp == nil &&
		validKubernetesRef(refFromKube(m.kubeMeta)) && m.Namespace == q.Namespace && m.Name == q.JobName &&
		m.UID == q.ExpectedJobUID && m.Annotations[kueueAnnotationTenantID] == q.TenantID &&
		m.Annotations[kueueAnnotationWorkloadID] == q.WorkloadID &&
		m.Annotations[kueueAnnotationDesiredGeneration] == strconv.FormatUint(q.DesiredGeneration, 10)
}

func assessJobDRAClaimRoster(q KubernetesJobQuery, job jobDRAIdentity, list jobDRAPodList) (JobDRAClaimRoster, error) {
	fail := func() (JobDRAClaimRoster, error) { return JobDRAClaimRoster{}, ErrInvalidDRAObservation }
	if q.validate() != nil || !job.matches(q) || list.APIVersion != "v1" || list.Kind != "PodList" ||
		list.Items == nil || list.Metadata.Continue != "" || !validDRAIdentity(list.Metadata.ResourceVersion) || len(list.Items) > 1024 {
		return fail()
	}
	out := JobDRAClaimRoster{Job: refFromKube(job.Metadata.kubeMeta), PodListResourceVersion: list.Metadata.ResourceVersion}
	names, uids, claims := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, pod := range list.Items {
		m := pod.Metadata
		ref := refFromKube(m.kubeMeta)
		if !validKubernetesRef(ref) || ref.Namespace != q.Namespace || !validResourceSliceName(ref.Name) ||
			!validDRAIdentity(ref.UID) || !validDRAIdentity(ref.ResourceVersion) || names[ref.Name] || uids[ref.UID] ||
			(pod.APIVersion != "" && pod.APIVersion != "v1") || (pod.Kind != "" && pod.Kind != "Pod") {
			return fail()
		}
		names[ref.Name], uids[ref.UID] = true, true
		// Do not rely on label filtering: a directly owned Pod can lose
		// the controller-uid label. A conflicting label/owner is rejected.
		owned, referencesJob := isControlledBy(m.kubeMeta, q.ExpectedJobUID), false
		for _, o := range m.OwnerReferences {
			referencesJob = referencesJob || o.UID == q.ExpectedJobUID
		}
		label := m.Labels["batch.kubernetes.io/controller-uid"]
		if !owned {
			if referencesJob || label == q.ExpectedJobUID {
				return fail()
			}
			continue
		}
		if (label != "" && label != q.ExpectedJobUID) || len(out.Members) == MaxJobDRAClaimMembers ||
			len(pod.Spec.ResourceClaims) != 1 || len(pod.Status.ResourceClaimStatuses) != 1 ||
			!validResourceSliceName(pod.Spec.NodeName) {
			return fail()
		}
		c, status := pod.Spec.ResourceClaims[0], pod.Status.ResourceClaimStatuses[0]
		if !validKubeName(c.Name) || !validKubeName(c.ResourceClaimTemplateName) || !validKubeName(status.ResourceClaimName) ||
			claims[status.ResourceClaimName] {
			return fail()
		}
		// LIST items may omit TypeMeta. The enclosing PodList has
		// already been validated, and conflicting TypeMeta was rejected.
		pod.APIVersion, pod.Kind = "v1", "Pod"
		query := DRAPodClaimQuery{Claim: DRAClaimQuery{Namespace: q.Namespace, PodName: ref.Name, ExpectedPodUID: ref.UID, ClaimName: status.ResourceClaimName},
			ExpectedJobUID: q.ExpectedJobUID, ExpectedNodeName: pod.Spec.NodeName, PodClaimAlias: c.Name, ClaimTemplateName: c.ResourceClaimTemplateName}
		if _, ok := pod.consumer(query); !ok {
			return fail()
		}
		claims[status.ResourceClaimName] = true
		out.Members = append(out.Members, JobDRAClaimMember{Pod: ref, NodeName: pod.Spec.NodeName, ClaimName: status.ResourceClaimName, ClaimAlias: c.Name, ClaimTemplateName: c.ResourceClaimTemplateName})
	}
	if len(out.Members) == 0 {
		return fail()
	}
	sort.Slice(out.Members, func(i, j int) bool { return out.Members[i].Pod.UID < out.Members[j].Pod.UID })
	return out, nil
}

// ReadJobDRAClaimRoster performs a GET-only Job/complete namespace LIST/Job
// read. No pagination, unknown/mixed direct-owned Pod or ambiguous Claim
// is silently omitted. The caller must bracket all per-Claim observations
// by independent roster reads on the same pinned cluster. The snapshot is
// current extant Pods only, not future/historical or whole-Allocation truth.
func (r *KubernetesObservationReader) ReadJobDRAClaimRoster(ctx context.Context, q KubernetesJobQuery) (JobDRAClaimRoster, error) {
	fail := func() (JobDRAClaimRoster, error) { return JobDRAClaimRoster{}, ErrInvalidDRAObservation }
	if r == nil || ctx == nil || ctx.Err() != nil || q.validate() != nil {
		return fail()
	}
	path := fmt.Sprintf("/apis/batch/v1/namespaces/%s/jobs/%s", q.Namespace, q.JobName)
	var first, after jobDRAIdentity
	var list jobDRAPodList
	if r.read(ctx, path, &first) != nil || !first.matches(q) ||
		r.read(ctx, fmt.Sprintf("/api/v1/namespaces/%s/pods", q.Namespace), &list) != nil {
		return fail()
	}
	out, err := assessJobDRAClaimRoster(q, first, list)
	if err != nil || r.read(ctx, path, &after) != nil || !reflect.DeepEqual(first, after) || ctx.Err() != nil {
		return fail()
	}
	return out, nil
}
