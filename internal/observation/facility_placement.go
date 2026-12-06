package observation

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"math"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

// HistoricalFacilityPlacement describes a single stored joint hold, not a new
// assessment. The signed payloads were verified at reservation; this checks
// canonical bytes, pinned digests, lineage and the persisted charge manifests.
// Historical keys and the full historical topology are not stored here.
// Consequently it does not reverify signature authenticity, reconstruct
// physical routing, establish present signer trust or authorize release.
type HistoricalFacilityPlacement struct {
	Binding                                                               ThermalAllocationBinding
	FacilityID, TopologyRevision, PowerBudgetRevision                     string
	Digests                                                               FacilityEvidenceDigests
	RecordedAt, EvidenceExpiresAt, PowerPinExpiresAt, CoolingPinExpiresAt time.Time
	PowerEvidence                                                         SignedPowerPayloads
	CoolingPayload, CoolingSignature                                      []byte
	PowerHosts                                                            []PowerHostCharge
	PowerCharges                                                          []PowerConstraintAssessment
	CoolingHosts                                                          []ThermalHostCharge
	CoolingCharges                                                        []ThermalConstraintAssessment
}

// CheckHistoricalFacilityPlacement validates the exact persisted joint
// declaration at its historical recording time, even after expiry. Scope
// totals are compared independently and never summed as a physical load.
func CheckHistoricalFacilityPlacement(h HistoricalFacilityPlacement) error {
	deny := ErrFacilityBudgetUnproven
	if !h.Binding.Valid() || !redfishID.MatchString(h.PowerBudgetRevision) ||
		!thermalDigest.MatchString(h.Digests.TopologySHA256) || h.RecordedAt.IsZero() ||
		!h.RecordedAt.Before(h.EvidenceExpiresAt) || h.EvidenceExpiresAt.After(h.PowerPinExpiresAt) ||
		h.EvidenceExpiresAt.After(h.CoolingPinExpiresAt) {
		return deny
	}
	if CheckHistoricalThermalPlacement(h.Binding.Scope, h.FacilityID, h.TopologyRevision,
		h.Digests.CoolingBudgetSHA256, h.Digests.CoolingDemandSHA256, h.CoolingPayload, h.CoolingSignature,
		h.CoolingHosts, h.CoolingCharges) != nil {
		return deny
	}
	// Thermal helper has already checked the prefix and canonical bytes.
	var cooling ThermalDemandClaim
	if json.Unmarshal(h.CoolingPayload[len("ccp/thermal-demand/v1\x00"):], &cooling) != nil || cooling.Allocation != h.Binding ||
		!redfishID.MatchString(cooling.KeyID) ||
		!validBudgetDeclaration(h.RecordedAt, cooling.Demand.ObservedAt, cooling.Demand.ExpiresAt, cooling.Demand.DemandRevision, cooling.Demand.AuthorityID, cooling.Demand.EvidenceID) ||
		h.EvidenceExpiresAt.After(cooling.Demand.ExpiresAt) {
		return deny
	}
	e := h.PowerEvidence
	const budgetPrefix = "ccp/power-budget/v1\x00"
	const demandPrefix = "ccp/power-demand/v1\x00"
	if len(e.BudgetSignature) != ed25519.SignatureSize || len(e.DemandSignature) != ed25519.SignatureSize ||
		!bytes.HasPrefix(e.BudgetPayload, []byte(budgetPrefix)) || !bytes.HasPrefix(e.DemandPayload, []byte(demandPrefix)) ||
		thermalPayloadDigest(e.BudgetPayload) != h.Digests.PowerBudgetSHA256 ||
		thermalPayloadDigest(e.DemandPayload) != h.Digests.PowerDemandSHA256 {
		return deny
	}
	var budget PowerBudgetClaim
	var demand PowerDemandClaim
	if json.Unmarshal(e.BudgetPayload[len(budgetPrefix):], &budget) != nil || json.Unmarshal(e.DemandPayload[len(demandPrefix):], &demand) != nil {
		return deny
	}
	bp, berr := PowerBudgetSigningBytes(budget)
	dp, derr := PowerDemandSigningBytes(demand)
	b, d := budget.Snapshot, demand.Demand
	if berr != nil || derr != nil || !bytes.Equal(bp, e.BudgetPayload) || !bytes.Equal(dp, e.DemandPayload) ||
		!redfishID.MatchString(budget.KeyID) || !redfishID.MatchString(demand.KeyID) ||
		budget.TopologySHA256 != h.Digests.TopologySHA256 || demand.Allocation != h.Binding ||
		demand.BudgetSHA256 != h.Digests.PowerBudgetSHA256 || demand.CoolingBudgetSHA256 != h.Digests.CoolingBudgetSHA256 ||
		demand.CoolingDemandSHA256 != h.Digests.CoolingDemandSHA256 ||
		b.FacilityID != h.FacilityID || d.FacilityID != h.FacilityID || b.TopologyRevision != h.TopologyRevision || d.TopologyRevision != h.TopologyRevision ||
		b.BudgetRevision != h.PowerBudgetRevision || d.DemandRevision != cooling.Demand.DemandRevision ||
		!validBudgetDeclaration(h.RecordedAt, b.ObservedAt, b.ExpiresAt, b.BudgetRevision, b.AuthorityID, b.EvidenceID) ||
		!validBudgetDeclaration(h.RecordedAt, d.ObservedAt, d.ExpiresAt, d.DemandRevision, d.AuthorityID, d.EvidenceID) ||
		h.EvidenceExpiresAt.After(b.ExpiresAt) || h.EvidenceExpiresAt.After(d.ExpiresAt) {
		return deny
	}

	// Exact host set and rack agreement with the historical cooling
	// manifest; electrical and thermal upper bounds may differ.
	racks := make(map[hostidentity.ObservationScope]string)
	for _, c := range h.CoolingHosts {
		racks[c.Host] = c.RackID
	}
	expected := make(map[hostidentity.ObservationScope]int64)
	for _, host := range d.Hosts {
		if racks[host.Host] == "" || expected[host.Host] != 0 || host.UpperWatts <= 0 {
			return deny
		}
		expected[host.Host] = host.UpperWatts
	}
	if len(expected) != len(racks) || len(expected) == 0 {
		return deny
	}
	limits := make(map[PowerConstraintScope]PowerBudgetLimit)
	for _, l := range b.Limits {
		if !validHistoricalPowerScope(l.Scope) || l.EnvelopeWatts < 0 || l.CommittedWatts < 0 {
			return deny
		}
		if _, duplicate := limits[l.Scope]; duplicate {
			return deny
		}
		limits[l.Scope] = l
	}
	seen := make(map[hostidentity.ObservationScope]map[PowerConstraintScope]bool)
	totals := make(map[PowerConstraintScope]int64)
	for _, c := range h.PowerHosts {
		_, hasLimit := limits[c.Scope]
		if c.Watts <= 0 || expected[c.Host] != c.Watts || !hasLimit ||
			(c.Scope.Kind == PowerConstraintRack && c.Scope.ID != racks[c.Host]) ||
			totals[c.Scope] > math.MaxInt64-c.Watts {
			return deny
		}
		scopes := seen[c.Host]
		if scopes == nil {
			scopes = make(map[PowerConstraintScope]bool)
			seen[c.Host] = scopes
		}
		if scopes[c.Scope] {
			return deny
		}
		scopes[c.Scope] = true
		totals[c.Scope] += c.Watts
	}
	for host := range expected {
		scopes := seen[host]
		if !scopes[PowerConstraintScope{Kind: PowerConstraintFacility}] ||
			!scopes[PowerConstraintScope{Kind: PowerConstraintRack, ID: racks[host]}] {
			return deny
		}
		feed := false
		for s := range scopes {
			feed = feed || s.Kind == PowerConstraintDomain
		}
		if !feed {
			return deny
		}
	}
	if len(totals) != len(h.PowerCharges) {
		return deny
	}
	for _, c := range h.PowerCharges {
		l := limits[c.Scope]
		if c.DemandWatts <= 0 || totals[c.Scope] != c.DemandWatts ||
			c.DemandWatts > max(int64(0), l.EnvelopeWatts-l.CommittedWatts) {
			return deny
		}
		delete(totals, c.Scope)
	}
	if len(totals) != 0 {
		return deny
	}
	return nil
}

func validHistoricalPowerScope(s PowerConstraintScope) bool {
	switch s.Kind {
	case PowerConstraintFacility:
		return s.ID == ""
	case PowerConstraintRack, PowerConstraintDomain:
		return redfishID.MatchString(s.ID)
	default:
		return false
	}
}
