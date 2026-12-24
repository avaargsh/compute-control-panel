package observation

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

var ErrCoolingMetricsInvalid = errors.New("invalid or expired cooling metrics observation")

// Cooling metrics use the Prometheus 0.0.4 text format. Families and label
// names are fixed here; label values come only from provisioned IDs or bounded
// enums, never from hashes, URIs, free-form firmware text or detector names.
type coolingMetricFamily struct {
	help    string
	samples map[string]float64
}
type coolingMetrics struct {
	families map[string]*coolingMetricFamily
	err      error
}
type coolingLabels map[string]string

func (l coolingLabels) with(key, value string) coolingLabels {
	out := maps.Clone(l)
	out[key] = value
	return out
}
func (m *coolingMetrics) gauge(name, help string, labels coolingLabels, value float64) {
	if m.err != nil {
		return
	}
	if !finiteHeat(value) {
		m.err = ErrCoolingMetricsInvalid
		return
	}
	var fields []string
	for _, key := range slices.Sorted(maps.Keys(labels)) {
		v := labels[key]
		if !redfishID.MatchString(v) {
			m.err = ErrCoolingMetricsInvalid
			return
		}
		fields = append(fields, key+"="+strconv.Quote(v))
	}
	labelset := "{" + strings.Join(fields, ",") + "}"
	family := m.families[name]
	if family == nil {
		family = &coolingMetricFamily{help: help, samples: make(map[string]float64)}
		m.families[name] = family
	}
	if _, duplicate := family.samples[labelset]; duplicate || family.help != help {
		m.err = ErrCoolingMetricsInvalid
		return
	}
	family.samples[labelset] = value
}
func (m *coolingMetrics) reading(name, help string, labels coolingLabels, r *RedfishReading, multiply, divide float64) {
	if r != nil {
		m.gauge(name, help, labels, r.Value*multiply/divide)
	}
}
func (m *coolingMetrics) text() ([]byte, error) {
	if m.err != nil {
		return nil, m.err
	}
	var b bytes.Buffer
	for _, name := range slices.Sorted(maps.Keys(m.families)) {
		f := m.families[name]
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n", name, f.help, name)
		for _, labels := range slices.Sorted(maps.Keys(f.samples)) {
			fmt.Fprintf(&b, "%s%s %s\n", name, labels, strconv.FormatFloat(f.samples[labels], 'g', -1, 64))
		}
	}
	return b.Bytes(), nil
}

func cduHealthLabel(raw string) string {
	switch raw {
	case "OK", "Warning", "Critical":
		return strings.ToLower(raw)
	default:
		return "unknown"
	}
}
func cduStateLabel(raw string) string {
	switch raw {
	case "Enabled", "Disabled", "StandbyOffline", "StandbySpare", "InTest", "Starting", "Absent", "UnavailableOffline", "Deferring", "Quiesced", "Updating", "Qualified":
		return strings.ToLower(raw)
	default:
		return "unknown"
	}
}
func metricTimestamp(t time.Time) float64 { return float64(t.Unix()) + float64(t.Nanosecond())/1e9 }
func metricPresent(present bool) float64 {
	if present {
		return 1
	}
	return 0
}

// RenderCDUMetrics publishes a fresh raw read-only CDU snapshot. No topology
// or model is inferred. All frames are built in memory before returning; an
// invalid frame is never emitted as a partial successful result.
func RenderCDUMetrics(s CDUSnapshot, now time.Time) ([]byte, error) {
	m := coolingMetrics{families: make(map[string]*coolingMetricFamily)}
	m.addCDU(s, now, s.ExpiresAt)
	return m.text()
}

// RenderCoolingDomainMetrics uses existing scoped diagnostic heat projection
// and raw snapshots from the same domain collection. Physical metric labels
// do not contain domain IDs; memberships are separate info series. Scrape
// each unique physical CDU once rather than independently scraping overlapping
// domains. Nothing in this format asserts capacity or admission eligibility.
func RenderCoolingDomainMetrics(o CoolingDomainObservation, profiles []ConnectorHeatProfile, now time.Time) ([]byte, error) {
	derived, err := AssessCoolingHeat(o, profiles, now)
	if err != nil {
		return nil, err
	}
	m := coolingMetrics{families: make(map[string]*coolingMetricFamily)}
	for i, c := range o.CDUs {
		s := c.Redfish
		m.addCDU(s, now, o.ExpiresAt)
		base := coolingLabels{"source_id": s.SourceID, "cdu_id": s.CDUID}
		model := derived.CDUs[i]
		for _, domain := range model.CoolingDomainIDs {
			l := base.with("facility_id", o.FacilityID).with("cooling_domain_id", domain)
			m.gauge("ccp_cdu_cooling_domain_info", "Provisioned CDU membership in a cooling domain; not an allocation.", l, 1)
		}
		for _, side := range []struct {
			name       string
			connectors []ConnectorHeatObservation
		}{{"primary", model.Primary}, {"secondary", model.Secondary}} {
			for _, c := range side.connectors {
				l := base.with("side", side.name).with("connector_id", c.ConnectorID)
				m.gauge("ccp_cdu_heat_model_available", "Whether a scoped diagnostic model estimate is available.", l, metricPresent(c.Estimate != nil))
				if c.Estimate == nil {
					m.gauge("ccp_cdu_heat_model_unavailable_info", "Reason a diagnostic model estimate is unavailable.", l.with("reason", c.ReasonCode), 1)
					continue
				}
				m.gauge("ccp_cdu_modeled_heat_watts", "Signed diagnostic heat estimate, not a measurement or available cooling capacity.", l, c.Estimate.HeatKW*1000)
				m.gauge("ccp_cdu_modeled_heat_lower_watts", "Conditional lower input-error bound of modeled heat.", l, c.Estimate.LowerKW*1000)
				m.gauge("ccp_cdu_modeled_heat_upper_watts", "Conditional upper input-error bound of modeled heat.", l, c.Estimate.UpperKW*1000)
			}
		}
	}
	return m.text()
}

func (m *coolingMetrics) addCDU(s CDUSnapshot, now, expiry time.Time) {
	if !s.CollectionFreshAt(now) || !now.Before(expiry) || expiry.After(s.ExpiresAt) || !redfishID.MatchString(s.SourceID) || !redfishID.MatchString(s.CDUID) {
		m.err = ErrCoolingMetricsInvalid
		return
	}
	base := coolingLabels{"source_id": s.SourceID, "cdu_id": s.CDUID}
	m.gauge("ccp_cdu_collection_finished_timestamp_seconds", "Local CDU poll completion time, not sensor sample time.", base, metricTimestamp(s.FinishedAt))
	m.gauge("ccp_cdu_export_expires_timestamp_seconds", "Cutoff for using this export, including any cooling-domain collection expiry.", base, metricTimestamp(expiry))
	m.gauge("ccp_cdu_health_info", "Device-reported health, unknown if absent or unrecognized.", base.with("state", cduHealthLabel(s.Health)), 1)
	m.gauge("ccp_cdu_health_rollup_info", "Device-reported aggregate health, unknown if absent or unrecognized.", base.with("state", cduHealthLabel(s.HealthRollup)), 1)
	m.gauge("ccp_cdu_state_info", "Device-reported operating state, unknown if absent or unrecognized.", base.with("state", cduStateLabel(s.State)), 1)
	m.reading("ccp_cdu_power_watts", "Device-reported CDU electrical power.", base, s.PowerWatts, 1, 1)
	root := "/redfish/v1/ThermalEquipment/CDUs/" + s.CDUID
	for _, side := range []struct {
		name, path string
		group      *CDUConnectorGroup
	}{
		{"primary", root + "/PrimaryCoolantConnectors", s.Primary}, {"secondary", root + "/SecondaryCoolantConnectors", s.Secondary},
	} {
		l := base.with("side", side.name)
		m.gauge("ccp_cdu_connector_group_present", "Whether the corresponding connector group was advertised.", l, metricPresent(side.group != nil))
		if side.group == nil {
			continue
		}
		if side.group.ResourceURI != side.path || len(side.group.Connectors) > maxCDUConnectors {
			m.err = ErrCoolingMetricsInvalid
			return
		}
		for _, c := range side.group.Connectors {
			if !redfishID.MatchString(c.ID) || c.ResourceURI != side.path+"/"+c.ID {
				m.err = ErrCoolingMetricsInvalid
				return
			}
			labels := l.with("connector_id", c.ID)
			m.gauge("ccp_cdu_connector_info", "Connector observed in the corresponding group.", labels, 1)
			m.reading("ccp_cdu_flow_cubic_meters_per_second", "Device-reported signed volumetric flow.", labels, c.FlowLitersPerMinute, 1, 60000)
			m.reading("ccp_cdu_supply_temperature_celsius", "Device-reported supply temperature.", labels, c.SupplyTemperatureCelsius, 1, 1)
			m.reading("ccp_cdu_return_temperature_celsius", "Device-reported return temperature.", labels, c.ReturnTemperatureCelsius, 1, 1)
			m.reading("ccp_cdu_differential_temperature_celsius", "Device-reported temperature difference.", labels, c.DeltaTemperatureCelsius, 1, 1)
			m.reading("ccp_cdu_supply_pressure_pascals", "Device-reported supply pressure.", labels, c.SupplyPressureKPa, 1000, 1)
			m.reading("ccp_cdu_return_pressure_pascals", "Device-reported return pressure.", labels, c.ReturnPressureKPa, 1000, 1)
			m.reading("ccp_cdu_differential_pressure_pascals", "Device-reported signed pressure difference.", labels, c.DeltaPressureKPa, 1000, 1)
			m.reading("ccp_cdu_reported_heat_watts", "Device-reported heat removal, not electrical power or cooling headroom.", labels, c.HeatRemovedKW, 1000, 1)
		}
	}
	m.gauge("ccp_cdu_leak_detection_present", "Whether the leak detection resource was advertised.", base, metricPresent(s.LeakDetection != nil))
	if s.LeakDetection == nil {
		return
	}
	if s.LeakDetection.ResourceURI != root+"/LeakDetection" || len(s.LeakDetection.Detectors) > maxCDULeakDetectors {
		m.err = ErrCoolingMetricsInvalid
		return
	}
	m.gauge("ccp_cdu_leak_detector_list_present", "Whether a detector list was reported, not whether detection is healthy.", base, metricPresent(s.LeakDetection.Detectors != nil))
	if s.LeakDetection.Detectors == nil {
		return
	}
	counts := map[string]int{"ok": 0, "warning": 0, "critical": 0, "unknown": 0}
	for _, d := range s.LeakDetection.Detectors {
		counts[cduHealthLabel(d.State)]++
	}
	for state, count := range counts {
		m.gauge("ccp_cdu_leak_detector_count", "Number of reported detectors by bounded state, not a leak-free assertion.", base.with("state", state), float64(count))
	}
}
