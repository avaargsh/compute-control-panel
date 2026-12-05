package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// ErrInvalidPluginOnlyObservation deliberately hides external object details.
var ErrInvalidPluginOnlyObservation = errors.New("unproven plugin-only Job observation")

// The supported contract is one independently configured extended-resource
// class, regular-container requests only, and at most 16 direct-owned Pods.
const maxJobPluginMembers = 16
const maxPluginReferencesPerPod = 128

type JobPluginContainerDemand struct {
	Container  string
	References int // desired reference count, not physical device count
}

type JobPluginMember struct {
	Pod      KubernetesResourceRef
	NodeName string
	Demand   []JobPluginContainerDemand
}

// JobPluginRoster is the current extant directly owned Pod roster. Neither a
// Job template nor the absence of DRA fields proves driver identity, physical
// allocation, readiness, future replica coverage or release.
type JobPluginRoster struct {
	Job                                  KubernetesResourceRef
	PodListResourceVersion, ResourceName string
	Members                              []JobPluginMember
}

type pluginRosterResources struct {
	Claims   []json.RawMessage `json:"claims"`
	Requests map[string]string `json:"requests"`
	Limits   map[string]string `json:"limits"`
}

type pluginRosterContainer struct {
	Name      string                `json:"name"`
	Resources pluginRosterResources `json:"resources"`
}

type pluginRosterSpec struct {
	NodeName            string                  `json:"nodeName"`
	ResourceClaims      []json.RawMessage       `json:"resourceClaims"`
	Resources           pluginRosterResources   `json:"resources"`
	Containers          []pluginRosterContainer `json:"containers"`
	InitContainers      []pluginRosterContainer `json:"initContainers"`
	EphemeralContainers []pluginRosterContainer `json:"ephemeralContainers"`
}

type pluginRosterContainerStatus struct {
	Resources                pluginRosterResources `json:"resources"`
	AllocatedResourcesStatus []struct {
		Name string `json:"name"`
	} `json:"allocatedResourcesStatus"`
}

type pluginRosterPod struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   draDeviceReadMeta `json:"metadata"`
	Spec       pluginRosterSpec  `json:"spec"`
	Status     struct {
		ResourceClaimStatuses                []json.RawMessage             `json:"resourceClaimStatuses"`
		ExtendedResourceClaimStatus          *json.RawMessage              `json:"extendedResourceClaimStatus"`
		NodeAllocatableResourceClaimStatuses []json.RawMessage             `json:"nodeAllocatableResourceClaimStatuses"`
		Resources                            pluginRosterResources         `json:"resources"`
		ContainerStatuses                    []pluginRosterContainerStatus `json:"containerStatuses"`
		InitContainerStatuses                []pluginRosterContainerStatus `json:"initContainerStatuses"`
		EphemeralContainerStatuses           []pluginRosterContainerStatus `json:"ephemeralContainerStatuses"`
	} `json:"status"`
}

type pluginRosterJob struct {
	jobDRAIdentity
	Spec struct {
		Template struct {
			Spec pluginRosterSpec `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
}

type pluginRosterList struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   kubeMeta          `json:"metadata"`
	Items      []pluginRosterPod `json:"items"`
}

// Narrow DNS-label subset of Kubernetes extended resource names. The class
// is explicit configuration, not discovered by inspecting GPU-like strings.
func validPluginRosterResource(name string) bool {
	prefix, suffix, ok := strings.Cut(name, "/")
	return ok && validResourceSliceName(prefix) && validKubeName(suffix) &&
		prefix != "kubernetes.io" && !strings.HasSuffix(prefix, ".kubernetes.io") &&
		len(name) <= 253
}

func pluginRosterResourcesSupported(res pluginRosterResources, allowed string) bool {
	if len(res.Claims) != 0 {
		return false
	}
	for _, resources := range []map[string]string{res.Requests, res.Limits} {
		for name := range resources {
			if strings.Contains(name, "/") && (allowed == "" || name != allowed) {
				return false
			}
		}
	}
	return true
}

// The API normally defaults requests to limits; accepting a missing request
// with an explicit positive canonical integer limit is safe for this narrow
// specification check. No quantity conversion, fractional/MIG or capacity
// claim is implied. GPU init/ephemeral/pod-level resources are unsupported.
func pluginRosterDemand(spec pluginRosterSpec, name string) ([]JobPluginContainerDemand, bool) {
	if len(spec.ResourceClaims) != 0 || !pluginRosterResourcesSupported(spec.Resources, "") ||
		len(spec.Containers) == 0 || len(spec.Containers)+len(spec.InitContainers)+len(spec.EphemeralContainers) > 128 {
		return nil, false
	}
	seen := map[string]bool{}
	var out []JobPluginContainerDemand
	total := 0
	for _, group := range []struct {
		containers []pluginRosterContainer
		regular    bool
	}{
		{spec.Containers, true}, {spec.InitContainers, false}, {spec.EphemeralContainers, false},
	} {
		for _, c := range group.containers {
			allowed := ""
			if group.regular {
				allowed = name
			}
			if !validKubeName(c.Name) || seen[c.Name] || !pluginRosterResourcesSupported(c.Resources, allowed) {
				return nil, false
			}
			seen[c.Name] = true
			if !group.regular {
				continue
			}
			limit, hasLimit := c.Resources.Limits[name]
			request, hasRequest := c.Resources.Requests[name]
			if !hasLimit && !hasRequest {
				continue
			}
			n, err := strconv.Atoi(limit)
			if !hasLimit || err != nil || n <= 0 || strconv.Itoa(n) != limit || n > maxPluginReferencesPerPod-total ||
				(hasRequest && request != limit) {
				return nil, false
			}
			total += n
			out = append(out, JobPluginContainerDemand{Container: c.Name, References: n})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Container < out[j].Container })
	return out, len(out) > 0
}

func (p pluginRosterPod) hasDRAStatus() bool {
	if len(p.Status.ResourceClaimStatuses) != 0 || p.Status.ExtendedResourceClaimStatus != nil ||
		len(p.Status.NodeAllocatableResourceClaimStatuses) != 0 || !pluginRosterResourcesSupported(p.Status.Resources, "") {
		return true
	}
	for _, group := range [][]pluginRosterContainerStatus{p.Status.ContainerStatuses, p.Status.InitContainerStatuses, p.Status.EphemeralContainerStatuses} {
		for _, c := range group {
			if len(c.Resources.Claims) != 0 {
				return true
			}
			for _, r := range c.AllocatedResourcesStatus {
				if strings.HasPrefix(r.Name, "claim:") {
					return true
				}
			}
		}
	}
	return false
}

func assessJobPluginRoster(q KubernetesJobQuery, resourceName string, job pluginRosterJob, list pluginRosterList) (JobPluginRoster, error) {
	fail := func() (JobPluginRoster, error) { return JobPluginRoster{}, ErrInvalidPluginOnlyObservation }
	if q.validate() != nil || !validPluginRosterResource(resourceName) || !job.matches(q) ||
		list.APIVersion != "v1" || list.Kind != "PodList" || list.Items == nil || list.Metadata.Continue != "" ||
		!validDRAIdentity(list.Metadata.ResourceVersion) || len(list.Items) > 1024 {
		return fail()
	}
	want, ok := pluginRosterDemand(job.Spec.Template.Spec, resourceName)
	if !ok {
		return fail()
	}
	out := JobPluginRoster{Job: refFromKube(job.Metadata.kubeMeta), PodListResourceVersion: list.Metadata.ResourceVersion, ResourceName: resourceName}
	names, uids := map[string]bool{}, map[string]bool{}
	for _, p := range list.Items {
		m := p.Metadata
		ref := refFromKube(m.kubeMeta)
		if !validKubernetesRef(ref) || ref.Namespace != q.Namespace || !validResourceSliceName(ref.Name) ||
			!validDRAIdentity(ref.UID) || !validDRAIdentity(ref.ResourceVersion) || names[ref.Name] || uids[ref.UID] ||
			(p.APIVersion != "" && p.APIVersion != "v1") || (p.Kind != "" && p.Kind != "Pod") {
			return fail()
		}
		names[ref.Name], uids[ref.UID] = true, true
		owned := isControlledBy(m.kubeMeta, q.ExpectedJobUID)
		referencesJob, controllers := 0, 0
		for _, o := range m.OwnerReferences {
			if o.UID == q.ExpectedJobUID {
				referencesJob++
			}
			if o.Controller {
				controllers++
			}
		}
		label := m.Labels["batch.kubernetes.io/controller-uid"]
		if !owned {
			if referencesJob != 0 || label == q.ExpectedJobUID {
				return fail()
			}
			continue
		}
		// DRA can satisfy extended resources without spec.resourceClaims.
		// Reject explicit/generated claims, including newer status forms.
		if referencesJob != 1 || controllers != 1 || (label != "" && label != q.ExpectedJobUID) ||
			m.DeletionTimestamp != nil || len(out.Members) == maxJobPluginMembers || !validResourceSliceName(p.Spec.NodeName) ||
			p.hasDRAStatus() {
			return fail()
		}
		demand, ok := pluginRosterDemand(p.Spec, resourceName)
		if !ok || !reflect.DeepEqual(demand, want) {
			return fail()
		}
		out.Members = append(out.Members, JobPluginMember{Pod: ref, NodeName: p.Spec.NodeName, Demand: demand})
	}
	if len(out.Members) == 0 {
		return fail()
	}
	sort.Slice(out.Members, func(i, j int) bool { return out.Members[i].Pod.UID < out.Members[j].Pod.UID })
	return out, nil
}

// ReadJobPluginRoster reads Job/full unfiltered namespace Pod LIST/Job. A
// malformed, mixed or incomplete direct-owned roster fails closed rather
// than silently omitting unsupported Pods. No new roles or writes.
func (r *KubernetesObservationReader) ReadJobPluginRoster(ctx context.Context, q KubernetesJobQuery, resourceName string) (JobPluginRoster, error) {
	fail := func() (JobPluginRoster, error) { return JobPluginRoster{}, ErrInvalidPluginOnlyObservation }
	if r == nil || ctx == nil || ctx.Err() != nil || q.validate() != nil || !validPluginRosterResource(resourceName) {
		return fail()
	}
	path := fmt.Sprintf("/apis/batch/v1/namespaces/%s/jobs/%s", q.Namespace, q.JobName)
	var first, after pluginRosterJob
	var list pluginRosterList
	if r.read(ctx, path, &first) != nil || !first.matches(q) ||
		r.read(ctx, fmt.Sprintf("/api/v1/namespaces/%s/pods", q.Namespace), &list) != nil {
		return fail()
	}
	out, err := assessJobPluginRoster(q, resourceName, first, list)
	if err != nil || r.read(ctx, path, &after) != nil || !reflect.DeepEqual(first, after) || ctx.Err() != nil {
		return fail()
	}
	return out, nil
}
