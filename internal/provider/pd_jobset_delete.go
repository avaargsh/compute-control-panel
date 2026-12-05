package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

type pdJobSetDeletePreconditions struct {
	UID             string `json:"uid"`
	ResourceVersion string `json:"resourceVersion"`
}

type pdJobSetDeleteOptions struct {
	APIVersion        string                      `json:"apiVersion"`
	Kind              string                      `json:"kind"`
	PropagationPolicy string                      `json:"propagationPolicy"`
	Preconditions     pdJobSetDeletePreconditions `json:"preconditions"`
}

// NewPDJobSetDeleteAdapterWithBindings creates the narrowly scoped adapter
// used by a dedicated JobSet cleanup identity. The supplied client must not
// be the staging ServiceAccount client: staging remains GET/CREATE-only.
// The binding store must be the same durable store used to pin CREATE UIDs.
func NewPDJobSetDeleteAdapterWithBindings(
	apiURL, namespace, queueName string,
	client *http.Client,
	bindings KueueJobBindingStore,
	plan PDJobSetPlan,
) (*PDJobSetAdapter, error) {
	adapter, err := NewPDJobSetAdapterWithBindings(apiURL, namespace, queueName, client, bindings, plan)
	if err != nil {
		return nil, err
	}
	adapter.deleteEnabled = true
	return adapter, nil
}

func pdJobSetCreateRequest(plan PDJobSetPlan) Request {
	return Request{
		OperationID:       "pd-operation-" + plan.IntentID,
		TenantID:          plan.TenantID,
		WorkloadID:        plan.WorkloadID,
		ProviderID:        plan.ProviderID,
		IdempotencyKey:    "pd-create-" + plan.IntentID,
		RequestDigest:     "sha256:" + plan.IntentID,
		DesiredGeneration: plan.Generation,
		Kind:              operation.Create,
	}
}

func validPDJobSetDeleteRequest(req Request, plan PDJobSetPlan, namespace string) bool {
	create := pdJobSetCreateRequest(plan)
	return validPDJobSetPlan(plan) && validPDJobSetCreateRequest(create, plan) &&
		validKubeName(namespace) && req.Validate() == nil && req.Kind == operation.Delete &&
		req.TenantID == plan.TenantID && req.WorkloadID == plan.WorkloadID &&
		req.ProviderID == plan.ProviderID && req.OperationID != create.OperationID &&
		req.IdempotencyKey != create.IdempotencyKey &&
		req.RequestDigest == create.RequestDigest && req.DesiredGeneration == plan.Generation &&
		req.TargetResourceID == namespace+"/"+pdJobSetName(create) &&
		acceptableJobUID(req.TargetResourceUID)
}

func (a *PDJobSetAdapter) deleteTargetName(req Request) (string, error) {
	namespace, name, ok := strings.Cut(req.TargetResourceID, "/")
	if !ok || namespace != a.wire.namespace || req.TargetResourceID != namespace+"/"+name ||
		!validKubeName(name) || !acceptableJobUID(req.TargetResourceUID) {
		return "", ErrInvalidRequest
	}
	if name != pdJobSetName(pdJobSetCreateRequest(a.plan)) {
		return "", ErrOperationConflict
	}
	return name, nil
}

func (a *PDJobSetAdapter) deleteCreatePin(req Request, name string) (KueueCreatePin, error) {
	if a == nil || a.wire == nil || a.wire.bindings == nil {
		return KueueCreatePin{}, ErrInvalidKueueObservation
	}
	pin, ok, err := a.wire.bindings.GetCreatePinByJob(a.wire.namespace, req.TenantID, name)
	if err != nil {
		return KueueCreatePin{}, err
	}
	create := pdJobSetCreateRequest(a.plan)
	if !ok || pin.Namespace != a.wire.namespace || pin.Name != name ||
		pin.UID != req.TargetResourceUID || !sameRequest(pin.Request, create) {
		return KueueCreatePin{}, ErrOperationConflict
	}
	return pin, nil
}

func (a *PDJobSetAdapter) deleteTombstone(req Request, name string) (KueueDeleteTombstone, bool, error) {
	intent, ok, err := a.wire.lookupDelete(req)
	if err != nil {
		return KueueDeleteTombstone{}, false, err
	}
	if ok && (intent.Namespace != a.wire.namespace || intent.Name != name ||
		intent.UID != req.TargetResourceUID || !sameRequest(intent.Request, req)) {
		return KueueDeleteTombstone{}, false, ErrOperationConflict
	}
	return intent, ok, nil
}

func (a *PDJobSetAdapter) recordDelete(req Request, name string, acknowledged bool) error {
	return a.wire.recordDelete(req, name, req.TargetResourceUID, acknowledged)
}

func (a *PDJobSetAdapter) getDeleteTarget(ctx context.Context, name string) (pdJobSetObject, int, error) {
	status, raw, err := a.wire.exchange(ctx, http.MethodGet, a.resourcePath(name), nil)
	if err != nil {
		return pdJobSetObject{}, 0, err
	}
	if status != http.StatusOK {
		return pdJobSetObject{}, status, nil
	}
	obj, err := parsePDJobSet(raw)
	if err != nil {
		return pdJobSetObject{}, 0, ErrOperationConflict
	}
	return obj, status, nil
}

func (a *PDJobSetAdapter) exactDeleteTarget(obj pdJobSetObject, create Request, uid string) bool {
	want := a.expected(create)
	meta := obj.Metadata
	if obj.APIVersion != want.APIVersion || obj.Kind != want.Kind ||
		meta.Name != want.Metadata.Name || meta.Namespace != want.Metadata.Namespace ||
		meta.UID != uid || !acceptableJobUID(meta.UID) || meta.ResourceVersion == "" ||
		len(meta.OwnerReferences) != 0 || !pdJobSetDeleteFinalizersAllowed(meta) ||
		!reflect.DeepEqual(meta.Annotations, want.Metadata.Annotations) ||
		!reflect.DeepEqual(meta.Labels, want.Metadata.Labels) ||
		!reflect.DeepEqual(obj.Spec, want.Spec) {
		return false
	}
	return true
}

func pdJobSetDeleteFinalizersAllowed(meta pdJobSetMeta) bool {
	if meta.DeletionTimestamp == nil {
		return len(meta.Finalizers) == 0
	}
	for _, finalizer := range meta.Finalizers {
		if finalizer != "foregroundDeletion" {
			return false
		}
	}
	return true
}

// pdJobSetNeverExecutedInert is intentionally narrower than "suspended".
// JobSet v0.13.0 executionAttempts tracking is optional and disabled by
// default. A nil value alone cannot establish that a JobSet never ran.
// Require the original Kubernetes metadata.generation=1: any persisted
// spec change, including suspend/resume, invalidates inert cleanup. This
// is distinct from the CCP desired generation. Deletion also requires a
// complete controller status for both replicated Jobs: every
// child must be reported suspended and none active. Missing or partial status
// stays UNKNOWN. This only authorizes inert staging cleanup, not live PD/DRA
// release or physical GPU readiness.
func pdJobSetNeverExecutedInert(obj pdJobSetObject, plan PDJobSetPlan) bool {
	if obj.Metadata.Generation != 1 || !obj.Spec.Suspend || obj.Status == nil || obj.Status.ExecutionAttempts != nil ||
		len(obj.Status.ReplicatedJobsStatus) != 2 {
		return false
	}
	expectedSuspended := map[string]int32{
		"prefill": int32(plan.PrefillReplicas),
		"decode":  int32(plan.DecodeReplicas),
	}
	seen := map[string]bool{}
	for _, status := range obj.Status.ReplicatedJobsStatus {
		expected, ok := expectedSuspended[status.Name]
		if !ok || seen[status.Name] || status.Active == nil || *status.Active != 0 ||
			status.Suspended == nil || *status.Suspended != expected {
			return false
		}
		seen[status.Name] = true
	}
	return len(seen) == len(expectedSuspended)
}

func pdJobSetDeleteAcknowledgement(req Request) Acknowledgement {
	return Acknowledgement{OperationID: req.OperationID, RequestDigest: req.RequestDigest}
}

func pdJobSetDeleteAbsentObservation(req Request) operation.Observation {
	obs := absentObservation(req)
	obs.ResourceVersion = "kubernetes-jobset/absent"
	return obs
}

func (a *PDJobSetAdapter) applyDelete(ctx context.Context, req Request) (Acknowledgement, error) {
	name, err := a.deleteTargetName(req)
	if err != nil {
		return Acknowledgement{}, err
	}
	if _, err := a.deleteCreatePin(req, name); err != nil {
		return Acknowledgement{}, err
	}
	intent, hasIntent, err := a.deleteTombstone(req, name)
	if err != nil {
		return Acknowledgement{}, err
	}

	obj, status, err := a.getDeleteTarget(ctx, name)
	if err != nil {
		return Acknowledgement{}, err
	}
	switch status {
	case http.StatusNotFound:
		if !hasIntent {
			return Acknowledgement{}, ErrOperationConflict
		}
		if !intent.Acknowledged {
			if err := a.recordDelete(req, name, true); err != nil {
				return Acknowledgement{}, uncommittedKueueBinding("PD_JOBSET_DELETE", err)
			}
		}
		return pdJobSetDeleteAcknowledgement(req), nil
	case http.StatusOK:
		if obj.Metadata.UID != req.TargetResourceUID {
			return Acknowledgement{}, ErrOperationConflict
		}
		if !a.exactDeleteTarget(obj, pdJobSetCreateRequest(a.plan), req.TargetResourceUID) {
			return Acknowledgement{}, ErrOperationConflict
		}
		if hasIntent && intent.Acknowledged {
			if obj.Metadata.DeletionTimestamp != nil {
				return pdJobSetDeleteAcknowledgement(req), nil
			}
			return Acknowledgement{}, ErrOperationConflict
		}
		if obj.Metadata.DeletionTimestamp != nil {
			if hasIntent {
				return Acknowledgement{}, ErrAcknowledgementLost
			}
			return Acknowledgement{}, ErrOperationConflict
		}
		if !pdJobSetNeverExecutedInert(obj, a.plan) {
			return Acknowledgement{}, ErrOperationConflict
		}
	default:
		return Acknowledgement{}, fmt.Errorf("%w: JobSet DELETE preflight status %d", ErrInvalidKueueObservation, status)
	}

	// Persist the exact DELETE intent before any Kubernetes side effect.
	if !hasIntent {
		if err := a.recordDelete(req, name, false); err != nil {
			return Acknowledgement{}, uncommittedKueueBinding("PD_JOBSET_DELETE", err)
		}
	}

	// Re-read immediately before DELETE. The Kubernetes resourceVersion
	// precondition below closes the remaining read/delete race.
	current, currentStatus, err := a.getDeleteTarget(ctx, name)
	if err != nil {
		return Acknowledgement{}, err
	}
	if currentStatus == http.StatusNotFound {
		if err := a.recordDelete(req, name, true); err != nil {
			return Acknowledgement{}, uncommittedKueueBinding("PD_JOBSET_DELETE", err)
		}
		return pdJobSetDeleteAcknowledgement(req), nil
	}
	if currentStatus != http.StatusOK || current.Metadata.UID != req.TargetResourceUID ||
		!a.exactDeleteTarget(current, pdJobSetCreateRequest(a.plan), req.TargetResourceUID) ||
		current.Metadata.DeletionTimestamp != nil || !pdJobSetNeverExecutedInert(current, a.plan) {
		return Acknowledgement{}, ErrOperationConflict
	}

	options := pdJobSetDeleteOptions{
		APIVersion: "v1", Kind: "DeleteOptions", PropagationPolicy: "Foreground",
		Preconditions: pdJobSetDeletePreconditions{
			UID: req.TargetResourceUID, ResourceVersion: current.Metadata.ResourceVersion,
		},
	}
	payload, err := json.Marshal(options)
	if err != nil {
		return Acknowledgement{}, err
	}
	status, raw, err := a.wire.exchange(ctx, http.MethodDelete, a.resourcePath(name), payload)
	if err != nil {
		if recordErr := a.recordDelete(req, name, false); recordErr != nil {
			return Acknowledgement{}, uncommittedKueueBinding("PD_JOBSET_DELETE", recordErr)
		}
		return Acknowledgement{}, err
	}
	switch status {
	case http.StatusOK, http.StatusAccepted:
		if !kueueDeleteResponseAccepted(raw, a.wire.namespace, name, req.TargetResourceUID) {
			if recordErr := a.recordDelete(req, name, false); recordErr != nil {
				return Acknowledgement{}, uncommittedKueueBinding("PD_JOBSET_DELETE", recordErr)
			}
			return Acknowledgement{}, ErrAcknowledgementLost
		}
		if err := a.recordDelete(req, name, true); err != nil {
			return Acknowledgement{}, uncommittedKueueBinding("PD_JOBSET_DELETE", err)
		}
		return pdJobSetDeleteAcknowledgement(req), nil
	case http.StatusNotFound:
		if err := a.recordDelete(req, name, true); err != nil {
			return Acknowledgement{}, uncommittedKueueBinding("PD_JOBSET_DELETE", err)
		}
		return pdJobSetDeleteAcknowledgement(req), nil
	case http.StatusConflict:
		return Acknowledgement{}, ErrOperationConflict
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusUnprocessableEntity:
		return Acknowledgement{}, ErrInvalidRequest
	default:
		if err := a.recordDelete(req, name, false); err != nil {
			return Acknowledgement{}, uncommittedKueueBinding("PD_JOBSET_DELETE", err)
		}
		return Acknowledgement{}, ErrAcknowledgementLost
	}
}

func (a *PDJobSetAdapter) inspectDelete(ctx context.Context, req Request) (operation.Observation, error) {
	name, err := a.deleteTargetName(req)
	if err != nil {
		return operation.Observation{}, err
	}
	if _, err := a.deleteCreatePin(req, name); err != nil {
		if err == ErrOperationConflict {
			return conflictObservation(req, "PD_JOBSET_CREATE_PIN_MISSING_OR_REPLACED"), nil
		}
		return operation.Observation{}, err
	}
	_, hasIntent, err := a.deleteTombstone(req, name)
	if err != nil {
		if err == ErrOperationConflict {
			return conflictObservation(req, "PD_JOBSET_DELETE_TOMBSTONE_CONFLICT"), nil
		}
		return operation.Observation{}, err
	}
	obj, status, err := a.getDeleteTarget(ctx, name)
	if err != nil {
		return operation.Observation{}, err
	}
	if status == http.StatusNotFound {
		if !hasIntent {
			return conflictObservation(req, "MISSING_AUTHORITATIVE_OPERATION"), nil
		}
		return pdJobSetDeleteAbsentObservation(req), nil
	}
	if status != http.StatusOK {
		return operation.Observation{}, fmt.Errorf("%w: JobSet DELETE inspect status %d", ErrInvalidKueueObservation, status)
	}
	if obj.Metadata.UID != req.TargetResourceUID {
		return conflictObservation(req, "PD_JOBSET_UID_REPLACED"), nil
	}
	if !a.exactDeleteTarget(obj, pdJobSetCreateRequest(a.plan), req.TargetResourceUID) {
		return conflictObservation(req, "PD_JOBSET_SPEC_OR_IDENTITY_DRIFT"), nil
	}
	if !hasIntent {
		return conflictObservation(req, "PD_JOBSET_DELETE_NOT_RECORDED"), nil
	}
	if obj.Metadata.DeletionTimestamp != nil {
		return operation.Observation{
			OperationID: req.OperationID, TenantID: req.TenantID,
			WorkloadID: req.WorkloadID, ProviderID: req.ProviderID,
			DesiredGeneration: req.DesiredGeneration, Result: operation.OperationInProgress,
			ResourceVersion: obj.Metadata.ResourceVersion, ObservedAt: time.Now().UTC(),
		}, nil
	}
	return conflictObservation(req, "PD_JOBSET_DELETE_TARGET_STILL_PRESENT"), nil
}
