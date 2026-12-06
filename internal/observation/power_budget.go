package observation

import (
	"errors"
	"math"
	"sort"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

var ErrPowerBudgetUnproven = errors.New("power budget or demand evidence incomplete, invalid or expired")

type PowerConstraintKind string

const (
	PowerConstraintFacility PowerConstraintKind = "facility"
	PowerConstraintRack     PowerConstraintKind = "rack"
	PowerConstraintDomain   PowerConstraintKind = "power-domain"
)

// PowerConstraintScope identifies a facility-local electrical constraint.
// ID is empty for the facility envelope and exact for rack/feed scopes.
type PowerConstraintScope struct {
	Kind PowerConstraintKind
	ID   string
}

type PowerBudgetLimit struct {
	Scope                         PowerConstraintScope
	EnvelopeWatts, CommittedWatts int64
}

// PowerBudgetSnapshot declares independently validated electrical envelopes
// and their same-snapshot managed commitments. Envelopes must already account
// for derating, redundancy and non-managed loads. Neither BMC power readings
// nor equipment nameplate ratings constitute these limits. IDs are evidence
// references, not authentication.
type PowerBudgetSnapshot struct {
	TopologyRevision, FacilityID, BudgetRevision, AuthorityID, EvidenceID string
	ObservedAt, ExpiresAt                                                 time.Time
	Limits                                                                []PowerBudgetLimit
}

type HostPowerDemand struct {
	Host       hostidentity.ObservationScope
	UpperWatts int64
}

// PowerDemand is an independent upper bound for incremental electrical demand
// by exact host. It is not inferred from GPU count or thermal demand.
type PowerDemand struct {
	TopologyRevision, FacilityID, DemandRevision, AuthorityID, EvidenceID string
	ObservedAt, ExpiresAt                                                 time.Time
	Hosts                                                                 []HostPowerDemand
}

type PowerBudgetOutcome string

const (
	PowerBudgetUnproven       PowerBudgetOutcome = "UNPROVEN"
	PowerBudgetExceeded       PowerBudgetOutcome = "EXCEEDS_DECLARED_BUDGET"
	PowerBudgetWithinDeclared PowerBudgetOutcome = "WITHIN_DECLARED_BUDGET"
)

type PowerConstraintAssessment struct {
	Scope                                                      PowerConstraintScope
	EnvelopeWatts, CommittedWatts, DemandWatts, RemainingWatts int64
	Fits                                                       bool
}

// PowerHostCharge records declared host contributions. Watts are charged to
// every applicable constraint, not summed across scopes as physical load.
type PowerHostCharge struct {
	Host  hostidentity.ObservationScope
	Scope PowerConstraintScope
	Watts int64
}

type PowerBudgetAssessment struct {
	Outcome                                             PowerBudgetOutcome
	TopologyRevision, FacilityID                        string
	BudgetRevision, BudgetAuthorityID, BudgetEvidenceID string
	DemandRevision, DemandAuthorityID, DemandEvidenceID string
	BudgetObservedAt, DemandObservedAt, ExpiresAt       time.Time
	Constraints                                         []PowerConstraintAssessment
	HostCharges                                         []PowerHostCharge
	Admitted                                            bool // Always false: this is advisory, not a reservation.
}

// AssessPowerBudget checks one declared placement against all relevant
// provisioned electrical constraints. Every host is charged at its full
// upper bound to its facility, rack, and every provisioned power domain
// (including both redundant feeds, conservatively). Upstream constraints
// must be included by topology provisioning. No inference of physical
// wiring, feed load-sharing, availability, authentication or admission.
func (t *FacilityTopology) AssessPowerBudget(now time.Time, budget PowerBudgetSnapshot, demand PowerDemand) (PowerBudgetAssessment, error) {
	unproven := PowerBudgetAssessment{Outcome: PowerBudgetUnproven}
	if t == nil || budget.TopologyRevision != t.revision || demand.TopologyRevision != t.revision ||
		!redfishID.MatchString(budget.FacilityID) || demand.FacilityID != budget.FacilityID ||
		!validBudgetDeclaration(now, budget.ObservedAt, budget.ExpiresAt, budget.BudgetRevision, budget.AuthorityID, budget.EvidenceID) ||
		!validBudgetDeclaration(now, demand.ObservedAt, demand.ExpiresAt, demand.DemandRevision, demand.AuthorityID, demand.EvidenceID) ||
		len(demand.Hosts) == 0 || len(demand.Hosts) > len(t.routes) {
		return unproven, ErrPowerBudgetUnproven
	}

	facility := PowerConstraintScope{Kind: PowerConstraintFacility}
	known := map[PowerConstraintScope]bool{facility: true}
	for _, r := range t.routes {
		if r.FacilityID != budget.FacilityID {
			continue
		}
		known[PowerConstraintScope{Kind: PowerConstraintRack, ID: r.RackID}] = true
		for _, id := range r.PowerDomainIDs {
			known[PowerConstraintScope{Kind: PowerConstraintDomain, ID: id}] = true
		}
	}
	if len(budget.Limits) > len(known) {
		return unproven, ErrPowerBudgetUnproven
	}
	limits := make(map[PowerConstraintScope]PowerBudgetLimit, len(budget.Limits))
	for _, limit := range budget.Limits {
		_, duplicate := limits[limit.Scope]
		if !known[limit.Scope] || duplicate || limit.EnvelopeWatts < 0 || limit.CommittedWatts < 0 {
			return unproven, ErrPowerBudgetUnproven
		}
		limits[limit.Scope] = limit
	}

	seen := make(map[facilityHostKey]bool, len(demand.Hosts))
	totals := make(map[PowerConstraintScope]int64)
	var charges []PowerHostCharge
	for _, h := range demand.Hosts {
		key := facilityKey(h.Host)
		r, found := t.routes[key]
		if !h.Host.Valid() || !found || r.Host != h.Host || r.FacilityID != budget.FacilityID ||
			seen[key] || h.UpperWatts <= 0 {
			return unproven, ErrPowerBudgetUnproven
		}
		seen[key] = true
		scopes := []PowerConstraintScope{facility, {Kind: PowerConstraintRack, ID: r.RackID}}
		// Domains are nonempty and canonical/unique from NewFacilityTopology.
		for _, id := range r.PowerDomainIDs {
			scopes = append(scopes, PowerConstraintScope{Kind: PowerConstraintDomain, ID: id})
		}
		for _, scope := range scopes {
			if _, ok := limits[scope]; !ok || totals[scope] > math.MaxInt64-h.UpperWatts {
				return unproven, ErrPowerBudgetUnproven
			}
			totals[scope] += h.UpperWatts
			charges = append(charges, PowerHostCharge{Host: h.Host, Scope: scope, Watts: h.UpperWatts})
		}
	}
	got := PowerBudgetAssessment{
		Outcome: PowerBudgetWithinDeclared, TopologyRevision: t.revision, FacilityID: budget.FacilityID,
		BudgetRevision: budget.BudgetRevision, BudgetAuthorityID: budget.AuthorityID, BudgetEvidenceID: budget.EvidenceID,
		DemandRevision: demand.DemandRevision, DemandAuthorityID: demand.AuthorityID, DemandEvidenceID: demand.EvidenceID,
		BudgetObservedAt: budget.ObservedAt, DemandObservedAt: demand.ObservedAt, ExpiresAt: budget.ExpiresAt,
		Constraints: make([]PowerConstraintAssessment, 0, len(totals)), HostCharges: charges,
	}
	if demand.ExpiresAt.Before(got.ExpiresAt) {
		got.ExpiresAt = demand.ExpiresAt
	}
	for scope, watts := range totals {
		limit := limits[scope]
		remaining := max(int64(0), limit.EnvelopeWatts-limit.CommittedWatts)
		c := PowerConstraintAssessment{Scope: scope, EnvelopeWatts: limit.EnvelopeWatts, CommittedWatts: limit.CommittedWatts,
			DemandWatts: watts, RemainingWatts: remaining, Fits: watts <= remaining}
		if !c.Fits {
			got.Outcome = PowerBudgetExceeded
		}
		got.Constraints = append(got.Constraints, c)
	}
	sort.Slice(got.Constraints, func(i, j int) bool {
		return powerScopeLess(got.Constraints[i].Scope, got.Constraints[j].Scope)
	})
	sort.Slice(got.HostCharges, func(i, j int) bool {
		a, b := got.HostCharges[i], got.HostCharges[j]
		if a.Host.TenantID != b.Host.TenantID {
			return a.Host.TenantID < b.Host.TenantID
		}
		if a.Host.ProviderID != b.Host.ProviderID {
			return a.Host.ProviderID < b.Host.ProviderID
		}
		if a.Host.HostID != b.Host.HostID {
			return a.Host.HostID < b.Host.HostID
		}
		return powerScopeLess(a.Scope, b.Scope)
	})
	return got, nil
}

func powerScopeLess(a, b PowerConstraintScope) bool {
	if a.Kind != b.Kind {
		return a.Kind < b.Kind
	}
	return a.ID < b.ID
}

var ErrFacilityBudgetUnproven = errors.New("joint facility budget unproven")

type FacilityBudgetOutcome string

const (
	FacilityBudgetUnproven       FacilityBudgetOutcome = "UNPROVEN"
	FacilityBudgetExceeded       FacilityBudgetOutcome = "EXCEEDS_DECLARED_BUDGET"
	FacilityBudgetWithinDeclared FacilityBudgetOutcome = "WITHIN_DECLARED_BUDGET"
)

type FacilityBudgetAssessment struct {
	Outcome   FacilityBudgetOutcome
	Power     PowerBudgetAssessment
	Cooling   ThermalBudgetAssessment
	ExpiresAt time.Time
	Admitted  bool // Always false. No grant or durable hold.
}

// AssessFacilityBudget evaluates both independent dimensions for the same
// declared placement revision and exact HostIdentity set. Bounds need not
// have the same numeric watts. Revision equality is only caller-supplied
// correlation, not authenticated workload identity. If either dimension is
// unproven, return no partial assessment; even two fitting dimensions do not
// establish safety or reserve capacity.
func (t *FacilityTopology) AssessFacilityBudget(now time.Time, power PowerBudgetSnapshot, draw PowerDemand,
	cooling ThermalBudgetSnapshot, heat ThermalDemand) (FacilityBudgetAssessment, error) {
	unproven := FacilityBudgetAssessment{Outcome: FacilityBudgetUnproven}
	if draw.DemandRevision != heat.DemandRevision || draw.FacilityID != heat.FacilityID ||
		draw.TopologyRevision != heat.TopologyRevision || len(draw.Hosts) != len(heat.Hosts) {
		return unproven, ErrFacilityBudgetUnproven
	}
	p, err := t.AssessPowerBudget(now, power, draw)
	if err != nil {
		return unproven, errors.Join(ErrFacilityBudgetUnproven, err)
	}
	c, err := t.AssessThermalBudget(now, cooling, heat)
	if err != nil {
		return unproven, errors.Join(ErrFacilityBudgetUnproven, err)
	}
	// Both evaluations have independently rejected duplicate/invalid scopes.
	hosts := make(map[hostidentity.ObservationScope]bool, len(draw.Hosts))
	for _, host := range draw.Hosts {
		hosts[host.Host] = true
	}
	for _, host := range heat.Hosts {
		if !hosts[host.Host] {
			return unproven, ErrFacilityBudgetUnproven
		}
	}
	got := FacilityBudgetAssessment{Outcome: FacilityBudgetWithinDeclared, Power: p, Cooling: c, ExpiresAt: p.ExpiresAt}
	if c.ExpiresAt.Before(got.ExpiresAt) {
		got.ExpiresAt = c.ExpiresAt
	}
	if p.Outcome != PowerBudgetWithinDeclared || c.Outcome != ThermalBudgetWithinDeclared {
		got.Outcome = FacilityBudgetExceeded
	}
	return got, nil
}
