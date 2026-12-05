package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

// PDJobSetPlan must be loaded from an independently authorized, durable PD
// Intent. This API deliberately does not accept a tenant-supplied image,
// command, node selector, privileged runtime or mutable ResourceClaim name.
type PDJobSetPlan struct {
	IntentID                  string
	TenantID                  string
	WorkloadID                string
	ProviderID                string
	Generation                uint64
	PrefillReplicas           int
	DecodeReplicas            int
	PrefillGPUsPerReplica     int
	DecodeGPUsPerReplica      int
	ResourceClaimTemplateName string
}

func validPDJobSetPlan(p PDJobSetPlan) bool {
	digest, err := hex.DecodeString(p.IntentID)
	return err == nil && len(digest) == sha256.Size && strings.ToLower(p.IntentID) == p.IntentID &&
		validDRAIdentity(p.TenantID) && validDRAIdentity(p.WorkloadID) &&
		validDRAIdentity(p.ProviderID) && p.Generation > 1 &&
		p.PrefillReplicas > 0 && p.PrefillReplicas <= 32 &&
		p.DecodeReplicas > 0 && p.DecodeReplicas <= 32 &&
		p.PrefillReplicas+p.DecodeReplicas <= 64 &&
		// This inert first writer cannot authenticate ClaimTemplate device
		// count. Do not accept multi-GPU plans as if the Pod spec proved them.
		p.PrefillGPUsPerReplica == 1 && p.DecodeGPUsPerReplica == 1 &&
		validKubeName(p.ResourceClaimTemplateName)
}

func pdJobSetName(req Request) string {
	return strings.Replace(kueueCreateJobName(req.TenantID, req.OperationID), "ccp-", "ccp-pd-", 1)
}

func validPDJobSetCreateRequest(req Request, plan PDJobSetPlan) bool {
	return validPDJobSetPlan(plan) && req.Validate() == nil &&
		req.Kind == operation.Create && req.DesiredGeneration > 1 &&
		req.OperationID == "pd-operation-"+plan.IntentID &&
		req.RequestDigest == "sha256:"+plan.IntentID &&
		req.IdempotencyKey == "pd-create-"+plan.IntentID &&
		req.TenantID == plan.TenantID && req.WorkloadID == plan.WorkloadID &&
		req.ProviderID == plan.ProviderID && req.DesiredGeneration == plan.Generation
}

type pdJobSetMeta struct {
	Name              string            `json:"name"`
	Namespace         string            `json:"namespace"`
	UID               string            `json:"uid,omitempty"`
	ResourceVersion   string            `json:"resourceVersion,omitempty"`
	Generation        int64             `json:"generation,omitempty"`
	DeletionTimestamp *string           `json:"deletionTimestamp,omitempty"`
	Labels            map[string]string `json:"labels,omitempty"`
	Annotations       map[string]string `json:"annotations,omitempty"`
	OwnerReferences   []json.RawMessage `json:"ownerReferences,omitempty"`
	Finalizers        []string          `json:"finalizers,omitempty"`
}

type pdJobSetReplicatedJob struct {
	Name     string `json:"name"`
	Replicas int    `json:"replicas"`
	Template struct {
		Spec struct {
			Parallelism  int                   `json:"parallelism"`
			Completions  int                   `json:"completions"`
			BackoffLimit int                   `json:"backoffLimit"`
			Template     kueueBatchPodTemplate `json:"template"`
		} `json:"spec"`
	} `json:"template"`
}

type pdJobSetSpec struct {
	Suspend        bool                    `json:"suspend"`
	ReplicatedJobs []pdJobSetReplicatedJob `json:"replicatedJobs"`
}

type pdJobSetReplicatedJobStatus struct {
	Name      string `json:"name"`
	Active    *int32 `json:"active"`
	Suspended *int32 `json:"suspended"`
}

type pdJobSetStatus struct {
	// JobSet documents nil executionAttempts as a JobSet that has never
	// executed (for example, a newly created suspended JobSet).
	ExecutionAttempts    *int32                        `json:"executionAttempts,omitempty"`
	ReplicatedJobsStatus []pdJobSetReplicatedJobStatus `json:"replicatedJobsStatus,omitempty"`
}

type pdJobSetObject struct {
	APIVersion string          `json:"apiVersion"`
	Kind       string          `json:"kind"`
	Metadata   pdJobSetMeta    `json:"metadata"`
	Spec       pdJobSetSpec    `json:"spec"`
	Status     *pdJobSetStatus `json:"status,omitempty"`
}

func (a *PDJobSetAdapter) expected(req Request) pdJobSetObject {
	annotations := kueueJobAnnotations(req)
	annotations["compute-control-panel.io/pd-intent-id"] = a.plan.IntentID
	// Defense in depth: Kueue can unsuspend a queued JobSet on admission.
	// This gate must not be removed until a separate trusted activation
	// authority, verified feature-gate configuration and controller-backed
	// no-Pod/no-Claim acceptance are implemented. Its presence alone does
	// not attest that the cluster enforces AdmissionGatedBy for JobSet.
	annotations["kueue.x-k8s.io/admission-gated-by"] = "compute-control-panel.io/pd-activation"
	obj := pdJobSetObject{
		APIVersion: "jobset.x-k8s.io/v1alpha2", Kind: "JobSet",
		Metadata: pdJobSetMeta{
			Name: pdJobSetName(req), Namespace: a.wire.namespace,
			Labels:      map[string]string{"kueue.x-k8s.io/queue-name": a.localQueue},
			Annotations: annotations,
		},
		Spec: pdJobSetSpec{Suspend: true},
	}
	for _, phase := range []struct {
		name     string
		replicas int
	}{
		{"prefill", a.plan.PrefillReplicas},
		{"decode", a.plan.DecodeReplicas},
	} {
		job := pdJobSetReplicatedJob{Name: phase.name, Replicas: phase.replicas}
		job.Template.Spec.Parallelism = 1
		job.Template.Spec.Completions = 1
		job.Template.Spec.BackoffLimit = 0
		job.Template.Spec.Template.Spec.RestartPolicy = "Never"
		job.Template.Spec.Template.Spec.ResourceClaims = []kueueBatchPodClaim{{
			Name: "gpu", ResourceClaimTemplateName: a.plan.ResourceClaimTemplateName,
		}}
		job.Template.Spec.Template.Spec.Containers = []kueueBatchContainer{{
			Name: "ccp-pd-inert", Image: kueueSuspendedJobImage,
			Resources: &kueueBatchResources{
				Requests: map[string]string{"cpu": "100m", "memory": "32Mi"},
				Claims:   []kueueBatchContainerClaim{{Name: "gpu"}},
			},
		}}
		obj.Spec.ReplicatedJobs = append(obj.Spec.ReplicatedJobs, job)
	}
	return obj
}

// PDJobSetAdapter creates a single inert, suspended JobSet and binds its
// actual Kubernetes UID using the existing durable binding-store contract.
// It is NOT a live PD deployment writer. It never unsuspends the JobSet or
// claims GPU readiness. DELETE is limited to a controller-observed, never-
// executed inert staging JobSet; live PD teardown requires DRA/driver evidence.
// Production requires a restricted durable store and trusted Intent loader.
type PDJobSetAdapter struct {
	wire          *KueueJobAdapter
	localQueue    string
	plan          PDJobSetPlan
	deleteEnabled bool
	closeOwned    func()
}

// Close releases only resources owned by the context-bound cleanup
// constructor; adapters built with caller-owned bindings are unaffected.
func (a *PDJobSetAdapter) Close() {
	if a != nil && a.closeOwned != nil {
		a.closeOwned()
	}
}

// NewPDJobSetAdapterWithBindings is an explicit integration/test constructor.
// The bindings must be durable across workers in any real cluster.
func NewPDJobSetAdapterWithBindings(apiURL, namespace, localQueue string, client *http.Client, bindings KueueJobBindingStore, plan PDJobSetPlan) (*PDJobSetAdapter, error) {
	if !validKubeName(localQueue) || !validPDJobSetPlan(plan) {
		return nil, ErrInvalidRequest
	}
	wire, err := NewKueueJobAdapterWithBindings(apiURL, namespace, client, bindings)
	if err != nil {
		return nil, err
	}
	return &PDJobSetAdapter{wire: wire, localQueue: localQueue, plan: plan}, nil
}

func (a *PDJobSetAdapter) resourcePath(name string) string {
	return "/apis/jobset.x-k8s.io/v1alpha2/namespaces/" + a.wire.namespace + "/jobsets/" + name
}

func (a *PDJobSetAdapter) listPath() string {
	return "/apis/jobset.x-k8s.io/v1alpha2/namespaces/" + a.wire.namespace + "/jobsets"
}

func (a *PDJobSetAdapter) exact(obj pdJobSetObject, req Request) bool {
	want := a.expected(req)
	return obj.APIVersion == want.APIVersion && obj.Kind == want.Kind &&
		obj.Metadata.Name == want.Metadata.Name &&
		obj.Metadata.Namespace == want.Metadata.Namespace &&
		acceptableJobUID(obj.Metadata.UID) && obj.Metadata.ResourceVersion != "" &&
		obj.Metadata.DeletionTimestamp == nil &&
		// Foreign ownerReferences may garbage-collect an acknowledged JobSet;
		// unexpected finalizers may prevent safe teardown or recovery.
		len(obj.Metadata.OwnerReferences) == 0 && len(obj.Metadata.Finalizers) == 0 &&
		reflect.DeepEqual(obj.Metadata.Annotations, want.Metadata.Annotations) &&
		reflect.DeepEqual(obj.Metadata.Labels, want.Metadata.Labels) &&
		reflect.DeepEqual(obj.Spec, want.Spec)
}

func parsePDJobSet(raw []byte) (pdJobSetObject, error) {
	var obj pdJobSetObject
	if len(raw) == 0 || len(raw) > 1<<20 || !json.Valid(raw) {
		return pdJobSetObject{}, ErrInvalidKueueObservation
	}
	// Reject unrecognized spec fields: annotations cannot attest a changed
	// container/image, privileged Pod or an extra executable payload.
	var envelope struct {
		Spec json.RawMessage `json:"spec"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return pdJobSetObject{}, ErrInvalidKueueObservation
	}
	normalized, err := normalizePDServerDefaults(envelope.Spec)
	if err != nil {
		return pdJobSetObject{}, err
	}
	specDecoder := json.NewDecoder(bytes.NewReader(normalized))
	specDecoder.DisallowUnknownFields()
	if specDecoder.Decode(&obj.Spec) != nil {
		return pdJobSetObject{}, ErrInvalidKueueObservation
	}
	if json.Unmarshal(raw, &obj) != nil {
		return pdJobSetObject{}, ErrInvalidKueueObservation
	}
	return obj, nil
}

func (a *PDJobSetAdapter) get(ctx context.Context, req Request) (pdJobSetObject, int, error) {
	status, raw, err := a.wire.exchange(ctx, http.MethodGet, a.resourcePath(pdJobSetName(req)), nil)
	if err != nil {
		return pdJobSetObject{}, 0, err
	}
	if status != http.StatusOK {
		return pdJobSetObject{}, status, nil
	}
	obj, err := parsePDJobSet(raw)
	if err != nil || !a.exact(obj, req) {
		return pdJobSetObject{}, 0, ErrOperationConflict
	}
	return obj, status, nil
}

func (a *PDJobSetAdapter) Apply(ctx context.Context, req Request) (Acknowledgement, error) {
	if a == nil || a.wire == nil {
		return Acknowledgement{}, ErrInvalidRequest
	}
	if err := ctx.Err(); err != nil {
		return Acknowledgement{}, err
	}
	if req.Kind == operation.Delete {
		if !a.deleteEnabled || !validPDJobSetDeleteRequest(req, a.plan, a.wire.namespace) {
			return Acknowledgement{}, ErrInvalidRequest
		}
		return a.applyDelete(ctx, req)
	}
	if a.deleteEnabled || !validPDJobSetCreateRequest(req, a.plan) {
		return Acknowledgement{}, ErrInvalidRequest
	}
	pin, pinned, err := a.wire.lookupPin(req)
	if err != nil {
		return Acknowledgement{}, err
	}
	if pinned && (pin.Name != pdJobSetName(req) || !sameRequest(pin.Request, req)) {
		return Acknowledgement{}, ErrOperationConflict
	}
	obj, status, err := a.get(ctx, req)
	if err != nil {
		return Acknowledgement{}, err
	}
	switch status {
	case http.StatusOK:
		if !pinned {
			// The response to an earlier POST may have been lost. Matching
			// name and annotations cannot prove the original UID lineage.
			return Acknowledgement{}, ErrAcknowledgementLost
		}
		if obj.Metadata.UID != pin.UID {
			return Acknowledgement{}, ErrOperationConflict
		}
		return Acknowledgement{OperationID: req.OperationID, RequestDigest: req.RequestDigest}, nil
	case http.StatusNotFound:
		if pinned {
			return Acknowledgement{}, ErrOperationConflict
		}
	default:
		return Acknowledgement{}, ErrInvalidKueueObservation
	}

	payload, err := json.Marshal(a.expected(req))
	if err != nil {
		return Acknowledgement{}, err
	}
	status, raw, err := a.wire.exchange(ctx, http.MethodPost, a.listPath(), payload)
	if err != nil {
		return Acknowledgement{}, err
	}
	if status == http.StatusConflict {
		return Acknowledgement{}, ErrAcknowledgementLost
	}
	if status != http.StatusCreated && status != http.StatusOK {
		if status == http.StatusBadRequest || status == http.StatusForbidden || status == http.StatusUnauthorized || status == http.StatusUnprocessableEntity {
			return Acknowledgement{}, ErrInvalidRequest
		}
		return Acknowledgement{}, ErrAcknowledgementLost
	}
	created, err := parsePDJobSet(raw)
	if err != nil || !a.exact(created, req) {
		return Acknowledgement{}, ErrAcknowledgementLost
	}
	if err := a.wire.pin(req, pdJobSetName(req), created.Metadata.UID); err != nil {
		return Acknowledgement{}, uncommittedKueueBinding("PD_JOBSET_CREATE", err)
	}
	return Acknowledgement{OperationID: req.OperationID, RequestDigest: req.RequestDigest}, nil
}

// Inspect resolves only UID-pinned JobSet creation or a UID-fenced staging
// DELETE. Neither result proves GPU readiness, DRA release or Allocation state.
func (a *PDJobSetAdapter) Inspect(ctx context.Context, req Request) (operation.Observation, error) {
	if a == nil || a.wire == nil {
		return operation.Observation{}, ErrInvalidRequest
	}
	if err := ctx.Err(); err != nil {
		return operation.Observation{}, err
	}
	if req.Kind == operation.Delete {
		if !a.deleteEnabled || !validPDJobSetDeleteRequest(req, a.plan, a.wire.namespace) {
			return operation.Observation{}, ErrInvalidRequest
		}
		return a.inspectDelete(ctx, req)
	}
	if a.deleteEnabled || !validPDJobSetCreateRequest(req, a.plan) {
		return operation.Observation{}, ErrInvalidRequest
	}
	pin, pinned, err := a.wire.lookupPin(req)
	if err != nil {
		return operation.Observation{}, err
	}
	obj, status, err := a.get(ctx, req)
	if errors.Is(err, ErrOperationConflict) {
		return conflictObservation(req, "PD_JOBSET_SPEC_OR_IDENTITY_DRIFT"), nil
	}
	if err != nil {
		return operation.Observation{}, err
	}
	if status == http.StatusNotFound {
		return conflictObservation(req, "PD_JOBSET_CREATE_OUTCOME_UNPROVEN"), nil
	}
	if status != http.StatusOK {
		return operation.Observation{}, fmt.Errorf("%w: JobSet lookup status %d", ErrInvalidKueueObservation, status)
	}
	if !pinned {
		return unboundKueueJobObservation(req), nil
	}
	if pin.Name != obj.Metadata.Name || pin.UID != obj.Metadata.UID || !sameRequest(pin.Request, req) {
		return conflictObservation(req, "PD_JOBSET_UID_REPLACED"), nil
	}
	return operation.Observation{
		OperationID: req.OperationID, TenantID: req.TenantID,
		WorkloadID: req.WorkloadID, ProviderID: req.ProviderID,
		DesiredGeneration:   req.DesiredGeneration,
		Result:              operation.ResourcePresent,
		ResourceID:          a.wire.namespace + "/" + obj.Metadata.Name,
		ResourceUID:         obj.Metadata.UID,
		ResourceOperationID: req.OperationID,
		ResourceGeneration:  req.DesiredGeneration,
		ResourceVersion:     obj.Metadata.ResourceVersion,
		ObservedAt:          time.Now().UTC(),
	}, nil
}

var _ Adapter = (*PDJobSetAdapter)(nil)
