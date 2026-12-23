package provider

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
)

var ErrJobPreviewUnavailable = errors.New("explicit Job preview unavailable")

// JobPreviewPolicy is independently configured by a trusted administrator.
// This deliberately narrow preview does not provision the policy, authorize
// execution or assert that the declared resource name maps to real hardware.
// No caller-supplied Kubernetes fields or image are accepted.
type JobPreviewPolicy struct {
	TenantID, ProjectID, PoolID, ProviderID string
	Image                                   string // immutable administrator-pinned digest
	Route                                   KueueQueueRoutePin
	Accelerator                             *JobPreviewAcceleratorMapping
}

type JobPreviewAcceleratorMapping struct {
	Vendor, Model, ResourceName string
}

// RenderExplicitJobPreviewCandidate has no API client, lease or dispatch
// path. req and intent must be independently verified from the same durable
// CREATE record. The administrator policy and observed route are inputs to
// an inert preview only; effect authorization and actual quota fit are
// deliberately outside this function.
func RenderExplicitJobPreviewCandidate(req Request, intent workloadintent.WorkloadCreateRequest, poolID string, policy JobPreviewPolicy, route KueueQueueRouteObservation) ([]byte, error) {
	deny := func() ([]byte, error) { return nil, ErrJobPreviewUnavailable }
	if req.Validate() != nil || req.Kind != operation.Create || req.DesiredGeneration != 1 || req.TargetResourceID != "" || req.TargetResourceUID != "" ||
		workloadintent.ValidateCreate(intent) != nil || intent.Authorization != nil || intent.ComputeProfileRef != nil || intent.Resources == nil ||
		intent.Constraints != nil || intent.Resources.Storage != nil ||
		req.TenantID != policy.TenantID || intent.ProjectID != policy.ProjectID || req.ProviderID != policy.ProviderID ||
		poolID == "" || poolID != policy.PoolID || !policy.Route.valid() || !previewImagePinned(policy.Image) ||
		!previewRouteMatches(policy.Route, route) {
		return deny()
	}
	r := intent.Resources
	cpu, ok := previewCPU(r.CPU)
	if !ok {
		return deny()
	}
	mem, ok := previewMemory(r.Memory)
	if !ok {
		return deny()
	}
	res := map[string]string{"cpu": cpu, "memory": mem}
	limits := map[string]string{}
	// The v0.1 preview accepts one exact integer extended device-plugin
	// resource class, not DRA, mixed models, aliases or guessed GPU labels.
	if len(r.Accelerators) > 1 {
		return deny()
	}
	if len(r.Accelerators) == 1 {
		a := r.Accelerators[0]
		m := policy.Accelerator
		if m == nil || a.Vendor != m.Vendor || a.Model != m.Model || !validPluginRosterResource(m.ResourceName) || a.Count <= 0 || int64(a.Count) > math.MaxInt32 {
			return deny()
		}
		n := strconv.Itoa(a.Count)
		res[m.ResourceName], limits[m.ResourceName] = n, n
	}
	job := kueueBatchJob{
		APIVersion: "batch/v1", Kind: "Job",
		Metadata: kueueBatchJobMeta{
			Name: kueueCreateJobName(req.TenantID, req.OperationID), Namespace: policy.Route.Namespace,
			Annotations: kueueJobAnnotations(req),
			Labels:      map[string]string{"kueue.x-k8s.io/queue-name": policy.Route.LocalQueueName},
		},
		Spec: kueueBatchJobSpec{Suspend: true, Parallelism: 1, Completions: 1,
			Template: kueueBatchPodTemplate{Spec: kueueBatchPodSpec{RestartPolicy: "Never", Containers: []kueueBatchContainer{
				{Name: "ccp-preview", Image: policy.Image, Resources: &kueueBatchResources{Requests: res, Limits: limits}},
			}}}},
	}
	body, err := json.Marshal(job)
	if err != nil {
		return deny()
	}
	return body, nil
}

// Only an explicit registry image digest is emitted. The Kubernetes API
// validates image syntax; this also rejects mutable tags as authority.
func previewImagePinned(image string) bool {
	name, digest, ok := strings.Cut(image, "@")
	return ok && len(name) > 0 && len(name) <= 256 && !strings.ContainsAny(name, " \t\r\n\x00@") &&
		strings.Contains(name, "/") && workloadintent.ValidDigest(digest)
}

func previewRouteMatches(p KueueQueueRoutePin, r KueueQueueRouteObservation) bool {
	if r.APIVersion != "kueue.x-k8s.io/v1beta2" || r.ReadStartedAt.IsZero() || r.ReadCompletedAt.Before(r.ReadStartedAt) {
		return false
	}
	for _, v := range []struct {
		got                  KubernetesResourceRef
		name, namespace, uid string
	}{
		{r.ClusterAnchor, "kube-system", "", p.ClusterNamespaceUID},
		{r.Namespace, p.Namespace, "", p.NamespaceUID},
		{r.LocalQueue, p.LocalQueueName, p.Namespace, p.LocalQueueUID},
		{r.ClusterQueue, p.ClusterQueueName, "", p.ClusterQueueUID},
		{r.ResourceFlavor, p.FlavorName, "", p.FlavorUID},
	} {
		if v.got.Name != v.name || v.got.Namespace != v.namespace || v.got.UID != v.uid || !validPinnedQueueUID(v.got.ResourceVersion) {
			return false
		}
	}
	return true
}

// Bounded exact decimal core quantities; reject sub-millicore precision
// rather than allow kube-apiserver to round. No floating point arithmetic.
func previewCPU(v string) (string, bool) {
	if len(v) == 0 || len(v) > 16 {
		return "", false
	}
	whole, frac, has := strings.Cut(v, ".")
	if !previewDigits(whole) || len(whole) > 7 || (has && (!previewDigits(frac) || len(frac) > 3)) {
		return "", false
	}
	n, e := strconv.ParseInt(whole, 10, 64)
	if e != nil || n > math.MaxInt32/1000 {
		return "", false
	}
	n *= 1000
	if has {
		f, e := strconv.ParseInt(frac+strings.Repeat("0", 3-len(frac)), 10, 64)
		if e != nil {
			return "", false
		}
		n += f
	}
	if n <= 0 || n > math.MaxInt32 {
		return "", false
	}
	return strconv.FormatInt(n, 10) + "m", true
}

// Whole binary memory only, with overflow check. This deliberately rejects
// ambiguous/unitless, fractional and unsupported v1 preview spellings.
func previewMemory(v string) (string, bool) {
	if len(v) < 3 || len(v) > 22 {
		return "", false
	}
	nstr, unit := v[:len(v)-2], v[len(v)-2:]
	if !previewDigits(nstr) {
		return "", false
	}
	n, e := strconv.ParseInt(nstr, 10, 64)
	if e != nil || n <= 0 {
		return "", false
	}
	var factor int64
	switch unit {
	case "Ki":
		factor = 1 << 10
	case "Mi":
		factor = 1 << 20
	case "Gi":
		factor = 1 << 30
	case "Ti":
		factor = 1 << 40
	default:
		return "", false
	}
	if n > math.MaxInt64/factor {
		return "", false
	}
	return strconv.FormatInt(n, 10) + unit, true
}
func previewDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
