package provider

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

// FacilityAdmissionIssuer binds a private source key to a configured, pinned
// ServiceAccount API reader and immutable CREATE pin reader. Its exported
// operation always reads the API; it cannot sign a caller-provided snapshot.
// It is not mounted as an HTTP endpoint or controller, and has no API writes.
type FacilityAdmissionIssuer struct {
	reader   *KubernetesObservationReader
	bindings *PostgresKueueJobBindingStore
	policy   FacilityAdmissionSourcePolicy
	key      ed25519.PrivateKey
}

// NewServiceAccountFacilityAdmissionIssuer is for a trusted source process.
// The supplied endpoint, CA/token paths, scope, key and binding store must
// come from its trusted configuration; the observation consumer independently
// resolves the registered policy. Constructor success is not attestation of
// that configuration, Kubernetes RBAC, or physical capacity.
func NewServiceAccountFacilityAdmissionIssuer(apiURL, caPath, tokenPath string, policy FacilityAdmissionSourcePolicy, key ed25519.PrivateKey, bindings *PostgresKueueJobBindingStore) (*FacilityAdmissionIssuer, error) {
	if bindings == nil || bindings.usable() != nil || policy.Revoked ||
		len(key) != ed25519.PrivateKeySize || len(policy.PublicKey) != ed25519.PublicKeySize ||
		!bytes.Equal(key.Public().(ed25519.PublicKey), policy.PublicKey) ||
		policy.MaximumAge <= 0 || policy.MaximumAge > time.Minute ||
		policy.ValidFrom.IsZero() || !policy.ValidUntil.After(policy.ValidFrom) ||
		!validKubeName(policy.Namespace) || !validKubeName(policy.CheckName) || !validKubeName(policy.ClusterQueue) {
		return nil, ErrInvalidFacilityAdmissionEvidence
	}
	for _, id := range []string{policy.TenantID, policy.ProviderID, policy.ClusterScope, policy.SourceID, policy.KeyID} {
		if !validObservationLabel(id) {
			return nil, ErrInvalidFacilityAdmissionEvidence
		}
	}
	// Copy both slices; a later mutation of caller-owned key memory cannot
	// change the configured source identity or signer.
	policy.PublicKey = bytes.Clone(policy.PublicKey)
	signingKey := ed25519.PrivateKey(bytes.Clone(key))
	reader, err := NewServiceAccountKubernetesObservationReader(apiURL, caPath, tokenPath)
	if err != nil {
		return nil, err
	}
	return &FacilityAdmissionIssuer{reader: reader, bindings: bindings, policy: policy, key: signingKey}, nil
}

// IssueCreate accepts an operation journal observation from the trusted local
// caller and requires the independently stored immutable CREATE pin. The
// ledger must still compare the signed identity to current durable acceptance,
// allocation, source revocation and capacity in its own transaction.
func (i *FacilityAdmissionIssuer) IssueCreate(ctx context.Context, create operation.Operation) (SignedFacilityAdmissionObservation, error) {
	reject := func(err error) (SignedFacilityAdmissionObservation, error) {
		return SignedFacilityAdmissionObservation{}, err
	}
	if err := ctx.Err(); err != nil {
		return reject(err)
	}
	if i == nil || i.reader == nil || i.bindings == nil ||
		len(i.key) != ed25519.PrivateKeySize ||
		create.Validate() != nil || create.Kind != operation.Create || create.Status != operation.Succeeded ||
		create.TenantID != i.policy.TenantID || create.ProviderID != i.policy.ProviderID ||
		!validObservationLabel(create.AllocationID) || !validObservationLabel(create.ID) {
		return reject(ErrInvalidFacilityAdmissionEvidence)
	}
	started := time.Now().UTC()
	if started.Before(i.policy.ValidFrom) || !started.Before(i.policy.ValidUntil) {
		return reject(ErrInvalidFacilityAdmissionEvidence)
	}
	ctx, cancel := context.WithTimeout(ctx, i.policy.MaximumAge)
	defer cancel()
	req := Request{
		OperationID: create.ID, TenantID: create.TenantID, WorkloadID: create.WorkloadID,
		ProviderID: create.ProviderID, IdempotencyKey: create.IdempotencyKey, RequestDigest: create.RequestDigest,
		DesiredGeneration: create.Generation, Kind: create.Kind,
	}
	pin, found, err := i.bindings.GetCreatePinContext(ctx, i.policy.Namespace, req)
	if err != nil {
		return reject(err)
	}
	if !found || !sameRequest(pin.Request, req) || pin.Namespace != i.policy.Namespace ||
		!validKubeName(pin.Name) || !acceptableJobUID(pin.UID) ||
		create.ProviderResourceID != pin.Namespace+"/"+pin.Name || create.ProviderResourceUID != pin.UID {
		return reject(ErrInvalidFacilityAdmissionEvidence)
	}
	e, _, err := i.reader.observeJob(ctx, KubernetesJobQuery{
		TenantID: req.TenantID, WorkloadID: req.WorkloadID, DesiredGeneration: req.DesiredGeneration,
		Namespace: pin.Namespace, JobName: pin.Name, ExpectedJobUID: pin.UID,
	}, &req)
	if err != nil {
		return reject(err)
	}
	if err := AssessFacilityAdmissionPending(e, i.policy.CheckName, i.policy.ClusterQueue); err != nil {
		return reject(err)
	}
	if err := ctx.Err(); err != nil {
		return reject(err)
	}
	o := FacilityAdmissionObservation{
		Version: "ccp.kueue.facility-admission.v1", TenantID: create.TenantID, ProviderID: create.ProviderID,
		ClusterScope: i.policy.ClusterScope, SourceID: i.policy.SourceID, KeyID: i.policy.KeyID,
		AllocationID: create.AllocationID, CreateOperationID: create.ID, RequestDigest: create.RequestDigest,
		CheckName: i.policy.CheckName, ClusterQueue: i.policy.ClusterQueue, ObservedAt: started, Evidence: e,
	}
	s := SignedFacilityAdmissionObservation{Observation: o, Signature: ed25519.Sign(i.key, FacilityAdmissionSigningBytes(o))}
	if err := VerifyFacilityAdmissionSource(s, i.policy, time.Now().UTC()); err != nil {
		return reject(err)
	}
	return s, nil
}

func facilityCreateMetadataMatches(meta kubeMeta, req Request) bool {
	if meta.DeletionTimestamp != "" {
		return false
	}
	for k, want := range kueueJobAnnotations(req) {
		if meta.Annotations[k] != want {
			return false
		}
	}
	return true
}
