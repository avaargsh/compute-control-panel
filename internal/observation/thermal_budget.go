package observation

import (
	"errors"
	"math"
	"sort"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

var ErrThermalBudgetUnproven = errors.New("thermal budget or demand evidence incomplete, invalid or expired")

type ThermalConstraintKind string

const (
	ThermalConstraintFacility ThermalConstraintKind = "facility"
	ThermalConstraintDomain   ThermalConstraintKind = "cooling-domain"
	ThermalConstraintCDU      ThermalConstraintKind = "cdu"
)

// ThermalConstraintScope is facility-local. A CDU uses its exact provisioned
// source/resource pair, not its display name or domain membership.
type ThermalConstraintScope struct {
	Kind                      ThermalConstraintKind
	DomainID, SourceID, CDUID string
}

type ThermalBudgetLimit struct {
	Scope                         ThermalConstraintScope
	EnvelopeWatts, CommittedWatts int64
}

// ThermalBudgetSnapshot is a caller-supplied declaration from an independently
// authorized facility owner. Each envelope must already exclude non-managed
// heat loads and incorporate derating, redundancy, and physical constraints.
// Commitments must account for all existing managed loads/reservations in the
// same authoritative snapshot. These are bounds, not CDU ratings or readings.
// IDs identify evidence; they do not authenticate it.
type ThermalBudgetSnapshot struct {
	TopologyRevision, FacilityID, BudgetRevision, AuthorityID, EvidenceID string
	ObservedAt, ExpiresAt                                                 time.Time
	Limits                                                                []ThermalBudgetLimit
}

type HostThermalDemand struct {
	Host       hostidentity.ObservationScope
	UpperWatts int64
}

// ThermalDemand declares independently validated incremental upper bounds for
// an entire candidate placement, with each existing host listed exactly once.
// No bound is inferred from a GPU count or a measured instantaneous load.
type ThermalDemand struct {
	TopologyRevision, FacilityID, DemandRevision, AuthorityID, EvidenceID string
	ObservedAt, ExpiresAt                                                 time.Time
	Hosts                                                                 []HostThermalDemand
}

type ThermalBudgetOutcome string

const (
	ThermalBudgetUnproven       ThermalBudgetOutcome = "UNPROVEN"
	ThermalBudgetExceeded       ThermalBudgetOutcome = "EXCEEDS_DECLARED_BUDGET"
	ThermalBudgetWithinDeclared ThermalBudgetOutcome = "WITHIN_DECLARED_BUDGET"
)

type ThermalConstraintAssessment struct {
	Scope                                                      ThermalConstraintScope
	EnvelopeWatts, CommittedWatts, DemandWatts, RemainingWatts int64
	Fits                                                       bool
}

// ThermalHostCharge explains a host's full upper bound charged to one
// facility/cooling constraint. Repeated watts across different scopes are
// intentional, not additive physical energy. This is declared placement,
// not observed device assignment.
type ThermalHostCharge struct {
	Host   hostidentity.ObservationScope
	RackID string
	Scope  ThermalConstraintScope
	Watts  int64
}

type ThermalBudgetAssessment struct {
	Outcome                                             ThermalBudgetOutcome
	TopologyRevision, FacilityID                        string
	BudgetRevision, BudgetAuthorityID, BudgetEvidenceID string
	DemandRevision, DemandAuthorityID, DemandEvidenceID string
	BudgetObservedAt, DemandObservedAt, ExpiresAt       time.Time
	Constraints                                         []ThermalConstraintAssessment
	HostCharges                                         []ThermalHostCharge
	Admitted                                            bool // Always false: this assessment conveys no grant.
}

func validThermalDeclaration(now, observed, expires time.Time, revision, authority, evidence string) bool {
	return !now.IsZero() && !observed.IsZero() && !observed.After(now) && now.Before(expires) &&
		redfishID.MatchString(revision) && redfishID.MatchString(authority) && redfishID.MatchString(evidence)
}

func cduThermalScope(r FacilityCDURoute) ThermalConstraintScope {
	return ThermalConstraintScope{Kind: ThermalConstraintCDU, SourceID: r.Redfish.sourceID, CDUID: r.Redfish.cduID}
}

// AssessThermalBudget is read-only, deterministic placement arithmetic. It
// requires the facility, every used cooling domain and every associated CDU
// to have independent, unexpired declared constraints. Each host's full bound
// is conservatively charged to every such constraint, once per physical CDU.
// This is neither a hydraulic model nor a safe-to-run determination. The
// caller must authenticate and validate both declarations and topology, and
// use the existing allocation authority for any atomic reservation; two calls
// against one snapshot can otherwise each fit without fitting together.
func (t *FacilityTopology) AssessThermalBudget(now time.Time, budget ThermalBudgetSnapshot, demand ThermalDemand) (ThermalBudgetAssessment, error) {
	unproven := ThermalBudgetAssessment{Outcome: ThermalBudgetUnproven}
	if t == nil || budget.TopologyRevision != t.revision || demand.TopologyRevision != t.revision ||
		!redfishID.MatchString(budget.FacilityID) || demand.FacilityID != budget.FacilityID ||
		!validThermalDeclaration(now, budget.ObservedAt, budget.ExpiresAt, budget.BudgetRevision, budget.AuthorityID, budget.EvidenceID) ||
		!validThermalDeclaration(now, demand.ObservedAt, demand.ExpiresAt, demand.DemandRevision, demand.AuthorityID, demand.EvidenceID) ||
		len(demand.Hosts) == 0 || len(demand.Hosts) > len(t.routes) {
		return unproven, ErrThermalBudgetUnproven
	}

	facility := ThermalConstraintScope{Kind: ThermalConstraintFacility}
	known := map[ThermalConstraintScope]bool{facility: true}
	for _, r := range t.routes {
		if r.FacilityID != budget.FacilityID {
			continue
		}
		for _, domain := range r.CoolingDomainIDs {
			known[ThermalConstraintScope{Kind: ThermalConstraintDomain, DomainID: domain}] = true
		}
	}
	for k, routes := range t.cooling {
		if k.facility == budget.FacilityID {
			for _, r := range routes {
				known[cduThermalScope(r)] = true
			}
		}
	}
	if len(budget.Limits) > len(known) {
		return unproven, ErrThermalBudgetUnproven
	}
	limits := make(map[ThermalConstraintScope]ThermalBudgetLimit, len(budget.Limits))
	for _, limit := range budget.Limits {
		_, duplicate := limits[limit.Scope]
		if !known[limit.Scope] || duplicate || limit.EnvelopeWatts < 0 || limit.CommittedWatts < 0 {
			return unproven, ErrThermalBudgetUnproven
		}
		limits[limit.Scope] = limit
	}

	seen := make(map[facilityHostKey]bool, len(demand.Hosts))
	totals := make(map[ThermalConstraintScope]int64)
	var hostCharges []ThermalHostCharge
	for _, h := range demand.Hosts {
		key := facilityKey(h.Host)
		r, found := t.routes[key]
		if !h.Host.Valid() || !found || r.Host != h.Host || r.FacilityID != budget.FacilityID || seen[key] || h.UpperWatts <= 0 {
			return unproven, ErrThermalBudgetUnproven
		}
		seen[key] = true
		scopes := map[ThermalConstraintScope]bool{facility: true}
		for _, domain := range r.CoolingDomainIDs {
			scopes[ThermalConstraintScope{Kind: ThermalConstraintDomain, DomainID: domain}] = true
			routes := t.cooling[facilityCoolingKey{r.FacilityID, domain}]
			if len(routes) == 0 {
				return unproven, ErrThermalBudgetUnproven
			}
			for _, c := range routes {
				scopes[cduThermalScope(c)] = true
			}
		}
		for scope := range scopes {
			if _, found := limits[scope]; !found || totals[scope] > math.MaxInt64-h.UpperWatts {
				return unproven, ErrThermalBudgetUnproven
			}
			totals[scope] += h.UpperWatts
			hostCharges = append(hostCharges, ThermalHostCharge{Host: h.Host, RackID: r.RackID, Scope: scope, Watts: h.UpperWatts})
		}
	}

	result := ThermalBudgetAssessment{
		Outcome: ThermalBudgetWithinDeclared, TopologyRevision: t.revision, FacilityID: budget.FacilityID,
		BudgetRevision: budget.BudgetRevision, BudgetAuthorityID: budget.AuthorityID, BudgetEvidenceID: budget.EvidenceID,
		DemandRevision: demand.DemandRevision, DemandAuthorityID: demand.AuthorityID, DemandEvidenceID: demand.EvidenceID,
		BudgetObservedAt: budget.ObservedAt, DemandObservedAt: demand.ObservedAt, ExpiresAt: budget.ExpiresAt,
		Constraints: make([]ThermalConstraintAssessment, 0, len(totals)), HostCharges: hostCharges,
	}
	if demand.ExpiresAt.Before(result.ExpiresAt) {
		result.ExpiresAt = demand.ExpiresAt
	}
	for scope, watts := range totals {
		limit := limits[scope]
		remaining := max(int64(0), limit.EnvelopeWatts-limit.CommittedWatts)
		c := ThermalConstraintAssessment{Scope: scope, EnvelopeWatts: limit.EnvelopeWatts, CommittedWatts: limit.CommittedWatts,
			DemandWatts: watts, RemainingWatts: remaining, Fits: watts <= remaining}
		if !c.Fits {
			result.Outcome = ThermalBudgetExceeded
		}
		result.Constraints = append(result.Constraints, c)
	}
	sort.Slice(result.Constraints, func(i, j int) bool {
		return thermalScopeLess(result.Constraints[i].Scope, result.Constraints[j].Scope)
	})
	sort.Slice(result.HostCharges, func(i, j int) bool {
		a, b := result.HostCharges[i], result.HostCharges[j]
		if a.Host.TenantID != b.Host.TenantID {
			return a.Host.TenantID < b.Host.TenantID
		}
		if a.Host.ProviderID != b.Host.ProviderID {
			return a.Host.ProviderID < b.Host.ProviderID
		}
		if a.Host.HostID != b.Host.HostID {
			return a.Host.HostID < b.Host.HostID
		}
		return thermalScopeLess(a.Scope, b.Scope)
	})
	return result, nil
}

func thermalScopeLess(a, b ThermalConstraintScope) bool {
	if a.Kind != b.Kind {
		return a.Kind < b.Kind
	}
	if a.DomainID != b.DomainID {
		return a.DomainID < b.DomainID
	}
	if a.SourceID != b.SourceID {
		return a.SourceID < b.SourceID
	}
	return a.CDUID < b.CDUID
}
