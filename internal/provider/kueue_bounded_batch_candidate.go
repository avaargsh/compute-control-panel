package provider

import (
	"bytes"
	"context"
	"crypto/sha1" // Kueue v0.21 non-security workload name suffix
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"

	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
)

// BoundedBatchCapabilityDigest pins one immutable administrator class to a
// provider registration. A changed class requires a different provider
// registration, even when its display ID and revision are unchanged.
func BoundedBatchCapabilityDigest(policy JobPreviewPolicy) (string, error) {
	if !validBatchPreviewPolicy(policy) || !policy.Route.valid() {
		return "", ErrJobPreviewUnavailable
	}
	return jobPreviewPolicyDigest(policy)
}

// BoundedBatchCandidate is a single operation's immutable rendered Job.
// It is not a claim, execution permit, or proof that a GPU is available.
// Creation must be independently authorized before using the adapter.
type BoundedBatchCandidate struct {
	request                  Request
	job                      kueueBatchJob
	body                     []byte
	route                    KueueQueueRoutePin
	flavorPlacement          string
	allowCreate, allowDelete bool
}

// PrepareBoundedBatchCandidate compares the complete class with the immutable
// provider registration fingerprint. The repository supplies the original
// accepted CREATE and normalized intent; the administrator and observer supply
// the independent policy and route. A caller cannot override the rendered body.
func PrepareBoundedBatchCandidate(req Request, intent workloadintent.WorkloadCreateRequest, poolID, registeredDigest string, policy JobPreviewPolicy, route KueueQueueRouteObservation) (BoundedBatchCandidate, error) {
	return prepareBoundedBatchCandidate(req, intent, poolID, registeredDigest, policy, route, false, false)
}

// PrepareHistoricalBoundedBatchCandidate reconstructs an exact original
// class for inspection and, when the trusted journal proves the original
// CREATE succeeded, separately authorized DELETE. It cannot issue CREATE.
func PrepareHistoricalBoundedBatchCandidate(req Request, intent workloadintent.WorkloadCreateRequest, poolID, registeredDigest string, policy JobPreviewPolicy, createSucceeded bool) (BoundedBatchCandidate, error) {
	return prepareBoundedBatchCandidate(req, intent, poolID, registeredDigest, policy, KueueQueueRouteObservation{}, true, createSucceeded)
}

func prepareBoundedBatchCandidate(req Request, intent workloadintent.WorkloadCreateRequest, poolID, registeredDigest string, policy JobPreviewPolicy, route KueueQueueRouteObservation, historical, createSucceeded bool) (BoundedBatchCandidate, error) {
	digest, err := BoundedBatchCapabilityDigest(policy)
	if err != nil || digest != registeredDigest {
		return BoundedBatchCandidate{}, ErrJobPreviewUnavailable
	}
	body, err := renderBoundedBatchJob(req, intent, poolID, policy, route, historical)
	if err != nil {
		return BoundedBatchCandidate{}, err
	}
	var job kueueBatchJob
	if json.Unmarshal(body, &job) != nil {
		return BoundedBatchCandidate{}, ErrJobPreviewUnavailable
	}
	placement, _ := flavorPlacementLabels(policy.FlavorNodeLabels) // validated by renderBoundedBatchJob
	return BoundedBatchCandidate{request: req, job: job, body: body, route: policy.Route, flavorPlacement: placement, allowCreate: !historical, allowDelete: historical && createSucceeded}, nil
}

// NewBoundedBatchJobAdapterCandidate reuses the existing UID-fenced Job
// adapter for a single prepared CREATE and its DELETE. It does not mount a
// handler or grant authority to invoke Apply. The caller must provide a
// durable binding store and an independently authenticated scoped client.
// The compatibility surface is deliberately the exact suspended Kubernetes
// 1.36 Job shape; unexpected admission mutations fail closed.
func NewBoundedBatchJobAdapterCandidate(apiURL string, client *http.Client, bindings KueueJobBindingStore, batch BoundedBatchCandidate, routeReader *KueueV1Beta2QueueCandidate) (*KueueJobAdapter, error) {
	if batch.request.Validate() != nil || len(batch.body) == 0 || batch.request.Kind != operation.Create {
		return nil, ErrInvalidRequest
	}
	// Clone the private body and decode it again, never retain a map shared
	// with another caller. All fields are derived by the constructor above.
	body := bytes.Clone(batch.body)
	var job kueueBatchJob
	if json.Unmarshal(body, &job) != nil || !job.Spec.Suspend {
		return nil, ErrInvalidRequest
	}
	reader, err := newKubernetesObservationReaderForVersion(apiURL, client, KueueAPIV1Beta2)
	if err != nil {
		return nil, err
	}
	if bindings == nil || !batch.route.valid() || routeReader == nil || routeReader.reader == nil || reader.apiURL != routeReader.reader.apiURL {
		return nil, ErrInvalidKueueObservation
	}
	return &KueueJobAdapter{namespace: job.Metadata.Namespace, apiURL: reader.apiURL, client: reader.client, reader: reader, bindings: bindings,
		queueName: job.Metadata.Labels["kueue.x-k8s.io/queue-name"], boundedBatch: &BoundedBatchCandidate{request: batch.request, job: job, body: body, route: batch.route, flavorPlacement: batch.flavorPlacement, allowCreate: batch.allowCreate, allowDelete: batch.allowDelete}, boundedRouteReader: routeReader}, nil
}

// Request returns the immutable durable CREATE identity for the prepared Job.
func (b BoundedBatchCandidate) Request() Request { return b.request }

func (a *KueueJobAdapter) verifyBatchRoute(ctx context.Context) error {
	if a.boundedBatch == nil {
		return nil
	}
	got, err := a.boundedRouteReader.ReadRouteCandidate(ctx, a.boundedBatch.route)
	if err != nil || !previewRouteMatches(a.boundedBatch.route, got, a.boundedBatch.flavorPlacement) {
		return ErrJobPreviewUnavailable
	}
	return nil
}

func (a *KueueJobAdapter) validateBatchRequest(req Request) error {
	b := a.boundedBatch
	if b == nil {
		return nil
	}
	if req.Kind == operation.Create {
		if !sameRequest(b.request, req) {
			return ErrOperationConflict
		}
		return nil
	}
	if req.Kind != operation.Delete || req.TenantID != b.request.TenantID || req.WorkloadID != b.request.WorkloadID ||
		req.ProviderID != b.request.ProviderID || req.TargetResourceID != a.namespace+"/"+b.job.Metadata.Name ||
		req.DesiredGeneration <= b.request.DesiredGeneration {
		return ErrOperationConflict
	}
	// Only the original durable CREATE pin can authorize the UID target.
	pin, ok, err := a.lookupPin(b.request)
	if err != nil {
		return err
	}
	if !ok || !sameRequest(pin.Request, b.request) || pin.Name != b.job.Metadata.Name || pin.UID != req.TargetResourceUID {
		return ErrOperationConflict
	}
	return nil
}

func jsonObject(raw []byte) (map[string]any, bool) {
	var obj map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	err := d.Decode(&obj)
	return obj, err == nil && json.Valid(raw) && obj != nil
}

func mapValue(m map[string]any, key string) map[string]any {
	v, _ := m[key].(map[string]any)
	return v
}

func quantityCanonical(key, qty string) string {
	if key == "cpu" {
		if strings.HasSuffix(qty, "m") {
			n, e := strconv.ParseInt(strings.TrimSuffix(qty, "m"), 10, 64)
			if e == nil && n%1000 == 0 {
				return strconv.FormatInt(n/1000, 10)
			}
		}
	} else if key == "memory" {
		_, n, ok := previewMemoryBytes(qty)
		if ok {
			for _, u := range []struct {
				name   string
				factor int64
			}{{"Ti", 1 << 40}, {"Gi", 1 << 30}, {"Mi", 1 << 20}, {"Ki", 1 << 10}} {
				if n%u.factor == 0 {
					return strconv.FormatInt(n/u.factor, 10) + u.name
				}
			}
		}
	}
	return qty
}

// exactBoundedBatchJob compares the COMPLETE Job spec, not a partial typed
// projection that discards env, volumes, init containers, security fields or
// arbitrary webhook mutations. Normalize only documented API-server defaults
// and quantity formatting plus the four exact Kueue v0.21 pod-template
// metadata fields observed on admission. They are not admission evidence.
// Kueue may change suspension after acknowledgment.
// Unknown changes are conflict/UNKNOWN, never proof of success.
func (b *BoundedBatchCandidate) exactBoundedBatchJob(raw []byte, initial bool) bool {
	got, ok := jsonObject(raw)
	if !ok || got["apiVersion"] != "batch/v1" || got["kind"] != "Job" {
		return false
	}
	meta := mapValue(got, "metadata")
	uid, ok := meta["uid"].(string)
	if !ok || !acceptableJobUID(uid) || meta["name"] != b.job.Metadata.Name || meta["namespace"] != b.job.Metadata.Namespace {
		return false
	}
	want, ok := jsonObject(b.body)
	if !ok {
		return false
	}
	wantMeta := mapValue(want, "metadata")
	if !reflect.DeepEqual(meta["annotations"], wantMeta["annotations"]) || !reflect.DeepEqual(meta["labels"], wantMeta["labels"]) {
		return false
	}
	// An external controller/owner relationship is not part of this class.
	if v := meta["ownerReferences"]; v != nil {
		return false
	}
	spec := mapValue(want, "spec")
	gotSpec := mapValue(got, "spec")
	if gotSpec == nil {
		return false
	}
	suspend, ok := gotSpec["suspend"].(bool)
	if !ok || (initial && !suspend) {
		return false
	}
	spec["suspend"] = suspend
	spec["completionMode"] = "NonIndexed"
	spec["manualSelector"] = false
	spec["podReplacementPolicy"] = "TerminatingOrFailed"
	spec["selector"] = map[string]any{"matchLabels": map[string]any{"batch.kubernetes.io/controller-uid": uid}}
	template := mapValue(spec, "template")
	template["metadata"] = map[string]any{"labels": map[string]any{
		"batch.kubernetes.io/controller-uid": uid, "controller-uid": uid,
		"batch.kubernetes.io/job-name": b.job.Metadata.Name, "job-name": b.job.Metadata.Name,
	}}
	// Kueue v0.21 adds a deterministic workload annotation and three
	// queue/podset labels to the admitted Job template. Do not discard arbitrary
	// metadata: compare the complete original template or this exact variant.
	// The SHA-1 suffix matches upstream jobframework's stable identifier; it
	// is only a name, not a security digest or proof of reservation.
	if !initial {
		gotTemplateMeta := mapValue(mapValue(gotSpec, "template"), "metadata")
		if gotTemplateMeta != nil && !reflect.DeepEqual(template["metadata"], gotTemplateMeta) {
			hash := sha1.Sum([]byte("Job\nbatch\n" + b.job.Metadata.Name + "\n" + uid))
			name := "job-" + b.job.Metadata.Name + "-" + fmt.Sprintf("%x", hash)[:5]
			m := mapValue(template, "metadata")
			m["annotations"] = map[string]any{"kueue.x-k8s.io/workload": name}
			labels := mapValue(m, "labels")
			labels["kueue.x-k8s.io/cluster-queue-name"] = b.route.ClusterQueueName
			labels["kueue.x-k8s.io/local-queue-name"] = b.route.LocalQueueName
			labels["kueue.x-k8s.io/podset"] = "main"
		}
	}
	pod := mapValue(template, "spec")
	pod["dnsPolicy"] = "ClusterFirst"
	pod["schedulerName"] = "default-scheduler"
	pod["securityContext"] = map[string]any{}
	pod["serviceAccount"] = pod["serviceAccountName"]
	pod["terminationGracePeriodSeconds"] = json.Number("30")
	container := pod["containers"].([]any)[0].(map[string]any)
	container["imagePullPolicy"] = "IfNotPresent"
	container["terminationMessagePath"] = "/dev/termination-log"
	container["terminationMessagePolicy"] = "File"
	for _, group := range []string{"requests", "limits"} {
		res := mapValue(mapValue(container, "resources"), group)
		for k, v := range res {
			res[k] = quantityCanonical(k, v.(string))
		}
	}
	return reflect.DeepEqual(spec, gotSpec)
}

func (a *KueueJobAdapter) verifyBoundedCollection(ctx context.Context, req Request, uid, rv string) error {
	if a.boundedBatch == nil {
		return nil
	}
	meta, status, err := a.getJob(ctx, a.boundedBatch.job.Metadata.Name)
	if err != nil {
		return err
	}
	if status != http.StatusOK || meta.UID != uid || meta.ResourceVersion != rv {
		return fmt.Errorf("%w: JOB_SPEC_OR_VERSION_CHANGED", ErrOperationConflict)
	}
	reason, bad, err := a.jobConflictReason(req, a.boundedBatch.job.Metadata.Name, meta)
	if err != nil {
		return err
	}
	if bad {
		return fmt.Errorf("%w: %s", ErrOperationConflict, reason)
	}
	return nil
}

// NewServiceAccountBoundedBatchJobAdapterCandidate uses the existing CA-pinned
// client and the supplied binding store. Callers in a deployed service must
// first attest the restricted PostgreSQL store and effect authorization.
func NewServiceAccountBoundedBatchJobAdapterCandidate(apiURL, caPath, tokenPath string, bindings KueueJobBindingStore, batch BoundedBatchCandidate, routeReader *KueueV1Beta2QueueCandidate) (*KueueJobAdapter, error) {
	client, closeIdle, err := newServiceAccountHTTPClient(caPath, tokenPath)
	if err != nil {
		return nil, err
	}
	a, err := NewBoundedBatchJobAdapterCandidate(apiURL, client, bindings, batch, routeReader)
	if err != nil {
		closeIdle()
		return nil, err
	}
	return a, nil
}

// NewFencedServiceAccountBoundedBatchJobAdapterCandidate installs an
// independently supplied effect check immediately before the actual HTTP
// POST/DELETE, after queue observation or DELETE intent persistence.
// This is still not atomic with external Kubernetes admission.
func NewFencedServiceAccountBoundedBatchJobAdapterCandidate(apiURL, caPath, tokenPath string, bindings KueueJobBindingStore, batch BoundedBatchCandidate, routeReader *KueueV1Beta2QueueCandidate, check func(context.Context, Request) error) (*KueueJobAdapter, error) {
	if check == nil {
		return nil, ErrInvalidRequest
	}
	a, err := NewServiceAccountBoundedBatchJobAdapterCandidate(apiURL, caPath, tokenPath, bindings, batch, routeReader)
	if err != nil {
		return nil, err
	}
	a.boundedEffectCheck = check
	return a, nil
}
