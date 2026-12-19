package observation

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"time"
)

// ThermalAllocationScope identifies one existing authorized CCP allocation,
// not a physical host assignment or a grant.
type ThermalAllocationScope struct {
	TenantID, ProjectID, WorkloadID, AllocationID, ProviderID, PoolID string
}

// ThermalAllocationBinding fences an unchanged pending CREATE. The caller
// must resolve this independently from CCP's current authoritative state.
type ThermalAllocationBinding struct {
	Scope                                                         ThermalAllocationScope
	WorkloadRequestDigest, CreateOperationID, CreateRequestDigest string
	Generation, WorkloadVersion, AllocationVersion                int64
	CreateVersion                                                 uint64
}

var thermalDigest = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

func (s ThermalAllocationScope) Valid() bool {
	for _, id := range []string{s.TenantID, s.ProjectID, s.WorkloadID, s.AllocationID, s.ProviderID, s.PoolID} {
		if !redfishID.MatchString(id) {
			return false
		}
	}
	return true
}

func (b ThermalAllocationBinding) Valid() bool {
	return b.Scope.Valid() && thermalDigest.MatchString(b.WorkloadRequestDigest) &&
		redfishID.MatchString(b.CreateOperationID) && thermalDigest.MatchString(b.CreateRequestDigest) &&
		b.Generation > 0 && b.WorkloadVersion > 0 && b.AllocationVersion > 0 && b.CreateVersion == 1
}

type ThermalBudgetClaim struct {
	KeyID    string
	Snapshot ThermalBudgetSnapshot
}

type ThermalDemandClaim struct {
	KeyID        string
	Allocation   ThermalAllocationBinding
	BudgetSHA256 string // Exact domain-separated budget signing bytes.
	Demand       ThermalDemand
}

// ThermalSignerPolicy is independently provisioned by a trusted operator, not
// obtained from a claim. A fresh policy/revocation lookup is required for each
// evaluation. The bounded age is separate from the claim's own expiry.
type ThermalSignerPolicy struct {
	AuthorityID, KeyID    string
	PublicKey             ed25519.PublicKey
	ValidFrom, ValidUntil time.Time
	MaxAge                time.Duration
}

// ThermalEvidencePolicy pins exact revisions and the independently read
// allocation binding. It is not a tenant-facing input or a durable key store.
type ThermalEvidencePolicy struct {
	FacilityID, TopologyRevision, BudgetRevision, DemandRevision string
	Allocation                                                   ThermalAllocationBinding
	Budget, Demand                                               ThermalSignerPolicy
}

// The v1 payload is domain prefix + Go struct JSON (including ordered arrays
// and UTC RFC3339Nano timestamps). Validated ASCII IDs prevent lossy JSON
// string replacement. Do not re-order an already signed declaration.
func thermalSigningBytes(domain string, value any) ([]byte, error) {
	b, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return append([]byte(domain), b...), nil
}

func ThermalBudgetSigningBytes(c ThermalBudgetClaim) ([]byte, error) {
	c.Snapshot.ObservedAt = c.Snapshot.ObservedAt.UTC()
	c.Snapshot.ExpiresAt = c.Snapshot.ExpiresAt.UTC()
	return thermalSigningBytes("ccp/thermal-budget/v1\x00", c)
}

func ThermalDemandSigningBytes(c ThermalDemandClaim) ([]byte, error) {
	c.Demand.ObservedAt = c.Demand.ObservedAt.UTC()
	c.Demand.ExpiresAt = c.Demand.ExpiresAt.UTC()
	return thermalSigningBytes("ccp/thermal-demand/v1\x00", c)
}

func thermalPayloadDigest(payload []byte) string {
	sum := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func thermalSignerExpiry(now, observed, expires time.Time, authority, keyID string, p ThermalSignerPolicy) (time.Time, bool) {
	if !redfishID.MatchString(authority) || !redfishID.MatchString(keyID) ||
		authority != p.AuthorityID || keyID != p.KeyID || len(p.PublicKey) != ed25519.PublicKeySize ||
		p.ValidFrom.IsZero() || !p.ValidFrom.Before(p.ValidUntil) || observed.Before(p.ValidFrom) ||
		p.MaxAge <= 0 || p.MaxAge > time.Hour || now.Before(p.ValidFrom) ||
		!now.Before(p.ValidUntil) || observed.After(now) || observed.IsZero() {
		return time.Time{}, false
	}
	bound := expires
	for _, deadline := range []time.Time{p.ValidUntil, observed.Add(p.MaxAge)} {
		if deadline.Before(bound) {
			bound = deadline
		}
	}
	return bound, now.Before(bound)
}

// VerifiedThermalAssessment is an in-process, immutable advisory result.
// Its time window does not prove allocation/key/revision currency after
// verification. It carries no authorization, reservation or safety permit.
type VerifiedThermalAssessment struct {
	assessment                     ThermalBudgetAssessment
	allocation                     ThermalAllocationBinding
	budgetSHA256, demandSHA256     string
	verifiedAt                     time.Time
	demandPayload, demandSignature []byte
}

func (v VerifiedThermalAssessment) Assessment() ThermalBudgetAssessment {
	if v.verifiedAt.IsZero() {
		return ThermalBudgetAssessment{Outcome: ThermalBudgetUnproven}
	}
	out := v.assessment
	out.Constraints = slices.Clone(out.Constraints)
	out.HostCharges = slices.Clone(out.HostCharges)
	return out
}

func (v VerifiedThermalAssessment) Allocation() ThermalAllocationBinding { return v.allocation }

func (v VerifiedThermalAssessment) Digests() (budget, demand string) {
	return v.budgetSHA256, v.demandSHA256
}

// DemandEvidence returns independent copies of the exact domain-separated
// signed demand bytes and signature. This is historical evidence, not a
// currently trusted public key or an independent placement attestation.
func (v VerifiedThermalAssessment) DemandEvidence() (payload, signature []byte) {
	return slices.Clone(v.demandPayload), slices.Clone(v.demandSignature)
}

func (v VerifiedThermalAssessment) FreshAt(now time.Time) bool {
	return !v.verifiedAt.IsZero() && !now.Before(v.verifiedAt) && now.Before(v.assessment.ExpiresAt)
}

// AssessSignedThermalBudget verifies two independently scoped signatures,
// then evaluates the verified declarations against immutable topology. The
// demand binds the exact budget payload and authoritative allocation identity.
// The signer must independently validate physical limits, placement and pool
// membership; this method does not verify physical claims or key revocation.
func (t *FacilityTopology) AssessSignedThermalBudget(now time.Time,
	b ThermalBudgetClaim, bSignature []byte, d ThermalDemandClaim, dSignature []byte,
	p ThermalEvidencePolicy) (VerifiedThermalAssessment, error) {
	fail := func() (VerifiedThermalAssessment, error) {
		return VerifiedThermalAssessment{}, ErrThermalBudgetUnproven
	}
	if t == nil || now.IsZero() || !p.Allocation.Valid() || d.Allocation != p.Allocation ||
		b.Snapshot.FacilityID != p.FacilityID || d.Demand.FacilityID != p.FacilityID ||
		t.revision != p.TopologyRevision || b.Snapshot.TopologyRevision != p.TopologyRevision ||
		d.Demand.TopologyRevision != p.TopologyRevision || b.Snapshot.BudgetRevision != p.BudgetRevision ||
		d.Demand.DemandRevision != p.DemandRevision || p.Budget.AuthorityID == p.Demand.AuthorityID ||
		p.Budget.KeyID == p.Demand.KeyID || bytes.Equal(p.Budget.PublicKey, p.Demand.PublicKey) ||
		len(bSignature) != ed25519.SignatureSize || len(dSignature) != ed25519.SignatureSize ||
		len(d.Demand.Hosts) == 0 || len(d.Demand.Hosts) > len(t.routes) {
		return fail()
	}
	// All host identity strings in the signing contract must be losslessly
	// encoded and bounded; enforce the same ASCII identifier contract as routes.
	for _, h := range d.Demand.Hosts {
		if h.Host.TenantID != p.Allocation.Scope.TenantID || h.Host.ProviderID != p.Allocation.Scope.ProviderID {
			return fail()
		}
		for _, id := range []string{h.Host.TenantID, h.Host.ProviderID, h.Host.HostID, h.Host.ClusterScope, h.Host.NodeUID} {
			if !redfishID.MatchString(id) {
				return fail()
			}
		}
	}
	bExpiry, bOK := thermalSignerExpiry(now, b.Snapshot.ObservedAt, b.Snapshot.ExpiresAt, b.Snapshot.AuthorityID, b.KeyID, p.Budget)
	dExpiry, dOK := thermalSignerExpiry(now, d.Demand.ObservedAt, d.Demand.ExpiresAt, d.Demand.AuthorityID, d.KeyID, p.Demand)
	if !bOK || !dOK {
		return fail()
	}
	// Structural validation also bounds claim cardinality by provisioned
	// topology before signing/marshaling. No unsigned result is returned.
	assessment, err := t.AssessThermalBudget(now, b.Snapshot, d.Demand)
	if err != nil {
		return fail()
	}
	bPayload, err := ThermalBudgetSigningBytes(b)
	if err != nil || !ed25519.Verify(p.Budget.PublicKey, bPayload, bSignature) {
		return fail()
	}
	digest := thermalPayloadDigest(bPayload)
	if d.BudgetSHA256 != digest {
		return fail()
	}
	dPayload, err := ThermalDemandSigningBytes(d)
	if err != nil || !ed25519.Verify(p.Demand.PublicKey, dPayload, dSignature) {
		return fail()
	}
	for _, expiry := range []time.Time{bExpiry, dExpiry} {
		if expiry.Before(assessment.ExpiresAt) {
			assessment.ExpiresAt = expiry
		}
	}
	return VerifiedThermalAssessment{assessment: assessment, allocation: p.Allocation,
		budgetSHA256: digest, demandSHA256: thermalPayloadDigest(dPayload), verifiedAt: now,
		demandPayload: dPayload, demandSignature: slices.Clone(dSignature)}, nil
}
