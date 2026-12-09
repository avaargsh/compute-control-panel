package observation

import (
	"bytes"
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const cduLabels = `{cdu_id="1",source_id="cdu-source"}`
const primaryLabels = `{cdu_id="1",connector_id="a",side="primary",source_id="cdu-source"}`
const secondaryLabels = `{cdu_id="1",connector_id="b",side="secondary",source_id="cdu-source"}`

func TestCDUMetricsRawUnitsAbsenceAndBoundedLabels(t *testing.T) {
	o := thermalFixture(t)
	s := o.CDUs[0].Redfish
	now := time.Now().UTC()
	// Arbitrary firmware values and detector names may never become labels.
	s.Health = "firmware-unknown\"\nccp_injected 1"
	s.LeakDetection.Detectors[0].DeviceName = "private-detector"
	got, err := RenderCDUMetrics(s, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		"ccp_cdu_power_watts" + cduLabels + " 1000",
		"ccp_cdu_flow_cubic_meters_per_second" + primaryLabels + " 0.0007",
		"ccp_cdu_flow_cubic_meters_per_second" + secondaryLabels + " 0",
		"ccp_cdu_supply_temperature_celsius" + primaryLabels + " 30",
		"ccp_cdu_return_temperature_celsius" + secondaryLabels + " 48",
		"ccp_cdu_differential_pressure_pascals" + secondaryLabels + " -34000",
		"ccp_cdu_reported_heat_watts" + primaryLabels + " 25480",
		`ccp_cdu_health_info{cdu_id="1",source_id="cdu-source",state="unknown"} 1`,
		`ccp_cdu_leak_detector_count{cdu_id="1",source_id="cdu-source",state="critical"} 1`,
		`ccp_cdu_leak_detector_count{cdu_id="1",source_id="cdu-source",state="unknown"} 1`,
		"ccp_cdu_collection_finished_timestamp_seconds" + cduLabels,
		"ccp_cdu_export_expires_timestamp_seconds" + cduLabels,
	} {
		if !strings.Contains(string(got), line) {
			t.Errorf("missing %s in\n%s", line, got)
		}
	}
	for _, forbidden := range []string{"ccp_injected", "private-detector", "ccp_cdu_supply_temperature_celsius" + secondaryLabels, "ccp_cdu_modeled_heat_watts", "cooling_domain_id=", "capacity", "fixture-secret"} {
		if strings.Contains(string(got), forbidden) {
			t.Errorf("unexpected: %s", forbidden)
		}
	}
	repeat, err := RenderCDUMetrics(s, now)
	if err != nil || !bytes.Equal(got, repeat) {
		t.Fatal("nondeterministic output")
	}
	if got, err := RenderCDUMetrics(s, s.ExpiresAt); !errors.Is(err, ErrCoolingMetricsInvalid) || len(got) != 0 {
		t.Fatalf("stale export: %s %v", got, err)
	}
}

func TestCoolingDomainMetricsModelAndSharedMembership(t *testing.T) {
	o := thermalFixture(t)
	p := testHeatProfile(o, o.CDUs[0].Redfish.Primary.Connectors[0])
	got, err := RenderCoolingDomainMetrics(o, []ConnectorHeatProfile{p}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		"ccp_cdu_reported_heat_watts" + primaryLabels + " 25480",
		"ccp_cdu_modeled_heat_watts" + primaryLabels + " 29260",
		"ccp_cdu_modeled_heat_lower_watts" + primaryLabels,
		"ccp_cdu_modeled_heat_upper_watts" + primaryLabels,
		"ccp_cdu_heat_model_available" + primaryLabels + " 1",
		"ccp_cdu_heat_model_available" + secondaryLabels + " 0",
		`ccp_cdu_heat_model_unavailable_info{cdu_id="1",connector_id="b",reason="PROFILE_MISSING",side="secondary",source_id="cdu-source"} 1`,
		`ccp_cdu_cooling_domain_info{cdu_id="1",cooling_domain_id="domain-a",facility_id="dc-1",source_id="cdu-source"} 1`,
		`ccp_cdu_cooling_domain_info{cdu_id="1",cooling_domain_id="domain-b",facility_id="dc-1",source_id="cdu-source"} 1`,
	} {
		if !strings.Contains(string(got), line) {
			t.Errorf("missing %s in\n%s", line, got)
		}
	}
	if strings.Count(string(got), "ccp_cdu_reported_heat_watts"+primaryLabels) != 1 || strings.Contains(string(got), "ccp_cdu_modeled_heat_watts"+secondaryLabels) || strings.Contains(string(got), "calibration-1") {
		t.Fatal("duplicate, fabricated or high-cardinality model output")
	}
	bad := p
	bad.FacilityID = "foreign"
	if got, err := RenderCoolingDomainMetrics(o, []ConnectorHeatProfile{bad}, time.Now().UTC()); err == nil || len(got) != 0 {
		t.Fatal("invalid calibration exported")
	}
}

func TestCDUMetricsRejectsInvalidOrDuplicateSeries(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(*CDUSnapshot)
	}{
		{"invalid id", func(s *CDUSnapshot) { s.SourceID = "bad\"\nlabel" }},
		{"duplicate connector", func(s *CDUSnapshot) { s.Primary.Connectors = append(s.Primary.Connectors, s.Primary.Connectors[0]) }},
		{"wrong side path", func(s *CDUSnapshot) { s.Secondary.Connectors[0] = s.Primary.Connectors[0] }},
		{"nonfinite power", func(s *CDUSnapshot) { s.PowerWatts.Value = math.Inf(1) }},
		{"conversion overflow", func(s *CDUSnapshot) { s.Primary.Connectors[0].HeatRemovedKW.Value = math.MaxFloat64 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := thermalFixture(t)
			s := o.CDUs[0].Redfish
			tc.alter(&s)
			if got, err := RenderCDUMetrics(s, time.Now().UTC()); !errors.Is(err, ErrCoolingMetricsInvalid) || len(got) != 0 {
				t.Fatalf("invalid metrics: %s %v", got, err)
			}
		})
	}
}

func TestCDUMetricsUnknownLeakNotZero(t *testing.T) {
	o := thermalFixture(t)
	s := o.CDUs[0].Redfish
	s.LeakDetection = nil
	s.Primary = nil
	got, err := RenderCDUMetrics(s, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(got, []byte("ccp_cdu_leak_detector_count")) || !bytes.Contains(got, []byte("ccp_cdu_leak_detection_present"+cduLabels+" 0")) || !bytes.Contains(got, []byte(`ccp_cdu_connector_group_present{cdu_id="1",side="primary",source_id="cdu-source"} 0`)) {
		t.Fatalf("unknown group or leak fabricated: %s", got)
	}
}

func TestCoolingDomainMetricsUsesEarliestExpiry(t *testing.T) {
	var hostRequests, aRequests, bRequests atomic.Int32
	host := labFacilityRoute(t, labServer(t, &hostRequests))
	host.CoolingDomainIDs = []string{"domain-a"}
	a := coolingServer(t, "a", 200, &aRequests, 10*time.Second)
	b := coolingServer(t, "b", 200, &bRequests, time.Minute)
	topology, err := NewFacilityTopology("rev-1", []FacilityHostRoute{host}, []FacilityCDURoute{
		{FacilityID: "dc-1", CoolingDomainIDs: []string{"domain-a"}, Redfish: a},
		{FacilityID: "dc-1", CoolingDomainIDs: []string{"domain-a"}, Redfish: b},
	})
	if err != nil {
		t.Fatal(err)
	}
	o, err := topology.ObserveCoolingDomain(context.Background(), "dc-1", "domain-a")
	if err != nil {
		t.Fatal(err)
	}
	got, err := RenderCoolingDomainMetrics(o, nil, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	deadline := strconv.FormatFloat(metricTimestamp(o.ExpiresAt), 'g', -1, 64)
	for _, label := range []string{`{cdu_id="a",source_id="source-a"}`, `{cdu_id="b",source_id="source-b"}`} {
		if !strings.Contains(string(got), "ccp_cdu_export_expires_timestamp_seconds"+label+" "+deadline+"\n") {
			t.Fatalf("domain expiry not applied to %s: %s", label, got)
		}
	}
	if got, err := RenderCoolingDomainMetrics(o, nil, o.ExpiresAt); err == nil || len(got) != 0 {
		t.Fatal("expired domain exported")
	}
}
