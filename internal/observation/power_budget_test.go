package observation

import (
	"errors"
	"math"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func jointBudgetFixture(t *testing.T) (*FacilityTopology, PowerBudgetSnapshot, PowerDemand, ThermalBudgetSnapshot, ThermalDemand, time.Time) {
	t.Helper()
	topology, thermal, heat, now, _ := budgetFixture(t)
	power := PowerBudgetSnapshot{
		TopologyRevision: thermal.TopologyRevision, FacilityID: thermal.FacilityID,
		BudgetRevision: "power-budget-1", AuthorityID: "power-owner", EvidenceID: "power-review-1",
		ObservedAt: now.Add(-time.Second), ExpiresAt: now.Add(time.Minute),
		Limits: []PowerBudgetLimit{
			{Scope: PowerConstraintScope{Kind: PowerConstraintFacility}, EnvelopeWatts: 60000, CommittedWatts: 20000},
			{Scope: PowerConstraintScope{Kind: PowerConstraintRack, ID: "rack-1"}, EnvelopeWatts: 25000, CommittedWatts: 5000},
			{Scope: PowerConstraintScope{Kind: PowerConstraintDomain, ID: "pdu-a"}, EnvelopeWatts: 20000, CommittedWatts: 8000},
			{Scope: PowerConstraintScope{Kind: PowerConstraintDomain, ID: "pdu-b"}, EnvelopeWatts: 30000, CommittedWatts: 10000},
		},
	}
	demand := PowerDemand{
		TopologyRevision: heat.TopologyRevision, FacilityID: heat.FacilityID, DemandRevision: heat.DemandRevision,
		AuthorityID: "power-profile-owner", EvidenceID: "power-profile-1",
		ObservedAt: now.Add(-time.Second), ExpiresAt: now.Add(20 * time.Second),
		Hosts: []HostPowerDemand{{Host: heat.Hosts[0].Host, UpperWatts: 7500}, {Host: heat.Hosts[1].Host, UpperWatts: 7500}},
	}
	return topology, power, demand, thermal, heat, now
}

func powerConstraint(t *testing.T, got PowerBudgetAssessment, scope PowerConstraintScope) PowerConstraintAssessment {
	t.Helper()
	for _, c := range got.Constraints {
		if c.Scope == scope {
			return c
		}
	}
	t.Fatalf("missing constraint %+v", scope)
	return PowerConstraintAssessment{}
}

func TestPowerBudgetSharedFeedAndRack(t *testing.T) {
	topology, budget, demand, _, _, now := jointBudgetFixture(t)
	got, err := topology.AssessPowerBudget(now, budget, demand)
	if err != nil || got.Outcome != PowerBudgetExceeded || got.Admitted || len(got.Constraints) != 4 || len(got.HostCharges) != 8 {
		t.Fatalf("wrong batch result: %+v %v", got, err)
	}
	for _, scope := range []PowerConstraintScope{{Kind: PowerConstraintFacility}, {Kind: PowerConstraintRack, ID: "rack-1"}, {Kind: PowerConstraintDomain, ID: "pdu-b"}} {
		c := powerConstraint(t, got, scope)
		if c.DemandWatts != 15000 || !c.Fits {
			t.Fatalf("incorrect charge for %+v: %+v", scope, c)
		}
	}
	pdu := powerConstraint(t, got, PowerConstraintScope{Kind: PowerConstraintDomain, ID: "pdu-a"})
	if pdu.DemandWatts != 15000 || pdu.RemainingWatts != 12000 || pdu.Fits {
		t.Fatalf("shared feed overcommit not detected: %+v", pdu)
	}
	if !got.ExpiresAt.Equal(demand.ExpiresAt) || got.BudgetEvidenceID != budget.EvidenceID || got.DemandEvidenceID != demand.EvidenceID {
		t.Fatalf("lost expiry or provenance: %+v", got)
	}
	for _, h := range demand.Hosts {
		one := demand
		one.Hosts = []HostPowerDemand{h}
		result, err := topology.AssessPowerBudget(now, budget, one)
		if err != nil || result.Outcome != PowerBudgetWithinDeclared || result.Admitted {
			t.Fatalf("single host should fit without admission: %+v %v", result, err)
		}
	}
	slices.Reverse(budget.Limits)
	slices.Reverse(demand.Hosts)
	reordered, err := topology.AssessPowerBudget(now, budget, demand)
	if err != nil || !reflect.DeepEqual(got, reordered) {
		t.Fatalf("nondeterministic assessment: %+v %v", reordered, err)
	}
}

func TestPowerBudgetExactAndClosedEnvelope(t *testing.T) {
	topology, budget, demand, _, _, now := jointBudgetFixture(t)
	for _, tc := range []struct {
		envelope, committed, remaining int64
		fits                           bool
	}{{23000, 8000, 15000, true}, {22999, 8000, 14999, false}, {100, 200, 0, false}, {0, 0, 0, false}} {
		budget.Limits[2].EnvelopeWatts, budget.Limits[2].CommittedWatts = tc.envelope, tc.committed
		got, err := topology.AssessPowerBudget(now, budget, demand)
		c := powerConstraint(t, got, budget.Limits[2].Scope)
		if err != nil || c.Fits != tc.fits || c.RemainingWatts != tc.remaining || got.Admitted ||
			(got.Outcome == PowerBudgetWithinDeclared) != tc.fits {
			t.Fatalf("limit mismatch: %+v %v", got, err)
		}
	}
}

func TestPowerBudgetRejectsIncompleteEvidence(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(*PowerBudgetSnapshot, *PowerDemand, time.Time)
	}{
		{"absent rack", func(b *PowerBudgetSnapshot, d *PowerDemand, n time.Time) { b.Limits = slices.Delete(b.Limits, 1, 2) }},
		{"absent parent feed", func(b *PowerBudgetSnapshot, d *PowerDemand, n time.Time) { b.Limits = b.Limits[:3] }},
		{"absent facility", func(b *PowerBudgetSnapshot, d *PowerDemand, n time.Time) { b.Limits = b.Limits[1:] }},
		{"duplicate scope", func(b *PowerBudgetSnapshot, d *PowerDemand, n time.Time) { b.Limits[3] = b.Limits[2] }},
		{"unknown feed", func(b *PowerBudgetSnapshot, d *PowerDemand, n time.Time) { b.Limits[3].Scope.ID = "foreign-pdu" }},
		{"malformed facility scope", func(b *PowerBudgetSnapshot, d *PowerDemand, n time.Time) { b.Limits[0].Scope.ID = "dc-1" }},
		{"expired budget", func(b *PowerBudgetSnapshot, d *PowerDemand, n time.Time) { b.ExpiresAt = n }},
		{"future demand", func(b *PowerBudgetSnapshot, d *PowerDemand, n time.Time) { d.ObservedAt = n.Add(time.Second) }},
		{"absent evidence", func(b *PowerBudgetSnapshot, d *PowerDemand, n time.Time) { d.EvidenceID = "" }},
		{"wrong topology", func(b *PowerBudgetSnapshot, d *PowerDemand, n time.Time) { b.TopologyRevision = "old" }},
		{"wrong facility", func(b *PowerBudgetSnapshot, d *PowerDemand, n time.Time) { d.FacilityID = "other" }},
		{"successor Node", func(b *PowerBudgetSnapshot, d *PowerDemand, n time.Time) { d.Hosts[0].Host.NodeUID = "new" }},
		{"foreign tenant", func(b *PowerBudgetSnapshot, d *PowerDemand, n time.Time) { d.Hosts[0].Host.TenantID = "foreign" }},
		{"duplicate host", func(b *PowerBudgetSnapshot, d *PowerDemand, n time.Time) { d.Hosts[1] = d.Hosts[0] }},
		{"empty demand", func(b *PowerBudgetSnapshot, d *PowerDemand, n time.Time) { d.Hosts = nil }},
		{"zero demand", func(b *PowerBudgetSnapshot, d *PowerDemand, n time.Time) { d.Hosts[0].UpperWatts = 0 }},
		{"negative committed", func(b *PowerBudgetSnapshot, d *PowerDemand, n time.Time) { b.Limits[0].CommittedWatts = -1 }},
		{"negative envelope", func(b *PowerBudgetSnapshot, d *PowerDemand, n time.Time) { b.Limits[0].EnvelopeWatts = -1 }},
		{"overflow", func(b *PowerBudgetSnapshot, d *PowerDemand, n time.Time) { d.Hosts[0].UpperWatts = math.MaxInt64 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			topology, budget, demand, _, _, now := jointBudgetFixture(t)
			tc.alter(&budget, &demand, now)
			got, err := topology.AssessPowerBudget(now, budget, demand)
			if !errors.Is(err, ErrPowerBudgetUnproven) || got.Outcome != PowerBudgetUnproven || len(got.Constraints) != 0 || len(got.HostCharges) != 0 || got.Admitted {
				t.Fatalf("unproven power input accepted: %+v %v", got, err)
			}
		})
	}
}

func TestJointFacilityBudgetRequiresBothIndependentConstraints(t *testing.T) {
	topology, power, draw, cool, heat, now := jointBudgetFixture(t)
	for _, tc := range []struct {
		name                           string
		powerEnvelope, coolingEnvelope int64
		want                           FacilityBudgetOutcome
	}{
		{"both pass", 23000, 24000, FacilityBudgetWithinDeclared},
		{"power only fails", 22999, 24000, FacilityBudgetExceeded},
		{"cooling only fails", 23000, 23999, FacilityBudgetExceeded},
		{"both fail", 22999, 23999, FacilityBudgetExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			power.Limits[2].EnvelopeWatts, cool.Limits[3].EnvelopeWatts = tc.powerEnvelope, tc.coolingEnvelope
			got, err := topology.AssessFacilityBudget(now, power, draw, cool, heat)
			if err != nil || got.Outcome != tc.want || got.Admitted || got.Power.Admitted || got.Cooling.Admitted ||
				!got.ExpiresAt.Equal(draw.ExpiresAt) || len(got.Power.Constraints) != 4 || len(got.Cooling.Constraints) != 5 {
				t.Fatalf("incorrect joint decision: %+v %v", got, err)
			}
			// Power and cooling independently charge 15 and 16 kW, not a 31 kW combined constraint.
			if powerConstraint(t, got.Power, power.Limits[0].Scope).DemandWatts != 15000 ||
				constraintResult(t, got.Cooling, cool.Limits[0].Scope).DemandWatts != 16000 {
				t.Fatalf("independent dimensions collapsed: %+v", got)
			}
		})
	}
	slices.Reverse(heat.Hosts)
	if _, err := topology.AssessFacilityBudget(now, power, draw, cool, heat); err != nil {
		t.Fatalf("order-dependent host match: %v", err)
	}
}

func TestJointFacilityBudgetRejectsUnmatchedOrUnprovenPlan(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(*PowerDemand, *ThermalBudgetSnapshot, *ThermalDemand, time.Time)
	}{
		{"smaller thermal host set", func(p *PowerDemand, b *ThermalBudgetSnapshot, h *ThermalDemand, n time.Time) { h.Hosts = h.Hosts[:1] }},
		{"smaller power host set", func(p *PowerDemand, b *ThermalBudgetSnapshot, h *ThermalDemand, n time.Time) { p.Hosts = p.Hosts[:1] }},
		{"different plan revision", func(p *PowerDemand, b *ThermalBudgetSnapshot, h *ThermalDemand, n time.Time) {
			h.DemandRevision = "different"
		}},
		{"stale cooling budget", func(p *PowerDemand, b *ThermalBudgetSnapshot, h *ThermalDemand, n time.Time) { b.ExpiresAt = n }},
		{"stale power demand", func(p *PowerDemand, b *ThermalBudgetSnapshot, h *ThermalDemand, n time.Time) { p.ExpiresAt = n }},
		{"replacement node", func(p *PowerDemand, b *ThermalBudgetSnapshot, h *ThermalDemand, n time.Time) {
			h.Hosts[0].Host.NodeUID = "new"
		}},
		{"duplicate thermal host", func(p *PowerDemand, b *ThermalBudgetSnapshot, h *ThermalDemand, n time.Time) { h.Hosts[1] = h.Hosts[0] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			topology, power, draw, cool, heat, now := jointBudgetFixture(t)
			tc.alter(&draw, &cool, &heat, now)
			got, err := topology.AssessFacilityBudget(now, power, draw, cool, heat)
			if !errors.Is(err, ErrFacilityBudgetUnproven) || got.Outcome != FacilityBudgetUnproven || got.Admitted || len(got.Power.Constraints) != 0 || len(got.Cooling.Constraints) != 0 {
				t.Fatalf("partial joint result: %+v %v", got, err)
			}
		})
	}
}

func TestPowerBudgetSharedUpstreamAcrossTenantsAndRacks(t *testing.T) {
	var requests atomic.Int32
	a := labFacilityRoute(t, labServer(t, &requests))
	a.PowerDomainIDs = []string{"upstream", "a-feed"}
	b := labFacilityRoute(t, labServer(t, &requests))
	b.Host.TenantID, b.Host.HostID, b.Host.NodeUID = "tenant-b", "host-b", "node-b"
	b.Redfish.sourceID, b.RackID = "bmc-b", "rack-2"
	b.PowerDomainIDs = []string{"upstream", "b-feed"}
	foreign := labFacilityRoute(t, labServer(t, &requests))
	foreign.Host.HostID, foreign.Host.NodeUID = "foreign-host", "foreign-node"
	foreign.Redfish.sourceID, foreign.FacilityID = "bmc-foreign", "dc-2"
	foreign.PowerDomainIDs = []string{"upstream", "foreign-feed"}
	topology, err := NewFacilityTopology("rev-1", []FacilityHostRoute{a, b, foreign}, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	budget := PowerBudgetSnapshot{TopologyRevision: "rev-1", FacilityID: "dc-1", BudgetRevision: "rev-b", AuthorityID: "owner", EvidenceID: "declared-lab", ObservedAt: now, ExpiresAt: now.Add(time.Minute),
		Limits: []PowerBudgetLimit{
			{Scope: PowerConstraintScope{Kind: PowerConstraintFacility}, EnvelopeWatts: 20000},
			{Scope: PowerConstraintScope{Kind: PowerConstraintRack, ID: "rack-1"}, EnvelopeWatts: 8000},
			{Scope: PowerConstraintScope{Kind: PowerConstraintRack, ID: "rack-2"}, EnvelopeWatts: 8000},
			{Scope: PowerConstraintScope{Kind: PowerConstraintDomain, ID: "a-feed"}, EnvelopeWatts: 8000},
			{Scope: PowerConstraintScope{Kind: PowerConstraintDomain, ID: "b-feed"}, EnvelopeWatts: 8000},
			{Scope: PowerConstraintScope{Kind: PowerConstraintDomain, ID: "upstream"}, EnvelopeWatts: 12000},
		},
	}
	demand := PowerDemand{TopologyRevision: "rev-1", FacilityID: "dc-1", DemandRevision: "rev-d", AuthorityID: "profile", EvidenceID: "lab-profile", ObservedAt: now, ExpiresAt: now.Add(time.Minute),
		Hosts: []HostPowerDemand{{Host: a.Host, UpperWatts: 7000}, {Host: b.Host, UpperWatts: 7000}}}
	got, err := topology.AssessPowerBudget(now, budget, demand)
	if err != nil || got.Outcome != PowerBudgetExceeded || requests.Load() != 0 {
		t.Fatalf("shared upstream missed: %+v %v", got, err)
	}
	for _, limit := range budget.Limits {
		c := powerConstraint(t, got, limit.Scope)
		switch {
		case limit.Scope.ID == "upstream":
			if c.DemandWatts != 14000 || c.Fits {
				t.Fatalf("wrong upstream sum: %+v", c)
			}
		case limit.Scope.Kind == PowerConstraintFacility:
			if c.DemandWatts != 14000 || !c.Fits {
				t.Fatalf("wrong facility sum: %+v", c)
			}
		default:
			if c.DemandWatts != 7000 || !c.Fits {
				t.Fatalf("wrong rack/feed sum: %+v", c)
			}
		}
	}
	demand.Hosts[1].Host = foreign.Host
	if got, err := topology.AssessPowerBudget(now, budget, demand); !errors.Is(err, ErrPowerBudgetUnproven) || len(got.Constraints) != 0 {
		t.Fatalf("borrowed foreign facility: %+v %v", got, err)
	}
	demand.Hosts = demand.Hosts[:1]
	demand.Hosts[0].UpperWatts = math.MaxInt64
	for i := range budget.Limits {
		budget.Limits[i].EnvelopeWatts = math.MaxInt64
	}
	got, err = topology.AssessPowerBudget(now, budget, demand)
	if err != nil || got.Outcome != PowerBudgetWithinDeclared || len(got.Constraints) != 4 || got.Admitted || requests.Load() != 0 {
		t.Fatalf("max representable demand rejected: %+v %v", got, err)
	}
}

func TestJointFacilityBudgetRejectsDifferentValidHostSetsAndCapsExpiry(t *testing.T) {
	topology, power, draw, cool, heat, now := jointBudgetFixture(t)
	draw.Hosts, heat.Hosts = draw.Hosts[:1], heat.Hosts[1:]
	if p, err := topology.AssessPowerBudget(now, power, draw); err != nil || p.Outcome != PowerBudgetWithinDeclared {
		t.Fatalf("invalid test fixture: %+v %v", p, err)
	}
	if h, err := topology.AssessThermalBudget(now, cool, heat); err != nil || h.Outcome != ThermalBudgetWithinDeclared {
		t.Fatalf("invalid test fixture: %+v %v", h, err)
	}
	if got, err := topology.AssessFacilityBudget(now, power, draw, cool, heat); !errors.Is(err, ErrFacilityBudgetUnproven) ||
		len(got.Power.Constraints) != 0 || len(got.Cooling.Constraints) != 0 {
		t.Fatalf("joined differing valid host sets: %+v %v", got, err)
	}
	heat.Hosts[0].Host = draw.Hosts[0].Host
	cool.ExpiresAt = now.Add(time.Second)
	got, err := topology.AssessFacilityBudget(now, power, draw, cool, heat)
	if err != nil || got.Outcome != FacilityBudgetWithinDeclared || !got.ExpiresAt.Equal(cool.ExpiresAt) || got.Admitted {
		t.Fatalf("did not cap joint validity: %+v %v", got, err)
	}
}
