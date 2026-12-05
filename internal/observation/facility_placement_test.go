package observation

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"
)

func historicalJointFixture(t *testing.T) HistoricalFacilityPlacement {
	t.Helper()
	f := signedJoint(t)
	f.b.Snapshot.Limits[2].EnvelopeWatts = 23000
	f.thermal.b.Snapshot.Limits[3].EnvelopeWatts = 24000
	f.thermal.sign(t, true)
	f.sign(t, true, true)
	v, err := f.assess()
	if err != nil || v.Assessment().Outcome != FacilityBudgetWithinDeclared {
		t.Fatalf("signed fixture: %v", err)
	}
	a := v.Assessment()
	cp, cs := v.CoolingEvidence().DemandEvidence()
	return HistoricalFacilityPlacement{
		Binding: v.Allocation(), FacilityID: a.Cooling.FacilityID, TopologyRevision: a.Cooling.TopologyRevision,
		PowerBudgetRevision: a.Power.BudgetRevision, Digests: v.Digests(), RecordedAt: f.thermal.now,
		EvidenceExpiresAt: a.ExpiresAt, PowerPinExpiresAt: f.b.Snapshot.ExpiresAt, CoolingPinExpiresAt: f.thermal.b.Snapshot.ExpiresAt,
		PowerEvidence: v.PowerEvidence(), CoolingPayload: cp, CoolingSignature: cs, PowerHosts: a.Power.HostCharges,
		PowerCharges: a.Power.Constraints, CoolingHosts: a.Cooling.HostCharges, CoolingCharges: a.Cooling.Constraints,
	}
}

func TestHistoricalFacilityPlacement(t *testing.T) {
	h := historicalJointFixture(t)
	if err := CheckHistoricalFacilityPlacement(h); err != nil {
		t.Fatalf("valid historical signed hold: %v", err)
	}
	// Historical checks do not use wall time, so expired claims remain
	// recoverable. Structural checking cannot establish signature trust.
	// The actual reservation path verified those signatures before writing.
	for _, tc := range []struct {
		name string
		edit func(*HistoricalFacilityPlacement)
	}{
		{"foreign allocation", func(h *HistoricalFacilityPlacement) { h.Binding.Scope.AllocationID = "other" }},
		{"changed create operation", func(h *HistoricalFacilityPlacement) { h.Binding.CreateOperationID = "other" }},
		{"changed generation", func(h *HistoricalFacilityPlacement) { h.Binding.Generation++ }},
		{"changed historical version", func(h *HistoricalFacilityPlacement) { h.Binding.WorkloadVersion++ }},
		{"changed request digest", func(h *HistoricalFacilityPlacement) {
			h.Binding.CreateRequestDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		}},
		{"foreign facility", func(h *HistoricalFacilityPlacement) { h.FacilityID = "other" }},
		{"revision drift", func(h *HistoricalFacilityPlacement) { h.TopologyRevision = "other" }},
		{"power budget revision", func(h *HistoricalFacilityPlacement) { h.PowerBudgetRevision = "other" }},
		{"power topology digest", func(h *HistoricalFacilityPlacement) { h.Digests.TopologySHA256 = h.Digests.PowerBudgetSHA256 }},
		{"power budget digest", func(h *HistoricalFacilityPlacement) { h.Digests.PowerBudgetSHA256 = h.Digests.PowerDemandSHA256 }},
		{"power demand digest", func(h *HistoricalFacilityPlacement) { h.Digests.PowerDemandSHA256 = h.Digests.PowerBudgetSHA256 }},
		{"cooling budget digest", func(h *HistoricalFacilityPlacement) { h.Digests.CoolingBudgetSHA256 = h.Digests.CoolingDemandSHA256 }},
		{"power payload changed", func(h *HistoricalFacilityPlacement) { h.PowerEvidence.DemandPayload[0] ^= 1 }},
		{"power budget payload changed", func(h *HistoricalFacilityPlacement) { h.PowerEvidence.BudgetPayload[0] ^= 1 }},
		{"signature missing", func(h *HistoricalFacilityPlacement) { h.PowerEvidence.DemandSignature = nil }},
		{"budget signature missing", func(h *HistoricalFacilityPlacement) { h.PowerEvidence.BudgetSignature = nil }},
		{"cooling signature missing", func(h *HistoricalFacilityPlacement) { h.CoolingSignature = nil }},
		{"power evidence expired at creation", func(h *HistoricalFacilityPlacement) { h.RecordedAt = h.EvidenceExpiresAt }},
		{"recorded before declarations", func(h *HistoricalFacilityPlacement) { h.RecordedAt = h.RecordedAt.Add(-time.Hour) }},
		{"power pin shortened", func(h *HistoricalFacilityPlacement) { h.PowerPinExpiresAt = h.RecordedAt }},
		{"cooling pin shortened", func(h *HistoricalFacilityPlacement) { h.CoolingPinExpiresAt = h.RecordedAt }},
		{"expired hold extended past signed window", func(h *HistoricalFacilityPlacement) {
			h.EvidenceExpiresAt = h.RecordedAt.Add(time.Hour)
			h.PowerPinExpiresAt = h.EvidenceExpiresAt
			h.CoolingPinExpiresAt = h.EvidenceExpiresAt
		}},
		{"missing power host scope", func(h *HistoricalFacilityPlacement) { h.PowerHosts = h.PowerHosts[1:] }},
		{"duplicate power host scope", func(h *HistoricalFacilityPlacement) { h.PowerHosts = append(h.PowerHosts, h.PowerHosts[0]) }},
		{"wrong power host uid", func(h *HistoricalFacilityPlacement) { h.PowerHosts[0].Host.NodeUID = "other" }},
		{"wrong power host watts", func(h *HistoricalFacilityPlacement) { h.PowerHosts[0].Watts++ }},
		{"wrong electrical rack", func(h *HistoricalFacilityPlacement) {
			for i := range h.PowerHosts {
				if h.PowerHosts[i].Scope.Kind == PowerConstraintRack {
					h.PowerHosts[i].Scope.ID = "other"
					break
				}
			}
		}},
		{"missing power aggregate", func(h *HistoricalFacilityPlacement) { h.PowerCharges = h.PowerCharges[1:] }},
		{"wrong power aggregate", func(h *HistoricalFacilityPlacement) { h.PowerCharges[0].DemandWatts++ }},
		{"duplicate power aggregate", func(h *HistoricalFacilityPlacement) { h.PowerCharges[1] = h.PowerCharges[0] }},
		{"cooling aggregate drift", func(h *HistoricalFacilityPlacement) { h.CoolingCharges[0].DemandWatts++ }},
		{"cooling host rack drift", func(h *HistoricalFacilityPlacement) {
			for i := range h.CoolingHosts {
				h.CoolingHosts[i].RackID = "other"
			}
		}},
		{"noncanonical power demand with updated hash", func(h *HistoricalFacilityPlacement) {
			h.PowerEvidence.DemandPayload = append(h.PowerEvidence.DemandPayload, ' ')
			h.Digests.PowerDemandSHA256 = thermalPayloadDigest(h.PowerEvidence.DemandPayload)
		}},
		{"canonical power demand bound to wrong cooling demand", func(h *HistoricalFacilityPlacement) {
			var d PowerDemandClaim
			if err := json.Unmarshal(h.PowerEvidence.DemandPayload[len("ccp/power-demand/v1\x00"):], &d); err != nil {
				panic(err)
			}
			d.CoolingDemandSHA256 = h.Digests.CoolingBudgetSHA256
			h.PowerEvidence.DemandPayload, _ = PowerDemandSigningBytes(d)
			h.Digests.PowerDemandSHA256 = thermalPayloadDigest(h.PowerEvidence.DemandPayload)
		}},
		{"all domain scopes omitted consistently", func(h *HistoricalFacilityPlacement) {
			h.PowerHosts = slices.DeleteFunc(h.PowerHosts, func(c PowerHostCharge) bool { return c.Scope.Kind == PowerConstraintDomain })
			h.PowerCharges = slices.DeleteFunc(h.PowerCharges, func(c PowerConstraintAssessment) bool { return c.Scope.Kind == PowerConstraintDomain })
		}},
		{"all rack scopes omitted consistently", func(h *HistoricalFacilityPlacement) {
			h.PowerHosts = slices.DeleteFunc(h.PowerHosts, func(c PowerHostCharge) bool { return c.Scope.Kind == PowerConstraintRack })
			h.PowerCharges = slices.DeleteFunc(h.PowerCharges, func(c PowerConstraintAssessment) bool { return c.Scope.Kind == PowerConstraintRack })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := historicalJointFixture(t)
			tc.edit(&h)
			if err := CheckHistoricalFacilityPlacement(h); !errors.Is(err, ErrFacilityBudgetUnproven) {
				t.Fatalf("inconsistent historical evidence accepted: %v", err)
			}
		})
	}
}
