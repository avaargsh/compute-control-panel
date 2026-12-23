package observation

import (
	"context"
	"errors"
	"slices"
	"sort"
	"time"
)

const maxCDUsPerCoolingDomain = 16

var ErrCoolingDomainUnobserved = errors.New("no provisioned CDU route for requested cooling domain")

type facilityCoolingKey struct{ facility, domain string }

// FacilityCDURoute is an operator-provisioned physical association. A single
// CDU can serve several cooling domains, which must be listed in ONE route.
// Several CDUs can serve the same domain (e.g. redundant units). Membership
// does not mean the individual unit's full capacity is available to any domain.
type FacilityCDURoute struct {
	FacilityID       string
	CoolingDomainIDs []string
	Redfish          *CDURedfishReader
}

// addCoolingRoutes builds a second index in the same immutable topology
// revision and shares source alias validation with the host routes.
func (t *FacilityTopology) addCoolingRoutes(cdus []FacilityCDURoute, origins, sources map[string]string) error {
	known := make(map[facilityCoolingKey]bool)
	for _, host := range t.routes {
		for _, domain := range host.CoolingDomainIDs {
			known[facilityCoolingKey{host.FacilityID, domain}] = true
		}
	}
	t.cooling = make(map[facilityCoolingKey][]FacilityCDURoute)
	physical := make(map[[2]string]bool, len(cdus))
	for _, r := range cdus {
		if !redfishID.MatchString(r.FacilityID) || r.Redfish == nil || r.Redfish.client == nil {
			return ErrFacilityTopologyInvalid
		}
		domains, ok := canonicalDomains(r.CoolingDomainIDs)
		if !ok {
			return ErrFacilityTopologyInvalid
		}
		origin, ok := canonicalFacilityOrigin(r.Redfish.endpoint)
		if !ok {
			return ErrFacilityTopologyInvalid
		}
		source := r.Redfish.sourceID
		if !redfishID.MatchString(source) || !redfishID.MatchString(r.Redfish.cduID) ||
			r.Redfish.resource != "/redfish/v1/ThermalEquipment/CDUs/"+r.Redfish.cduID {
			return ErrFacilityTopologyInvalid
		}
		key := [2]string{origin, r.Redfish.cduID}
		if physical[key] || (origins[origin] != "" && origins[origin] != source) || (sources[source] != "" && sources[source] != origin) {
			return ErrFacilityTopologyInvalid
		}
		reader := *r.Redfish
		r.Redfish = &reader
		r.CoolingDomainIDs = domains
		for _, domain := range domains {
			k := facilityCoolingKey{r.FacilityID, domain}
			if !known[k] || len(t.cooling[k]) >= maxCDUsPerCoolingDomain {
				return ErrFacilityTopologyInvalid
			}
			t.cooling[k] = append(t.cooling[k], r)
		}
		physical[key] = true
		origins[origin], sources[source] = source, origin
	}
	// Deterministic iteration independent of configuration order.
	for _, routes := range t.cooling {
		sort.Slice(routes, func(i, j int) bool {
			a, b := routes[i].Redfish, routes[j].Redfish
			if a.sourceID != b.sourceID {
				return a.sourceID < b.sourceID
			}
			return a.cduID < b.cduID
		})
	}
	return nil
}

// FacilityCDUObservation retains the full shared-domain membership, not just
// the selected domain. Do not sum the same source/CDU across domain results.
type FacilityCDUObservation struct {
	CoolingDomainIDs []string
	Redfish          CDUSnapshot
}

// CoolingDomainObservation contains one direct read of each configured CDU
// for one facility-local domain. Complete means only configured-route
// coverage, not physical completeness, sensor freshness, safety or capacity.
// This is diagnostic evidence, never an admission credential.
type CoolingDomainObservation struct {
	TopologyRevision, FacilityID, CoolingDomainID string
	CDUs                                          []FacilityCDUObservation
	StartedAt, FinishedAt, ExpiresAt              time.Time
}

func (o CoolingDomainObservation) CollectionFreshAt(now time.Time) bool {
	if o.TopologyRevision == "" || o.FacilityID == "" || o.CoolingDomainID == "" || len(o.CDUs) == 0 ||
		o.StartedAt.IsZero() || o.FinishedAt.Before(o.StartedAt) || now.Before(o.FinishedAt) || !now.Before(o.ExpiresAt) {
		return false
	}
	// Check sequential windows, exact earliest expiry and duplicate route IDs.
	last := o.StartedAt
	var expiry time.Time
	seen := make(map[[2]string]bool, len(o.CDUs))
	for _, c := range o.CDUs {
		s := c.Redfish
		key := [2]string{s.SourceID, s.CDUID}
		if seen[key] || !slices.Contains(c.CoolingDomainIDs, o.CoolingDomainID) || s.StartedAt.Before(last) ||
			s.FinishedAt.After(o.FinishedAt) || !s.CollectionFreshAt(now) {
			return false
		}
		seen[key] = true
		last = s.FinishedAt
		if expiry.IsZero() || s.ExpiresAt.Before(expiry) {
			expiry = s.ExpiresAt
		}
	}
	return expiry.Equal(o.ExpiresAt)
}

// ObserveCoolingDomain is for an independently authorized facility operator,
// not a tenant-facing lookup. It never requires a live GPU host: cooling fault
// observation must remain possible during a host outage. No HTTP API, cache,
// grant, capacity calculation, BMS writes or scheduler integration is mounted.
// A failed, expired or cancelled source prevents returning a partial result.
func (t *FacilityTopology) ObserveCoolingDomain(ctx context.Context, facilityID, domainID string) (CoolingDomainObservation, error) {
	var zero CoolingDomainObservation
	if t == nil || ctx == nil {
		return zero, ErrFacilityTopologyInvalid
	}
	routes := t.cooling[facilityCoolingKey{facilityID, domainID}]
	if len(routes) == 0 {
		return zero, ErrCoolingDomainUnobserved
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	o := CoolingDomainObservation{TopologyRevision: t.revision, FacilityID: facilityID, CoolingDomainID: domainID, StartedAt: time.Now().UTC(), CDUs: make([]FacilityCDUObservation, 0, len(routes))}
	last := o.StartedAt
	for _, r := range routes {
		if ctx.Err() != nil {
			return zero, ErrSourceUnavailable
		}
		sourceCtx := ctx
		cancelSource := func() {}
		if !o.ExpiresAt.IsZero() {
			sourceCtx, cancelSource = context.WithDeadline(ctx, o.ExpiresAt)
		}
		s, err := r.Redfish.Collect(sourceCtx)
		cancelSource()
		if err != nil {
			return zero, err
		}
		if s.SourceID != r.Redfish.sourceID || s.CDUID != r.Redfish.cduID || s.StartedAt.Before(last) {
			return zero, ErrSourceInvalid
		}
		last = s.FinishedAt
		if o.ExpiresAt.IsZero() || s.ExpiresAt.Before(o.ExpiresAt) {
			o.ExpiresAt = s.ExpiresAt
		}
		o.CDUs = append(o.CDUs, FacilityCDUObservation{CoolingDomainIDs: slices.Clone(r.CoolingDomainIDs), Redfish: s})
	}
	o.FinishedAt = time.Now().UTC()
	if ctx.Err() != nil {
		return zero, ErrSourceUnavailable
	}
	if !o.CollectionFreshAt(o.FinishedAt) {
		return zero, ErrSourceInvalid
	}
	return o, nil
}
