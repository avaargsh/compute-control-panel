package provider

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"time"
)

// ErrInvalidFacilityAdmissionEvidence denotes an unauthenticated, stale or
// out-of-scope source assertion, not a claim about physical GPU readiness.
var ErrInvalidFacilityAdmissionEvidence = errors.New("invalid facility admission source evidence")

// FacilityAdmissionObservation is an adapter assertion, not a signature
// emitted by Kubernetes. ObservedAt is the START of the bounded API read;
// stamping it at completion would hide time spent reading a stale snapshot.
// The registered signer must obtain the evidence from its configured cluster,
// not from a tenant request or a previously cached candidate result.
type FacilityAdmissionObservation struct {
	Version           string
	TenantID          string
	ProviderID        string
	ClusterScope      string
	SourceID          string
	KeyID             string
	AllocationID      string
	CreateOperationID string
	RequestDigest     string
	CheckName         string
	ClusterQueue      string
	ObservedAt        time.Time
	Evidence          KueueJobEvidence
}

type SignedFacilityAdmissionObservation struct {
	Observation FacilityAdmissionObservation
	Signature   []byte
}

// FacilityAdmissionSourcePolicy must be loaded from an independently
// provisioned registry, never from the signed assertion or API caller.
type FacilityAdmissionSourcePolicy struct {
	TenantID     string
	ProviderID   string
	ClusterScope string
	Namespace    string
	SourceID     string
	KeyID        string
	CheckName    string
	ClusterQueue string
	PublicKey    ed25519.PublicKey
	ValidFrom    time.Time
	ValidUntil   time.Time
	MaximumAge   time.Duration
	Revoked      bool
}

// FacilityAdmissionSigningBytes is the fixed-field v1 adapter contract.
// The complete native snapshot (including both opaque Kubernetes versions,
// conditions, quota assignments and Pending check list) is covered. This
// neither issues an assertion nor grants the signer Kubernetes write access.
func FacilityAdmissionSigningBytes(o FacilityAdmissionObservation) []byte {
	b, err := json.Marshal(o)
	if err != nil {
		return nil
	}
	return append([]byte("CCP:Kueue:FacilityAdmissionObservation:v1\n"), b...)
}

// VerifyFacilityAdmissionSource validates only registered source scope,
// signature and read age. It deliberately has no Ready or mutation output.
// The repository also binds the exact CREATE and checks live capacity in
// the same transaction, with the database clock after lock acquisition.
func VerifyFacilityAdmissionSource(s SignedFacilityAdmissionObservation, p FacilityAdmissionSourcePolicy, now time.Time) error {
	o := s.Observation
	if o.Version != "ccp.kueue.facility-admission.v1" || p.Revoked ||
		len(p.PublicKey) != ed25519.PublicKeySize || len(s.Signature) != ed25519.SignatureSize ||
		p.MaximumAge <= 0 || p.MaximumAge > time.Minute ||
		p.ValidFrom.IsZero() || !p.ValidUntil.After(p.ValidFrom) || now.IsZero() ||
		o.ObservedAt.IsZero() || o.ObservedAt.Before(p.ValidFrom) || o.ObservedAt.After(now) ||
		!now.Before(p.ValidUntil) || now.Sub(o.ObservedAt) >= p.MaximumAge ||
		o.TenantID != p.TenantID || o.ProviderID != p.ProviderID || o.ClusterScope != p.ClusterScope ||
		o.SourceID != p.SourceID || o.KeyID != p.KeyID ||
		o.CheckName != p.CheckName || o.ClusterQueue != p.ClusterQueue ||
		o.Evidence.TenantID != p.TenantID || o.Evidence.Job.Namespace != p.Namespace ||
		!validObservationLabel(o.AllocationID) || !validObservationLabel(o.CreateOperationID) ||
		!validObservationLabel(o.RequestDigest) {
		return ErrInvalidFacilityAdmissionEvidence
	}
	for _, id := range []string{p.TenantID, p.ProviderID, p.ClusterScope, p.SourceID, p.KeyID} {
		if !validObservationLabel(id) {
			return ErrInvalidFacilityAdmissionEvidence
		}
	}
	if !validKubeName(p.Namespace) || !validKubeName(p.CheckName) || !validKubeName(p.ClusterQueue) {
		return ErrInvalidFacilityAdmissionEvidence
	}
	signingBytes := FacilityAdmissionSigningBytes(o)
	if signingBytes == nil || !ed25519.Verify(p.PublicKey, signingBytes, s.Signature) {
		return ErrInvalidFacilityAdmissionEvidence
	}
	return nil
}
