package provider

import (
	"context"
	"net/http"
)

// KueueV1Beta2QueueCandidate is an isolated, pinned read-only compatibility
// observer. It deliberately does not implement the legacy queue/release reader
// methods and is not wired to reconciliation or Allocation transitions.
type KueueV1Beta2QueueCandidate struct {
	reader *KubernetesObservationReader
}

// KueueV1Beta2QueueBindingCandidate and KueueV1Beta2QuotaClearedCandidate
// are structural evidence with an explicit API pin, not signed receipts.
// Queue idleness is not device release, capacity return or billing finality.
type KueueV1Beta2QueueBindingCandidate struct {
	APIVersion string
	Binding    KueueQueueBindingEvidence
}

type KueueV1Beta2QuotaClearedCandidate struct {
	APIVersion  string
	Observation KueueQuotaClearedObservation
}

func NewKueueV1Beta2QueueCandidate(apiURL string, client *http.Client) (*KueueV1Beta2QueueCandidate, error) {
	reader, err := newKubernetesObservationReaderForVersion(apiURL, client, KueueAPIV1Beta2)
	if err != nil {
		return nil, err
	}
	return &KueueV1Beta2QueueCandidate{reader: reader}, nil
}

func NewServiceAccountKueueV1Beta2QueueCandidate(apiURL, caPath, tokenPath string) (*KueueV1Beta2QueueCandidate, error) {
	reader, err := newServiceAccountKubernetesObservationReaderForVersion(apiURL, caPath, tokenPath, KueueAPIV1Beta2)
	if err != nil {
		return nil, err
	}
	return &KueueV1Beta2QueueCandidate{reader: reader}, nil
}

func (r *KubernetesObservationReader) validKueueCandidateObjectType(apiVersion, kind, expectedKind string) bool {
	return r.kueueAPIVersion == KueueAPIV1Beta1 ||
		(r.kueueAPIVersion == KueueAPIV1Beta2 && apiVersion == "kueue.x-k8s.io/v1beta2" && kind == expectedKind)
}

func (c *KueueV1Beta2QueueCandidate) ReadBinding(ctx context.Context, query KueueQueueBindingQuery) (KueueV1Beta2QueueBindingCandidate, error) {
	if c == nil || c.reader == nil || c.reader.kueueAPIVersion != KueueAPIV1Beta2 {
		return KueueV1Beta2QueueBindingCandidate{}, ErrInvalidKueueObservation
	}
	binding, err := c.reader.observeQueueBinding(ctx, query)
	if err != nil {
		return KueueV1Beta2QueueBindingCandidate{}, err
	}
	return KueueV1Beta2QueueBindingCandidate{APIVersion: KueueAPIV1Beta2, Binding: binding}, nil
}

// ReadQuotaCleared requires a previous pinned reservation. The caller must
// independently authenticate and preserve that prior evidence; neither the
// API pin nor this result is a trusted release receipt.
func (c *KueueV1Beta2QueueCandidate) ReadQuotaCleared(ctx context.Context, prior KueueV1Beta2QueueBindingCandidate) (KueueV1Beta2QuotaClearedCandidate, error) {
	if c == nil || c.reader == nil || c.reader.kueueAPIVersion != KueueAPIV1Beta2 || prior.APIVersion != KueueAPIV1Beta2 {
		return KueueV1Beta2QuotaClearedCandidate{}, ErrInvalidKueueObservation
	}
	observation, err := c.reader.observeKueueQuotaCleared(ctx, prior.Binding)
	if err != nil {
		return KueueV1Beta2QuotaClearedCandidate{}, err
	}
	return KueueV1Beta2QuotaClearedCandidate{APIVersion: KueueAPIV1Beta2, Observation: observation}, nil
}
