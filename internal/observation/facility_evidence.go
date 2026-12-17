package observation

import (
	"bytes"
	"crypto/ed25519"
	"slices"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

// BudgetTopologyDigest pins the complete provisioned facility-local host,
// rack, electrical/cooling domain and CDU routing content. Canonical route
// origins and resource identities are included, but credentials, TLS clients,
// and sensor data are not. The digest identifies declarations only: it does
// not attest physical wiring or source trust and is not a public endpoint.
func (t *FacilityTopology) BudgetTopologyDigest(facility string) (string, error) {
	if t == nil || !redfishID.MatchString(facility) || !redfishID.MatchString(t.revision) {
		return "", ErrFacilityTopologyInvalid
	}
	type hostRoute struct {
		Host                          hostidentity.ObservationScope
		Rack, Origin, Source, Chassis string
		PowerDomains, CoolingDomains  []string
	}
	type cduRoute struct {
		Origin, Source, CDU string
		CoolingDomains      []string
	}
	manifest := struct {
		Revision, Facility string
		Hosts              []hostRoute
		CDUs               []cduRoute
	}{Revision: t.revision, Facility: facility, Hosts: []hostRoute{}, CDUs: []cduRoute{}}
	for _, r := range t.routes {
		if r.FacilityID != facility {
			continue
		}
		h := r.Host
		for _, id := range []string{h.TenantID, h.ProviderID, h.HostID, h.ClusterScope, h.NodeUID} {
			if !redfishID.MatchString(id) {
				return "", ErrFacilityTopologyInvalid
			}
		}
		origin, ok := canonicalFacilityOrigin(r.Redfish.endpoint)
		if !ok || !utf8.ValidString(origin) {
			return "", ErrFacilityTopologyInvalid
		}
		manifest.Hosts = append(manifest.Hosts, hostRoute{Host: h, Rack: r.RackID, Origin: origin, Source: r.Redfish.sourceID, Chassis: r.Redfish.chassisID,
			PowerDomains: r.PowerDomainIDs, CoolingDomains: r.CoolingDomainIDs})
	}
	if len(manifest.Hosts) == 0 {
		return "", ErrFacilityTopologyInvalid
	}
	sort.Slice(manifest.Hosts, func(i, j int) bool {
		a, b := manifest.Hosts[i].Host, manifest.Hosts[j].Host
		if a.TenantID != b.TenantID {
			return a.TenantID < b.TenantID
		}
		if a.ProviderID != b.ProviderID {
			return a.ProviderID < b.ProviderID
		}
		return a.HostID < b.HostID
	})
	seen := map[[2]string]bool{}
	for k, rs := range t.cooling {
		if k.facility != facility {
			continue
		}
		for _, r := range rs {
			key := [2]string{r.Redfish.sourceID, r.Redfish.cduID}
			if seen[key] {
				continue
			} // Same configured CDU serves multiple domains.
			seen[key] = true
			origin, ok := canonicalFacilityOrigin(r.Redfish.endpoint)
			if !ok || !utf8.ValidString(origin) {
				return "", ErrFacilityTopologyInvalid
			}
			manifest.CDUs = append(manifest.CDUs, cduRoute{Origin: origin, Source: key[0], CDU: key[1], CoolingDomains: r.CoolingDomainIDs})
		}
	}
	sort.Slice(manifest.CDUs, func(i, j int) bool {
		a, b := manifest.CDUs[i], manifest.CDUs[j]
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		return a.CDU < b.CDU
	})
	payload, err := thermalSigningBytes("ccp/facility-budget-topology/v1\x00", manifest)
	if err != nil {
		return "", ErrFacilityTopologyInvalid
	}
	return thermalPayloadDigest(payload), nil
}

// PowerBudgetClaim binds the electrical declaration to the complete logical
// facility topology, not just its operator-supplied revision string.
type PowerBudgetClaim struct {
	KeyID          string
	Snapshot       PowerBudgetSnapshot
	TopologySHA256 string
}

// PowerDemandClaim binds the exact electrical budget and both separately
// authenticated cooling payloads to the same existing allocation fence.
// There is no circular signature dependency: cooling v1 remains unchanged.
type PowerDemandClaim struct {
	KeyID                                                  string
	Allocation                                             ThermalAllocationBinding
	BudgetSHA256, CoolingBudgetSHA256, CoolingDemandSHA256 string
	Demand                                                 PowerDemand
}

type SignedPowerEvidence struct {
	Budget                           PowerBudgetClaim
	Demand                           PowerDemandClaim
	BudgetSignature, DemandSignature []byte
}

type SignedCoolingEvidence struct {
	Budget                           ThermalBudgetClaim
	Demand                           ThermalDemandClaim
	BudgetSignature, DemandSignature []byte
}

// PowerEvidencePolicy is independently provisioned. The cooling policy
// supplies the shared current allocation, topology/facility and plan pins.
// Both policy sets must be freshly authorized for each assessment.
type PowerEvidencePolicy struct {
	TopologySHA256, BudgetRevision string
	Budget, Demand                 ThermalSignerPolicy
}

func PowerBudgetSigningBytes(c PowerBudgetClaim) ([]byte, error) {
	c.Snapshot.ObservedAt = c.Snapshot.ObservedAt.UTC()
	c.Snapshot.ExpiresAt = c.Snapshot.ExpiresAt.UTC()
	return thermalSigningBytes("ccp/power-budget/v1\x00", c)
}

func PowerDemandSigningBytes(c PowerDemandClaim) ([]byte, error) {
	c.Demand.ObservedAt = c.Demand.ObservedAt.UTC()
	c.Demand.ExpiresAt = c.Demand.ExpiresAt.UTC()
	return thermalSigningBytes("ccp/power-demand/v1\x00", c)
}

type FacilityEvidenceDigests struct {
	TopologySHA256                           string
	PowerBudgetSHA256, PowerDemandSHA256     string
	CoolingBudgetSHA256, CoolingDemandSHA256 string
}

type SignedPowerPayloads struct {
	BudgetPayload, BudgetSignature, DemandPayload, DemandSignature []byte
}

// VerifiedFacilityAssessment is an immutable, in-process advisory receipt.
// No reservation, ongoing key validity, physical readiness or dispatch grant
// follows from its existence or its FreshAt window.
type VerifiedFacilityAssessment struct {
	assessment FacilityBudgetAssessment
	cooling    VerifiedThermalAssessment
	digests    FacilityEvidenceDigests
	power      SignedPowerPayloads
	verifiedAt time.Time
	signers    [4]FacilitySignerAttribution
}

// FacilitySignerAttribution identifies the key and exact signed bytes checked
// during one historical evaluation. No current key authorization, private
// key, or independent durable key registry is implied.
type FacilitySignerAttribution struct {
	Role            string `json:"role"`
	AuthorityID     string `json:"authority_id"`
	KeyID           string `json:"key_id"`
	PublicKeySHA256 string `json:"public_key_sha256"`
	PayloadSHA256   string `json:"payload_sha256"`
	SignatureSHA256 string `json:"signature_sha256"`
}

func facilitySignerAttribution(role string, p ThermalSignerPolicy, payloadDigest string, signature []byte) FacilitySignerAttribution {
	return FacilitySignerAttribution{
		Role: role, AuthorityID: p.AuthorityID, KeyID: p.KeyID,
		PublicKeySHA256: thermalPayloadDigest(p.PublicKey), PayloadSHA256: payloadDigest,
		SignatureSHA256: thermalPayloadDigest(signature),
	}
}

// SignerAttributions returns immutable value-only fingerprints in fixed
// role order. They support attribution, not offline signature revalidation.
func (v VerifiedFacilityAssessment) SignerAttributions() [4]FacilitySignerAttribution {
	return v.signers
}

func (v VerifiedFacilityAssessment) Assessment() FacilityBudgetAssessment {
	if v.verifiedAt.IsZero() {
		return FacilityBudgetAssessment{Outcome: FacilityBudgetUnproven}
	}
	out := v.assessment
	out.Power.Constraints = slices.Clone(out.Power.Constraints)
	out.Power.HostCharges = slices.Clone(out.Power.HostCharges)
	out.Cooling = v.cooling.Assessment()
	return out
}

func (v VerifiedFacilityAssessment) Allocation() ThermalAllocationBinding {
	return v.cooling.Allocation()
}
func (v VerifiedFacilityAssessment) Digests() FacilityEvidenceDigests { return v.digests }
func (v VerifiedFacilityAssessment) FreshAt(now time.Time) bool {
	return !v.verifiedAt.IsZero() && !now.Before(v.verifiedAt) && now.Before(v.assessment.ExpiresAt)
}

func (v VerifiedFacilityAssessment) PowerEvidence() SignedPowerPayloads {
	return SignedPowerPayloads{BudgetPayload: slices.Clone(v.power.BudgetPayload), BudgetSignature: slices.Clone(v.power.BudgetSignature),
		DemandPayload: slices.Clone(v.power.DemandPayload), DemandSignature: slices.Clone(v.power.DemandSignature)}
}

// CoolingEvidence preserves the existing immutable thermal receipt (including
// the original signed thermal demand bytes) for subsequent shadow accounting.
func (v VerifiedFacilityAssessment) CoolingEvidence() VerifiedThermalAssessment { return v.cooling }

func independentFacilitySigners(a, b ThermalSignerPolicy) bool {
	return a.AuthorityID != b.AuthorityID && a.KeyID != b.KeyID && !bytes.Equal(a.PublicKey, b.PublicKey)
}

// AssessSignedFacilityBudget verifies all four declarations in the same
// evaluation against one topology instance and one independently provisioned
// current allocation binding. A power demand must sign the exact thermal
// budget/demand digests, so individually valid but mismatched declarations
// cannot be composed. Facility-vs-demand signer separation holds across both
// dimensions. This deliberately does not change the existing thermal-v1
// signatures, database writer, or any production admission authority.
func (t *FacilityTopology) AssessSignedFacilityBudget(now time.Time, power SignedPowerEvidence, p PowerEvidencePolicy,
	cooling SignedCoolingEvidence, c ThermalEvidencePolicy) (VerifiedFacilityAssessment, error) {
	fail := func() (VerifiedFacilityAssessment, error) {
		return VerifiedFacilityAssessment{}, ErrFacilityBudgetUnproven
	}
	b, d := power.Budget, power.Demand
	if t == nil || now.IsZero() || !c.Allocation.Valid() || d.Allocation != c.Allocation ||
		b.Snapshot.FacilityID != c.FacilityID || d.Demand.FacilityID != c.FacilityID ||
		b.Snapshot.TopologyRevision != c.TopologyRevision || d.Demand.TopologyRevision != c.TopologyRevision ||
		b.Snapshot.BudgetRevision != p.BudgetRevision || d.Demand.DemandRevision != c.DemandRevision ||
		len(power.BudgetSignature) != ed25519.SignatureSize || len(power.DemandSignature) != ed25519.SignatureSize ||
		!independentFacilitySigners(p.Budget, p.Demand) || !independentFacilitySigners(p.Budget, c.Demand) ||
		!independentFacilitySigners(c.Budget, p.Demand) {
		return fail()
	}
	topologyDigest, err := t.BudgetTopologyDigest(c.FacilityID)
	if err != nil || topologyDigest != p.TopologySHA256 || b.TopologySHA256 != topologyDigest {
		return fail()
	}
	be, bOK := thermalSignerExpiry(now, b.Snapshot.ObservedAt, b.Snapshot.ExpiresAt, b.Snapshot.AuthorityID, b.KeyID, p.Budget)
	de, dOK := thermalSignerExpiry(now, d.Demand.ObservedAt, d.Demand.ExpiresAt, d.Demand.AuthorityID, d.KeyID, p.Demand)
	if !bOK || !dOK {
		return fail()
	}
	// Validate structure/cardinality and exact host-set equality before
	// marshaling the power claims. Cooling signature validation also enforces
	// the signed ASCII HostIdentity and allocation tenant/provider scope.
	a, err := t.AssessFacilityBudget(now, b.Snapshot, d.Demand, cooling.Budget.Snapshot, cooling.Demand.Demand)
	if err != nil {
		return fail()
	}
	thermal, err := t.AssessSignedThermalBudget(now, cooling.Budget, cooling.BudgetSignature, cooling.Demand, cooling.DemandSignature, c)
	if err != nil {
		return fail()
	}
	cb, cd := thermal.Digests()
	if d.CoolingBudgetSHA256 != cb || d.CoolingDemandSHA256 != cd {
		return fail()
	}
	bp, err := PowerBudgetSigningBytes(b)
	if err != nil || !ed25519.Verify(p.Budget.PublicKey, bp, power.BudgetSignature) {
		return fail()
	}
	bDigest := thermalPayloadDigest(bp)
	if d.BudgetSHA256 != bDigest {
		return fail()
	}
	dp, err := PowerDemandSigningBytes(d)
	if err != nil || !ed25519.Verify(p.Demand.PublicKey, dp, power.DemandSignature) {
		return fail()
	}
	for _, deadline := range []time.Time{be, de} {
		if deadline.Before(a.Power.ExpiresAt) {
			a.Power.ExpiresAt = deadline
		}
	}
	a.Cooling = thermal.Assessment()
	a.ExpiresAt = a.Power.ExpiresAt
	if a.Cooling.ExpiresAt.Before(a.ExpiresAt) {
		a.ExpiresAt = a.Cooling.ExpiresAt
	}
	return VerifiedFacilityAssessment{assessment: a, cooling: thermal, verifiedAt: now,
		signers: [4]FacilitySignerAttribution{
			facilitySignerAttribution("power-budget", p.Budget, bDigest, power.BudgetSignature),
			facilitySignerAttribution("power-demand", p.Demand, thermalPayloadDigest(dp), power.DemandSignature),
			facilitySignerAttribution("cooling-budget", c.Budget, cb, cooling.BudgetSignature),
			facilitySignerAttribution("cooling-demand", c.Demand, cd, cooling.DemandSignature),
		},
		digests: FacilityEvidenceDigests{TopologySHA256: topologyDigest, PowerBudgetSHA256: bDigest, PowerDemandSHA256: thermalPayloadDigest(dp), CoolingBudgetSHA256: cb, CoolingDemandSHA256: cd},
		power:   SignedPowerPayloads{BudgetPayload: bp, BudgetSignature: slices.Clone(power.BudgetSignature), DemandPayload: dp, DemandSignature: slices.Clone(power.DemandSignature)}}, nil
}
