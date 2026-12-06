package observation

import (
	"encoding/hex"
	"errors"
	"math"
	"time"
)

var ErrCoolingHeatInvalid = errors.New("invalid cooling heat observation or connector profile")

// ConnectorHeatProfile is trusted operator-provisioned, connector-specific
// calibration input. No default fluid or uncertainty is inferred. The
// constant-property single-phase model assumes forward nonnegative volume
// flow, and is applicable only within the stated temperature and flow range.
// Error fields are absolute bounds (not statistical confidence intervals).
type ConnectorHeatProfile struct {
	TopologyRevision, FacilityID, SourceID, CDUID, ConnectorURI, ProfileRevision string
	DensityKGPerM3, DensityErrorKGPerM3                                          float64
	SpecificHeatJPerKGK, SpecificHeatErrorJPerKGK                                float64
	FlowErrorLPM, TemperatureErrorCelsius                                        float64
	MinTemperatureCelsius, MaxTemperatureCelsius, MaxFlowLPM                     float64
}

type heatConnectorKey struct{ source, cdu, uri string }

func (p ConnectorHeatProfile) key() heatConnectorKey {
	return heatConnectorKey{p.SourceID, p.CDUID, p.ConnectorURI}
}
func finiteHeat(values ...float64) bool {
	for _, v := range values {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return true
}
func (p ConnectorHeatProfile) valid() bool {
	return redfishID.MatchString(p.ProfileRevision) &&
		finiteHeat(p.DensityKGPerM3, p.DensityErrorKGPerM3, p.SpecificHeatJPerKGK, p.SpecificHeatErrorJPerKGK,
			p.FlowErrorLPM, p.TemperatureErrorCelsius, p.MinTemperatureCelsius, p.MaxTemperatureCelsius, p.MaxFlowLPM,
			p.DensityKGPerM3+p.DensityErrorKGPerM3, p.SpecificHeatJPerKGK+p.SpecificHeatErrorJPerKGK) &&
		p.DensityErrorKGPerM3 > 0 && p.DensityKGPerM3 > p.DensityErrorKGPerM3 &&
		p.SpecificHeatErrorJPerKGK > 0 && p.SpecificHeatJPerKGK > p.SpecificHeatErrorJPerKGK &&
		p.FlowErrorLPM > 0 && p.MaxFlowLPM >= p.FlowErrorLPM && p.TemperatureErrorCelsius > 0 &&
		p.MinTemperatureCelsius >= -273.15 && p.MaxTemperatureCelsius > p.MinTemperatureCelsius &&
		p.MaxTemperatureCelsius-p.MinTemperatureCelsius >= 2*p.TemperatureErrorCelsius
}

// ConnectorHeatEstimate is an explicitly modeled diagnostic value, not a
// direct calorimeter or capacity measurement. Bounds propagate supplied
// absolute errors only, not unknown sample skew, transient or model error.
type ConnectorHeatEstimate struct {
	HeatKW, LowerKW, UpperKW float64
}
type ConnectorHeatObservation struct {
	ConnectorID, ConnectorType                                                                                   string
	Evidence                                                                                                     CDUResourceEvidence
	ReportedHeatKW, FlowLPM, SupplyTemperatureCelsius, ReturnTemperatureCelsius, ReportedDeltaTemperatureCelsius *RedfishReading
	Profile                                                                                                      *ConnectorHeatProfile
	Estimate                                                                                                     *ConnectorHeatEstimate
	ReasonCode                                                                                                   string // nonempty when the estimate is unavailable
}
type CDUHeatObservation struct {
	SourceID, CDUID, State, Health, HealthRollup string
	CoolingDomainIDs                             []string
	Primary, Secondary                           []ConnectorHeatObservation // nil: group not advertised
}

// CoolingHeatObservation is per-CDU, per-connector diagnostic data. It carries
// no total, headroom or admission permit: both sides may measure the same
// heat transfer, and a CDU may belong to multiple domains.
type CoolingHeatObservation struct {
	TopologyRevision, FacilityID, CoolingDomainID string
	StartedAt, FinishedAt, ExpiresAt              time.Time
	CDUs                                          []CDUHeatObservation
}

// AssessCoolingHeat is a pure projection of an already collected domain
// snapshot. Caller must supply the trusted snapshot and independently
// verified calibration scope. Response hashes are provenance, not proof of
// sensor age, signature, physical identity or calibration. It never polls,
// refreshes an expiry, aggregates heat, or authorizes execution.
func AssessCoolingHeat(o CoolingDomainObservation, profiles []ConnectorHeatProfile, now time.Time) (CoolingHeatObservation, error) {
	var zero CoolingHeatObservation
	if !o.CollectionFreshAt(now) || len(o.CDUs) > maxCDUsPerCoolingDomain ||
		!redfishID.MatchString(o.TopologyRevision) || !redfishID.MatchString(o.FacilityID) || !redfishID.MatchString(o.CoolingDomainID) ||
		len(profiles) > maxCDUsPerCoolingDomain*2*maxCDUConnectors {
		return zero, ErrCoolingHeatInvalid
	}
	models := make(map[heatConnectorKey]ConnectorHeatProfile, len(profiles))
	for _, p := range profiles {
		if p.TopologyRevision != o.TopologyRevision || p.FacilityID != o.FacilityID || !p.valid() {
			return zero, ErrCoolingHeatInvalid
		}
		key := p.key()
		if _, exists := models[key]; exists {
			return zero, ErrCoolingHeatInvalid
		}
		models[key] = p
	}
	out := CoolingHeatObservation{TopologyRevision: o.TopologyRevision, FacilityID: o.FacilityID, CoolingDomainID: o.CoolingDomainID,
		StartedAt: o.StartedAt, FinishedAt: o.FinishedAt, ExpiresAt: o.ExpiresAt, CDUs: make([]CDUHeatObservation, 0, len(o.CDUs))}
	for _, c := range o.CDUs {
		s := c.Redfish
		if !redfishID.MatchString(s.SourceID) || !redfishID.MatchString(s.CDUID) || len(s.Resources) > 5+2*maxCDUConnectors {
			return zero, ErrCoolingHeatInvalid
		}
		domains, ok := canonicalDomains(c.CoolingDomainIDs)
		if !ok {
			return zero, ErrCoolingHeatInvalid
		}
		// Check the selected evidence's shape and exact ownership. There is no
		// retained raw body here, so this is not cryptographic re-verification.
		evidence := make(map[string]CDUResourceEvidence, len(s.Resources))
		last := s.StartedAt
		for _, e := range s.Resources {
			digest, err := hex.DecodeString(e.BodySHA256)
			if err != nil || len(digest) != 32 || !validRedfishLocalURI(e.URI) || e.StartedAt.Before(last) ||
				e.FinishedAt.Before(e.StartedAt) || e.FinishedAt.After(s.FinishedAt) {
				return zero, ErrCoolingHeatInvalid
			}
			if _, duplicate := evidence[e.URI]; duplicate {
				return zero, ErrCoolingHeatInvalid
			}
			evidence[e.URI] = e
			last = e.FinishedAt
		}
		root := "/redfish/v1/ThermalEquipment/CDUs/" + s.CDUID
		if !cduSchema.MatchString(evidence[root].Schema) {
			return zero, ErrCoolingHeatInvalid
		}
		result := CDUHeatObservation{SourceID: s.SourceID, CDUID: s.CDUID, State: s.State, Health: s.Health, HealthRollup: s.HealthRollup, CoolingDomainIDs: domains}
		for _, side := range []struct {
			path   string
			group  *CDUConnectorGroup
			target *[]ConnectorHeatObservation
		}{
			{root + "/PrimaryCoolantConnectors", s.Primary, &result.Primary},
			{root + "/SecondaryCoolantConnectors", s.Secondary, &result.Secondary},
		} {
			if side.group == nil {
				continue
			}
			if side.group.ResourceURI != side.path || !connectorCollectionSchema.MatchString(evidence[side.path].Schema) || len(side.group.Connectors) > maxCDUConnectors {
				return zero, ErrCoolingHeatInvalid
			}
			*side.target = make([]ConnectorHeatObservation, 0, len(side.group.Connectors))
			seen := make(map[string]bool, len(side.group.Connectors))
			for _, connector := range side.group.Connectors {
				uri := connector.ResourceURI
				e := evidence[uri]
				if seen[uri] || !redfishID.MatchString(connector.ID) || uri != side.path+"/"+connector.ID || !connectorSchema.MatchString(e.Schema) {
					return zero, ErrCoolingHeatInvalid
				}
				seen[uri] = true
				// The raw reader rejects nonfinite numbers. Treat such an
				// in-process malformed snapshot as invalid, not a missing sensor.
				for _, reading := range []*RedfishReading{connector.HeatRemovedKW, connector.FlowLitersPerMinute,
					connector.SupplyTemperatureCelsius, connector.ReturnTemperatureCelsius, connector.DeltaTemperatureCelsius} {
					if reading != nil && (!finiteHeat(reading.Value) ||
						(reading.DataSourceURI != "" && !validRedfishLocalURI(reading.DataSourceURI))) {
						return zero, ErrCoolingHeatInvalid
					}
				}
				value := ConnectorHeatObservation{ConnectorID: connector.ID, ConnectorType: connector.ConnectorType, Evidence: e,
					ReportedHeatKW: copyHeatReading(connector.HeatRemovedKW), FlowLPM: copyHeatReading(connector.FlowLitersPerMinute),
					SupplyTemperatureCelsius: copyHeatReading(connector.SupplyTemperatureCelsius), ReturnTemperatureCelsius: copyHeatReading(connector.ReturnTemperatureCelsius),
					ReportedDeltaTemperatureCelsius: copyHeatReading(connector.DeltaTemperatureCelsius), ReasonCode: "PROFILE_MISSING"}
				key := heatConnectorKey{s.SourceID, s.CDUID, uri}
				if p, ok := models[key]; ok {
					value.Profile = &p
					value.Estimate, value.ReasonCode = estimateConnectorHeat(connector, p)
					delete(models, key)
				}
				*side.target = append(*side.target, value)
			}
		}
		out.CDUs = append(out.CDUs, result)
	}
	if len(models) != 0 {
		return zero, ErrCoolingHeatInvalid
	} // no silently ignored scope
	return out, nil
}

func copyHeatReading(r *RedfishReading) *RedfishReading {
	if r == nil {
		return nil
	}
	return &RedfishReading{Value: r.Value, DataSourceURI: r.DataSourceURI}
}

func estimateConnectorHeat(c CDUConnector, p ConnectorHeatProfile) (*ConnectorHeatEstimate, string) {
	if c.ConnectorType != "Pair" {
		return nil, "CONNECTOR_NOT_PAIR"
	}
	if c.FlowLitersPerMinute == nil || c.SupplyTemperatureCelsius == nil || c.ReturnTemperatureCelsius == nil {
		return nil, "READING_MISSING"
	}
	flow, supply, ret := c.FlowLitersPerMinute.Value, c.SupplyTemperatureCelsius.Value, c.ReturnTemperatureCelsius.Value
	if !finiteHeat(flow, supply, ret) {
		return nil, "INVALID_READING"
	}
	errT := p.TemperatureErrorCelsius
	if flow < 0 || flow+p.FlowErrorLPM > p.MaxFlowLPM || min(supply, ret)-errT < p.MinTemperatureCelsius ||
		max(supply, ret)+errT > p.MaxTemperatureCelsius {
		return nil, "OUTSIDE_MODEL_RANGE"
	}
	// L/min -> m^3/s (/60000), W -> kW (/1000).
	// Nonnegative lower flow is an explicit forward-flow model assumption.
	coefficient := func(flow, density, cp float64) float64 { return flow / 60000 * density * cp / 1000 }
	k := coefficient(flow, p.DensityKGPerM3, p.SpecificHeatJPerKGK)
	low := coefficient(max(0, flow-p.FlowErrorLPM), p.DensityKGPerM3-p.DensityErrorKGPerM3, p.SpecificHeatJPerKGK-p.SpecificHeatErrorJPerKGK)
	high := coefficient(flow+p.FlowErrorLPM, p.DensityKGPerM3+p.DensityErrorKGPerM3, p.SpecificHeatJPerKGK+p.SpecificHeatErrorJPerKGK)
	delta := ret - supply
	a, b := delta-2*errT, delta+2*errT
	// Signed delta can cross zero or be negative; do not take abs or assume
	// monotonicity in the product. Evaluate all interval corners.
	lower, upper := min(low*a, low*b, high*a, high*b), max(low*a, low*b, high*a, high*b)
	nominal := k * delta
	if !finiteHeat(k, low, high, a, b, nominal, lower, upper) || high <= 0 || lower > nominal || upper < nominal {
		return nil, "INVALID_MODEL_RESULT"
	}
	return &ConnectorHeatEstimate{HeatKW: nominal, LowerKW: lower, UpperKW: upper}, ""
}
