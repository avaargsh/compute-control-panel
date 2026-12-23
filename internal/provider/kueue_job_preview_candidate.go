package provider

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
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
	// Explicit administrator class labels must match the current pinned
	// ResourceFlavor. No caller-defined selector or topology is accepted.
	FlavorNodeLabels                       map[string]string `json:"FlavorNodeLabels,omitempty"`
	Accelerator                            *JobPreviewAcceleratorMapping
	ClassID, ClassRevision, ServiceAccount string
	MaxCPUMilli, MaxMemoryBytes            int64
	MaxAccelerators, MaxDurationSeconds    int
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
	return renderBoundedBatchJob(req, intent, poolID, policy, route, false)
}

// A historical class is independently pinned by the immutable Provider
// registration. It can reconstruct a previously submitted shape even if
// the old queue no longer exists; it must never authorize a new CREATE.
func renderBoundedBatchJob(req Request, intent workloadintent.WorkloadCreateRequest, poolID string, policy JobPreviewPolicy, route KueueQueueRouteObservation, historical bool) ([]byte, error) {
	deny := func() ([]byte, error) { return nil, ErrJobPreviewUnavailable }
	placement, supported := flavorPlacementLabels(policy.FlavorNodeLabels)
	if req.Validate() != nil || req.Kind != operation.Create || req.DesiredGeneration != 1 || req.TargetResourceID != "" || req.TargetResourceUID != "" ||
		req.TenantID != policy.TenantID || req.ProviderID != policy.ProviderID ||
		poolID == "" || poolID != policy.PoolID ||
		!supported || (!historical && !previewRouteMatches(policy.Route, route, placement)) {
		return deny()
	}
	res, duration, err := boundedBatchDemand(intent, policy)
	if err != nil {
		return deny()
	}
	limits := maps.Clone(res)
	annotations := kueueJobAnnotations(req)
	annotations["compute-control-panel.io/batch-class"] = policy.ClassID
	annotations["compute-control-panel.io/batch-class-revision"] = policy.ClassRevision
	classDigest, err := jobPreviewPolicyDigest(policy)
	if err != nil {
		return deny()
	}
	annotations["compute-control-panel.io/batch-class-digest"] = classDigest
	backoff := 0 // V0.1 does not silently retry an opaque batch effect.
	deadline := int64(duration)
	disabled, enabled := false, true
	job := kueueBatchJob{
		APIVersion: "batch/v1", Kind: "Job",
		Metadata: kueueBatchJobMeta{
			Name: kueueCreateJobName(req.TenantID, req.OperationID), Namespace: policy.Route.Namespace,
			Annotations: annotations,
			Labels:      map[string]string{"kueue.x-k8s.io/queue-name": policy.Route.LocalQueueName},
		},
		Spec: kueueBatchJobSpec{Suspend: true, Parallelism: 1, Completions: 1,
			BackoffLimit: &backoff, ActiveDeadlineSeconds: &deadline,
			Template: kueueBatchPodTemplate{Spec: kueueBatchPodSpec{RestartPolicy: "Never",
				ServiceAccountName: policy.ServiceAccount, AutomountServiceAccountToken: &disabled,
				NodeSelector: maps.Clone(policy.FlavorNodeLabels),
				Containers: []kueueBatchContainer{
					{Name: "ccp-preview", Image: policy.Image, Resources: &kueueBatchResources{Requests: res, Limits: limits},
						SecurityContext: &kueueBatchContainerSecurity{RunAsNonRoot: &enabled, AllowPrivilegeEscalation: &disabled,
							Capabilities: &kueueBatchCapabilities{Drop: []string{"ALL"}}, SeccompProfile: &kueueBatchSeccomp{Type: "RuntimeDefault"}}},
				},
			}}},
	}
	body, err := json.Marshal(job)
	if err != nil {
		return deny()
	}
	return body, nil
}

// The content digest distinguishes changed operator data even if a class
// name and revision are mistakenly reused. It is an observation, not a grant.
func jobPreviewPolicyDigest(p JobPreviewPolicy) (string, error) {
	wire, err := json.Marshal(p)
	if err != nil {
		return "", ErrJobPreviewUnavailable
	}
	sum := sha256.Sum256(wire)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// A trusted class pins the exact image, route, execution identity and hard
// resource/time bounds. CPU-only classes cannot silently become GPU classes.
func validBatchPreviewPolicy(p JobPreviewPolicy) bool {
	if _, ok := flavorPlacementLabels(p.FlavorNodeLabels); !ok {
		return false
	}
	if !validKubeName(p.ClassID) || !validKubeName(p.ClassRevision) || !validKubeName(p.ServiceAccount) ||
		!previewImagePinned(p.Image) || p.MaxCPUMilli <= 0 || p.MaxCPUMilli > math.MaxInt32 ||
		p.MaxMemoryBytes <= 0 || p.MaxDurationSeconds <= 0 || p.MaxDurationSeconds > 86400 {
		return false
	}
	if p.Accelerator == nil {
		return p.MaxAccelerators == 0
	}
	return p.MaxAccelerators > 0 && int64(p.MaxAccelerators) <= math.MaxInt32 &&
		p.Accelerator.Vendor != "" && p.Accelerator.Model != "" && validPluginRosterResource(p.Accelerator.ResourceName)
}

// Only an explicit registry image digest is emitted. The Kubernetes API
// validates image syntax; this also rejects mutable tags as authority.
func previewImagePinned(image string) bool {
	name, digest, ok := strings.Cut(image, "@")
	return ok && len(name) > 0 && len(name) <= 256 && !strings.ContainsAny(name, " \t\r\n\x00@") &&
		strings.Contains(name, "/") && workloadintent.ValidDigest(digest)
}

func previewRouteMatches(p KueueQueueRoutePin, r KueueQueueRouteObservation, placement string) bool {
	if r.FlavorPlacement != placement || r.APIVersion != "kueue.x-k8s.io/v1beta2" || r.ReadStartedAt.IsZero() || r.ReadCompletedAt.Before(r.ReadStartedAt) {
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
	q, _, ok := previewMemoryBytes(v)
	return q, ok
}
func previewMemoryBytes(v string) (string, int64, bool) {
	if len(v) < 3 || len(v) > 22 {
		return "", 0, false
	}
	nstr, unit := v[:len(v)-2], v[len(v)-2:]
	if !previewDigits(nstr) {
		return "", 0, false
	}
	n, e := strconv.ParseInt(nstr, 10, 64)
	if e != nil || n <= 0 {
		return "", 0, false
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
		return "", 0, false
	}
	if n > math.MaxInt64/factor {
		return "", 0, false
	}
	return strconv.FormatInt(n, 10) + unit, n * factor, true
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

// ValidateBoundedBatchIntent checks the same resource/class policy used by
// the provider's renderer before an API accepts unexecutable demand.
func ValidateBoundedBatchIntent(intent workloadintent.WorkloadCreateRequest, policy JobPreviewPolicy) error {
	_, _, err := boundedBatchDemand(intent, policy)
	return err
}

func boundedBatchDemand(intent workloadintent.WorkloadCreateRequest, policy JobPreviewPolicy) (map[string]string, int, error) {
	if workloadintent.ValidateCreate(intent) != nil || intent.Authorization != nil || intent.ComputeProfileRef != nil || intent.Resources == nil || intent.Resources.Storage != nil ||
		intent.ProjectID != policy.ProjectID || !policy.Route.valid() || !validBatchPreviewPolicy(policy) {
		return nil, 0, ErrJobPreviewUnavailable
	}
	r := intent.Resources
	cpu, ok := previewCPU(r.CPU)
	if !ok {
		return nil, 0, ErrJobPreviewUnavailable
	}
	mem, memoryBytes, ok := previewMemoryBytes(r.Memory)
	cpuMilli, cpuErr := strconv.ParseInt(strings.TrimSuffix(cpu, "m"), 10, 64)
	if !ok || cpuErr != nil || cpuMilli > policy.MaxCPUMilli || memoryBytes > policy.MaxMemoryBytes {
		return nil, 0, ErrJobPreviewUnavailable
	}
	duration := policy.MaxDurationSeconds
	if intent.Constraints != nil {
		if len(intent.Constraints.PoolSelector) != 0 {
			return nil, 0, ErrJobPreviewUnavailable
		}
		if v := intent.Constraints.MaxDurationSeconds; v != nil {
			if *v <= 0 || *v > duration {
				return nil, 0, ErrJobPreviewUnavailable
			}
			duration = *v
		}
	}
	res := map[string]string{"cpu": cpu, "memory": mem}
	// The v0.1 preview accepts one exact integer extended device-plugin
	// resource class, not DRA, mixed models, aliases or guessed GPU labels.
	if (len(r.Accelerators) == 1) != (policy.Accelerator != nil) || len(r.Accelerators) > 1 {
		return nil, 0, ErrJobPreviewUnavailable
	}
	if len(r.Accelerators) == 1 {
		a := r.Accelerators[0]
		m := policy.Accelerator
		if m == nil || a.Vendor != m.Vendor || a.Model != m.Model || !validPluginRosterResource(m.ResourceName) || a.Count <= 0 || a.Count > policy.MaxAccelerators || int64(a.Count) > math.MaxInt32 {
			return nil, 0, ErrJobPreviewUnavailable
		}
		n := strconv.Itoa(a.Count)
		res[m.ResourceName] = n
	}
	return res, duration, nil
}
