package observation

import (
	"errors"
	"math"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

func budgetFixture(t *testing.T) (*FacilityTopology, ThermalBudgetSnapshot, ThermalDemand, time.Time, *atomic.Int32) {
	t.Helper()
	requests := new(atomic.Int32)
	a := labFacilityRoute(t, labServer(t, requests))
	a.CoolingDomainIDs = []string{"domain-a", "domain-b"}
	b := labFacilityRoute(t, labServer(t, requests))
	b.Host.HostID = "host-b"
	b.Host.NodeUID = "node-b-uid"
	b.Redfish.sourceID = "bmc-second"
	b.CoolingDomainIDs = []string{"domain-b"}
	c := coolingServer(t, "shared", 200, requests, time.Minute)
	other := coolingServer(t, "local", 200, requests, time.Minute)
	topology, err := NewFacilityTopology("rev-1", []FacilityHostRoute{a, b}, []FacilityCDURoute{
		{FacilityID: "dc-1", CoolingDomainIDs: []string{"domain-a", "domain-b"}, Redfish: c},
		{FacilityID: "dc-1", CoolingDomainIDs: []string{"domain-a"}, Redfish: other},
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	budget := ThermalBudgetSnapshot{
		TopologyRevision: "rev-1", FacilityID: "dc-1", BudgetRevision: "budget-1", AuthorityID: "facility-owner", EvidenceID: "facility-review-1", ObservedAt: now.Add(-time.Second), ExpiresAt: now.Add(time.Minute),
		Limits: []ThermalBudgetLimit{
			{Scope: ThermalConstraintScope{Kind: ThermalConstraintFacility}, EnvelopeWatts: 60000, CommittedWatts: 20000},
			{Scope: ThermalConstraintScope{Kind: ThermalConstraintDomain, DomainID: "domain-a"}, EnvelopeWatts: 30000, CommittedWatts: 10000},
			{Scope: ThermalConstraintScope{Kind: ThermalConstraintDomain, DomainID: "domain-b"}, EnvelopeWatts: 40000, CommittedWatts: 10000},
			{Scope: ThermalConstraintScope{Kind: ThermalConstraintCDU, SourceID: "source-shared", CDUID: "shared"}, EnvelopeWatts: 20000, CommittedWatts: 8000},
			{Scope: ThermalConstraintScope{Kind: ThermalConstraintCDU, SourceID: "source-local", CDUID: "local"}, EnvelopeWatts: 20000, CommittedWatts: 2000},
		},
	}
	demand := ThermalDemand{
		TopologyRevision: "rev-1", FacilityID: "dc-1", DemandRevision: "workload-plan-1", AuthorityID: "profile-owner", EvidenceID: "profile-test-1", ObservedAt: now.Add(-time.Second), ExpiresAt: now.Add(30 * time.Second),
		Hosts: []HostThermalDemand{{Host: a.Host, UpperWatts: 8000}, {Host: b.Host, UpperWatts: 8000}},
	}
	return topology, budget, demand, now, requests
}

func constraintResult(t *testing.T, result ThermalBudgetAssessment, scope ThermalConstraintScope) ThermalConstraintAssessment {
	t.Helper()
	for _, c := range result.Constraints {
		if c.Scope == scope {
			return c
		}
	}
	t.Fatalf("missing constraint %+v", scope)
	return ThermalConstraintAssessment{}
}

func TestThermalBudgetSharedCDUIsOneConstraint(t *testing.T) {
	topology, budget, demand, now, requests := budgetFixture(t)
	got, err := topology.AssessThermalBudget(now, budget, demand)
	if err != nil || got.Outcome != ThermalBudgetExceeded || len(got.Constraints) != 5 || got.Admitted {
		t.Fatalf("wrong result: %+v %v", got, err)
	}
	shared := constraintResult(t, got, ThermalConstraintScope{Kind: ThermalConstraintCDU, SourceID: "source-shared", CDUID: "shared"})
	if shared.DemandWatts != 16000 || shared.RemainingWatts != 12000 || shared.Fits {
		t.Fatalf("shared CDU undercounted: %+v", shared)
	}
	for _, scope := range []ThermalConstraintScope{
		{Kind: ThermalConstraintFacility},
		{Kind: ThermalConstraintDomain, DomainID: "domain-b"},
	} {
		c := constraintResult(t, got, scope)
		if c.DemandWatts != 16000 || !c.Fits {
			t.Fatalf("wrong aggregate: %+v", c)
		}
	}
	for _, scope := range []ThermalConstraintScope{
		{Kind: ThermalConstraintDomain, DomainID: "domain-a"},
		{Kind: ThermalConstraintCDU, SourceID: "source-local", CDUID: "local"},
	} {
		c := constraintResult(t, got, scope)
		if c.DemandWatts != 8000 || !c.Fits {
			t.Fatalf("wrong local bound: %+v", c)
		}
	}
	if got.BudgetRevision != budget.BudgetRevision || got.BudgetEvidenceID != budget.EvidenceID || got.BudgetAuthorityID != budget.AuthorityID ||
		got.DemandRevision != demand.DemandRevision || got.DemandEvidenceID != demand.EvidenceID || !got.ExpiresAt.Equal(demand.ExpiresAt) || requests.Load() != 0 {
		t.Fatalf("lost provenance or performed I/O: %+v", got)
	}
	// Each single request fits independently; that is NOT a reservation. Batch
	// evaluation detects the competing demand against the same physical CDU.
	for _, h := range demand.Hosts {
		single := demand
		single.Hosts = []HostThermalDemand{h}
		one, err := topology.AssessThermalBudget(now, budget, single)
		if err != nil || one.Outcome != ThermalBudgetWithinDeclared || one.Admitted {
			t.Fatalf("single evaluation: %+v %v", one, err)
		}
	}
	// Determinism irrespective of input order, without mutating original inputs.
	slices.Reverse(budget.Limits)
	slices.Reverse(demand.Hosts)
	repeat, err := topology.AssessThermalBudget(now, budget, demand)
	if err != nil || !reflect.DeepEqual(repeat, got) {
		t.Fatalf("nondeterministic assessment: %+v %v", repeat, err)
	}
}

func TestThermalBudgetExactLimitAndOvercommitted(t *testing.T) {
	topology, budget, demand, now, _ := budgetFixture(t)
	budget.Limits[3].EnvelopeWatts = 24000
	got, err := topology.AssessThermalBudget(now, budget, demand)
	if err != nil || got.Outcome != ThermalBudgetWithinDeclared || got.Admitted {
		t.Fatalf("exact limit: %+v %v", got, err)
	}
	budget.Limits[3].EnvelopeWatts = 7000 // existing commitment exceeds revised envelope
	got, err = topology.AssessThermalBudget(now, budget, demand)
	c := constraintResult(t, got, budget.Limits[3].Scope)
	if err != nil || got.Outcome != ThermalBudgetExceeded || c.RemainingWatts != 0 || c.Fits {
		t.Fatalf("overcommit clamped incorrectly: %+v %v", got, err)
	}
	budget.Limits[3].EnvelopeWatts = 0
	budget.Limits[3].CommittedWatts = 0
	got, err = topology.AssessThermalBudget(now, budget, demand)
	if err != nil || got.Outcome != ThermalBudgetExceeded {
		t.Fatalf("explicit closed envelope: %+v %v", got, err)
	}
}

func TestThermalBudgetRejectsUnprovenAndAmbiguousInput(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(*ThermalBudgetSnapshot, *ThermalDemand, time.Time)
	}{
		{"expired budget", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) { b.ExpiresAt = n }},
		{"expired demand", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) { d.ExpiresAt = n }},
		{"future budget", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) { b.ObservedAt = n.Add(time.Second) }},
		{"future demand", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) { d.ObservedAt = n.Add(time.Second) }},
		{"unproven budget", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) { b.AuthorityID = "" }},
		{"unproven demand", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) { d.EvidenceID = "" }},
		{"wrong topology", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) { b.TopologyRevision = "rev-old" }},
		{"wrong facility", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) { d.FacilityID = "dc-2" }},
		{"wrong node", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) { d.Hosts[0].Host.NodeUID = "replacement" }},
		{"wrong tenant", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) { d.Hosts[0].Host.TenantID = "tenant-b" }},
		{"missing facility", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) { b.Limits = b.Limits[1:] }},
		{"missing local", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) {
			b.Limits = slices.Delete(b.Limits, 1, 2)
		}},
		{"missing shared", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) {
			b.Limits = slices.Delete(b.Limits, 3, 4)
		}},
		{"duplicate limit", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) {
			b.Limits = append(b.Limits, b.Limits[3])
		}},
		{"unknown CDU", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) { b.Limits[3].Scope.CDUID = "unknown" }},
		{"ambiguous scope", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) { b.Limits[0].Scope.DomainID = "domain-a" }},
		{"negative envelope", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) { b.Limits[3].EnvelopeWatts = -1 }},
		{"negative committed", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) { b.Limits[3].CommittedWatts = -1 }},
		{"duplicate host", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) { d.Hosts = append(d.Hosts, d.Hosts[0]) }},
		{"empty demand", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) { d.Hosts = nil }},
		{"zero heat demand", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) { d.Hosts[0].UpperWatts = 0 }},
		{"overflow", func(b *ThermalBudgetSnapshot, d *ThermalDemand, n time.Time) { d.Hosts[0].UpperWatts = math.MaxInt64 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			topology, budget, demand, now, requests := budgetFixture(t)
			tc.alter(&budget, &demand, now)
			got, err := topology.AssessThermalBudget(now, budget, demand)
			if !errors.Is(err, ErrThermalBudgetUnproven) || got.Outcome != ThermalBudgetUnproven || got.Admitted || len(got.Constraints) != 0 || requests.Load() != 0 {
				t.Fatalf("unproven input accepted: %+v %v", got, err)
			}
		})
	}
}

func TestThermalBudgetRejectsHostWithoutCoolingRoute(t *testing.T) {
	var requests atomic.Int32
	route := labFacilityRoute(t, labServer(t, &requests))
	route.CoolingDomainIDs = []string{"unobserved"}
	topology, err := NewFacilityTopology("rev-1", []FacilityHostRoute{route}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, budget, demand, now, _ := budgetFixture(t)
	budget.Limits = []ThermalBudgetLimit{
		{Scope: ThermalConstraintScope{Kind: ThermalConstraintFacility}, EnvelopeWatts: 100},
		{Scope: ThermalConstraintScope{Kind: ThermalConstraintDomain, DomainID: "unobserved"}, EnvelopeWatts: 100},
	}
	demand.Hosts = []HostThermalDemand{{Host: route.Host, UpperWatts: 1}}
	got, err := topology.AssessThermalBudget(now, budget, demand)
	if !errors.Is(err, ErrThermalBudgetUnproven) || got.Admitted || requests.Load() != 0 {
		t.Fatalf("missing topology accepted: %+v %v", got, err)
	}
	// Unbound provider/cluster/node combinations cannot be used to choose scope.
	demand.Hosts[0].Host = hostidentity.ObservationScope{}
	if got, err := topology.AssessThermalBudget(now, budget, demand); !errors.Is(err, ErrThermalBudgetUnproven) || got.Admitted {
		t.Fatal("invalid host accepted")
	}
}

func TestThermalBudgetScopesAreFacilityAndSourceSpecific(t *testing.T) {
	topology, budget, demand, now, requests := budgetFixture(t)
	routes := make([]FacilityHostRoute, 0, len(topology.routes)+1)
	for _, r := range topology.routes {
		routes = append(routes, r)
	}
	foreign := labFacilityRoute(t, labServer(t, requests))
	foreign.FacilityID = "dc-2"
	foreign.Host.HostID = "host-foreign"
	foreign.Host.NodeUID = "node-foreign"
	foreign.Redfish.sourceID = "bmc-foreign"
	foreign.CoolingDomainIDs = []string{"domain-b"}
	routes = append(routes, foreign)
	shared := topology.cooling[facilityCoolingKey{"dc-1", "domain-b"}][0]
	local := topology.cooling[facilityCoolingKey{"dc-1", "domain-a"}][0]
	if local.Redfish.cduID != "local" {
		t.Fatal("fixture ordering changed")
	}
	sameID := coolingServer(t, "shared", 200, requests, time.Minute)
	sameID.sourceID = "source-independent"
	foreignCDU := coolingServer(t, "foreign", 200, requests, time.Minute)
	topology, err := NewFacilityTopology("rev-1", routes, []FacilityCDURoute{
		shared, local,
		{FacilityID: "dc-1", CoolingDomainIDs: []string{"domain-a"}, Redfish: sameID},
		{FacilityID: "dc-2", CoolingDomainIDs: []string{"domain-b"}, Redfish: foreignCDU},
	})
	if err != nil {
		t.Fatal(err)
	}
	independent := ThermalConstraintScope{Kind: ThermalConstraintCDU, SourceID: "source-independent", CDUID: "shared"}
	budget.Limits = append(budget.Limits, ThermalBudgetLimit{Scope: independent, EnvelopeWatts: 8000})
	got, err := topology.AssessThermalBudget(now, budget, demand)
	if err != nil || len(got.Constraints) != 6 || got.Outcome != ThermalBudgetExceeded || !constraintResult(t, got, independent).Fits {
		t.Fatalf("source-specific CDU lost: %+v %v", got, err)
	}
	// A valid CDU in another facility must not be accepted even if its domain
	// has the same name; it cannot supply evidence for this facility.
	budget.Limits[5].Scope = ThermalConstraintScope{Kind: ThermalConstraintCDU, SourceID: "source-foreign", CDUID: "foreign"}
	if got, err := topology.AssessThermalBudget(now, budget, demand); !errors.Is(err, ErrThermalBudgetUnproven) || len(got.Constraints) != 0 {
		t.Fatalf("foreign CDU accepted: %+v %v", got, err)
	}
	budget.Limits[5].Scope = independent
	demand.Hosts = []HostThermalDemand{{Host: foreign.Host, UpperWatts: 1}}
	if got, err := topology.AssessThermalBudget(now, budget, demand); !errors.Is(err, ErrThermalBudgetUnproven) || len(got.Constraints) != 0 || requests.Load() != 0 {
		t.Fatalf("foreign host accepted: %+v %v", got, err)
	}
}

func TestThermalBudgetMaxIntegerWithoutOverflow(t *testing.T) {
	topology, budget, demand, now, _ := budgetFixture(t)
	demand.Hosts = demand.Hosts[:1]
	demand.Hosts[0].UpperWatts = math.MaxInt64
	for i := range budget.Limits {
		budget.Limits[i].EnvelopeWatts = math.MaxInt64
		budget.Limits[i].CommittedWatts = 0
	}
	got, err := topology.AssessThermalBudget(now, budget, demand)
	if err != nil || got.Outcome != ThermalBudgetWithinDeclared || len(got.Constraints) != 5 {
		t.Fatalf("representable maximum rejected: %+v %v", got, err)
	}
	for _, c := range got.Constraints {
		if c.DemandWatts != math.MaxInt64 || c.RemainingWatts != math.MaxInt64 || !c.Fits {
			t.Fatalf("incorrect max value: %+v", c)
		}
	}
}
