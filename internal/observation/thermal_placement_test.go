package observation

import (
	"crypto/ed25519"
	"errors"
	"slices"
	"testing"
)

func TestSignedThermalHistoricalPlacementExactHostContributions(t *testing.T) {
	f := signedThermal(t)
	v, err := f.assess()
	if err != nil {
		t.Fatal(err)
	}
	a := v.Assessment()
	budget, demand := v.Digests()
	payload, sig := v.DemandEvidence()
	// One host uses two domains and two CDUs: shared CDU contributes
	// once per host, not once for each traversed cooling domain.
	if len(a.HostCharges) != 8 {
		t.Fatalf("unexpected contributions %+v", a.HostCharges)
	}
	var count, watts int64
	for _, h := range a.HostCharges {
		if h.Scope == (ThermalConstraintScope{Kind: ThermalConstraintCDU, SourceID: "source-shared", CDUID: "shared"}) {
			count++
			watts += h.Watts
		}
	}
	if count != 2 || watts != 16000 {
		t.Fatalf("shared CDU host coverage %d %d", count, watts)
	}
	check := func(hosts []ThermalHostCharge, constraints []ThermalConstraintAssessment, payload, sig []byte) error {
		return CheckHistoricalThermalPlacement(v.Allocation().Scope, a.FacilityID, a.TopologyRevision, budget, demand,
			payload, sig, hosts, constraints)
	}
	if err := check(a.HostCharges, a.Constraints, payload, sig); err != nil {
		t.Fatal(err)
	}
	// Original inputs and accessor copies must not modify the verified
	// receipt, including the exact signed payload and signature.
	f.d.Demand.Hosts[0].UpperWatts++
	f.dSig[0] ^= 1
	a.HostCharges[0].Watts++
	payload[0] ^= 1
	sig[0] ^= 1
	a = v.Assessment()
	payload, sig = v.DemandEvidence()
	if err := check(a.HostCharges, a.Constraints, payload, sig); err != nil {
		t.Fatalf("verified placement changed through mutable input: %v", err)
	}
	if !ed25519.Verify(f.p.Demand.PublicKey, payload, sig) {
		t.Fatal("retained signature was mutated")
	}
	for _, tc := range []struct {
		name string
		edit func(*[]ThermalHostCharge, *[]ThermalConstraintAssessment, *[]byte, *[]byte)
	}{
		{"missing-host-scope", func(h *[]ThermalHostCharge, _ *[]ThermalConstraintAssessment, _, _ *[]byte) { *h = (*h)[1:] }},
		{"duplicate-host-scope", func(h *[]ThermalHostCharge, _ *[]ThermalConstraintAssessment, _, _ *[]byte) { *h = append(*h, (*h)[0]) }},
		{"foreign-node-uid", func(h *[]ThermalHostCharge, _ *[]ThermalConstraintAssessment, _, _ *[]byte) {
			(*h)[0].Host.NodeUID = "replacement"
		}},
		{"foreign-tenant", func(h *[]ThermalHostCharge, _ *[]ThermalConstraintAssessment, _, _ *[]byte) {
			(*h)[0].Host.TenantID = "other"
		}},
		{"changed-watts", func(h *[]ThermalHostCharge, _ *[]ThermalConstraintAssessment, _, _ *[]byte) { (*h)[0].Watts++ }},
		{"inconsistent-rack", func(h *[]ThermalHostCharge, _ *[]ThermalConstraintAssessment, _, _ *[]byte) { (*h)[0].RackID = "other" }},
		{"malformed-constraint", func(h *[]ThermalHostCharge, _ *[]ThermalConstraintAssessment, _, _ *[]byte) {
			(*h)[0].Scope.DomainID = "wrong"
		}},
		{"missing-aggregate", func(_ *[]ThermalHostCharge, c *[]ThermalConstraintAssessment, _, _ *[]byte) { *c = (*c)[1:] }},
		{"wrong-aggregate", func(_ *[]ThermalHostCharge, c *[]ThermalConstraintAssessment, _, _ *[]byte) { (*c)[0].DemandWatts++ }},
		{"duplicate-aggregate", func(_ *[]ThermalHostCharge, c *[]ThermalConstraintAssessment, _, _ *[]byte) { (*c)[1] = (*c)[0] }},
		{"changed-payload", func(_ *[]ThermalHostCharge, _ *[]ThermalConstraintAssessment, p, _ *[]byte) { (*p)[0] ^= 1 }},
		{"missing-signature", func(_ *[]ThermalHostCharge, _ *[]ThermalConstraintAssessment, _, s *[]byte) { *s = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, c, p, s := slices.Clone(a.HostCharges), slices.Clone(a.Constraints), slices.Clone(payload), slices.Clone(sig)
			tc.edit(&h, &c, &p, &s)
			if err := check(h, c, p, s); !errors.Is(err, ErrThermalBudgetUnproven) {
				t.Fatalf("inconsistent historical evidence accepted: %v", err)
			}
		})
	}
	other := v.Allocation().Scope
	other.AllocationID = "other"
	if err := CheckHistoricalThermalPlacement(other, a.FacilityID, a.TopologyRevision, budget, demand, payload, sig, a.HostCharges, a.Constraints); !errors.Is(err, ErrThermalBudgetUnproven) {
		t.Fatal("foreign Allocation accepted")
	}
}
