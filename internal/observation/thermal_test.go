package observation

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func thermalFixture(t *testing.T) CoolingDomainObservation {
	t.Helper()
	fixture := cduFixture()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, ok := fixture[r.URL.Path]
		if !ok || r.Method != "GET" {
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, data)
	}))
	defer server.Close()
	reader, err := NewCDURedfishReader(cduConfig(server))
	if err != nil {
		t.Fatal(err)
	}
	var bmcRequests atomic.Int32
	host := labFacilityRoute(t, labServer(t, &bmcRequests))
	host.CoolingDomainIDs = []string{"domain-a", "domain-b"}
	topology, err := NewFacilityTopology("rev-1", []FacilityHostRoute{host}, []FacilityCDURoute{
		{FacilityID: "dc-1", CoolingDomainIDs: []string{"domain-a", "domain-b"}, Redfish: reader},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := topology.ObserveCoolingDomain(context.Background(), "dc-1", "domain-a")
	if err != nil || bmcRequests.Load() != 0 {
		t.Fatalf("fixture observation: %+v %v", got, err)
	}
	return got
}

func testHeatProfile(o CoolingDomainObservation, connector CDUConnector) ConnectorHeatProfile {
	source := o.CDUs[0].Redfish
	return ConnectorHeatProfile{
		TopologyRevision: o.TopologyRevision, FacilityID: o.FacilityID, SourceID: source.SourceID, CDUID: source.CDUID, ConnectorURI: connector.ResourceURI, ProfileRevision: "calibration-1",
		DensityKGPerM3: 1000, DensityErrorKGPerM3: 10, SpecificHeatJPerKGK: 4180, SpecificHeatErrorJPerKGK: 50,
		FlowErrorLPM: 1, TemperatureErrorCelsius: 0.2, MinTemperatureCelsius: 0, MaxTemperatureCelsius: 80, MaxFlowLPM: 100,
	}
}

func closeHeat(a, b float64) bool { return math.Abs(a-b) < 1e-8 }

func TestCoolingHeatRetainsRawAndDerivedEvidence(t *testing.T) {
	o := thermalFixture(t)
	c := o.CDUs[0].Redfish.Primary.Connectors[0]
	profile := testHeatProfile(o, c)
	report, err := AssessCoolingHeat(o, []ConnectorHeatProfile{profile}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if report.TopologyRevision != o.TopologyRevision || !report.ExpiresAt.Equal(o.ExpiresAt) || len(report.CDUs) != 1 || len(report.CDUs[0].CoolingDomainIDs) != 2 {
		t.Fatalf("scope lost: %+v", report)
	}
	primary := report.CDUs[0].Primary[0]
	secondary := report.CDUs[0].Secondary[0]
	if primary.ReportedHeatKW == nil || primary.ReportedHeatKW.Value != 25.48 || primary.Estimate == nil || primary.Profile == nil || primary.Profile.ProfileRevision != "calibration-1" || primary.Evidence.URI != c.ResourceURI || len(primary.Evidence.BodySHA256) != 64 || primary.ReasonCode != "" {
		t.Fatalf("lost readings/evidence: %+v", primary)
	}
	// 42 L/min * 1000 kg/m3 * 4180 J/kg/K * 10 K / 60,000 / 1000
	if !closeHeat(primary.Estimate.HeatKW, 29.26) || !closeHeat(primary.Estimate.LowerKW, 41.0/60000*990*4130*9.6/1000) || !closeHeat(primary.Estimate.UpperKW, 43.0/60000*1010*4230*10.4/1000) {
		t.Fatalf("bad estimate: %+v", primary.Estimate)
	}
	if secondary.ReportedHeatKW == nil || secondary.ReportedHeatKW.Value != 25.31 || secondary.Estimate != nil || secondary.ReasonCode != "PROFILE_MISSING" || secondary.FlowLPM == nil || secondary.FlowLPM.Value != 0 || secondary.SupplyTemperatureCelsius != nil {
		t.Fatalf("missing sensor converted to zero: %+v", secondary)
	}
	// Result must not alias the input snapshot/profile.
	primary.Profile.DensityKGPerM3 = 0
	if profile.DensityKGPerM3 != 1000 {
		t.Fatal("profile aliased")
	}
	primary.ReportedHeatKW.Value = 0
	primary.FlowLPM.Value = 0
	report.CDUs[0].CoolingDomainIDs[0] = "changed"
	if c.HeatRemovedKW.Value != 25.48 || c.FlowLitersPerMinute.Value != 42 || o.CDUs[0].CoolingDomainIDs[0] != "domain-a" {
		t.Fatal("derived report mutated source")
	}
}

func TestCoolingHeatDiagnosticUnknownAndSignedInterval(t *testing.T) {
	for _, tc := range []struct {
		name   string
		alter  func(*CDUConnector, *ConnectorHeatProfile)
		reason string
		want   *float64
	}{
		{"missing flow", func(c *CDUConnector, p *ConnectorHeatProfile) { c.FlowLitersPerMinute = nil }, "READING_MISSING", nil},
		{"missing return", func(c *CDUConnector, p *ConnectorHeatProfile) { c.ReturnTemperatureCelsius = nil }, "READING_MISSING", nil},
		{"non-pair", func(c *CDUConnector, p *ConnectorHeatProfile) { c.ConnectorType = "Supply" }, "CONNECTOR_NOT_PAIR", nil},
		{"negative flow", func(c *CDUConnector, p *ConnectorHeatProfile) { c.FlowLitersPerMinute.Value = -1 }, "OUTSIDE_MODEL_RANGE", nil},
		{"temp outside profile", func(c *CDUConnector, p *ConnectorHeatProfile) { p.MaxTemperatureCelsius = 40 }, "OUTSIDE_MODEL_RANGE", nil},
		{"flow outside uncertainty range", func(c *CDUConnector, p *ConnectorHeatProfile) { p.MaxFlowLPM = 42 }, "OUTSIDE_MODEL_RANGE", nil},
		{"model arithmetic overflow", func(c *CDUConnector, p *ConnectorHeatProfile) {
			p.DensityKGPerM3 = 1e200
			p.SpecificHeatJPerKGK = 1e200
		}, "INVALID_MODEL_RESULT", nil},
		{"zero flow", func(c *CDUConnector, p *ConnectorHeatProfile) { c.FlowLitersPerMinute.Value = 0 }, "", new(float64)},
		{"reverse temperature gradient", func(c *CDUConnector, p *ConnectorHeatProfile) { c.ReturnTemperatureCelsius.Value = 20 }, "", func() *float64 { v := -29.26; return &v }()},
		{"zero delta", func(c *CDUConnector, p *ConnectorHeatProfile) {
			c.ReturnTemperatureCelsius.Value = c.SupplyTemperatureCelsius.Value
		}, "", new(float64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := thermalFixture(t)
			c := &o.CDUs[0].Redfish.Primary.Connectors[0]
			p := testHeatProfile(o, *c)
			tc.alter(c, &p)
			got, err := AssessCoolingHeat(o, []ConnectorHeatProfile{p}, time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			result := got.CDUs[0].Primary[0]
			if result.ReasonCode != tc.reason || result.Profile == nil {
				t.Fatalf("wrong reason: %+v", result)
			}
			if tc.want == nil {
				if result.Estimate != nil {
					t.Fatal("unexpected estimate")
				}
				return
			}
			if result.Estimate == nil || !closeHeat(result.Estimate.HeatKW, *tc.want) || result.Estimate.LowerKW > result.Estimate.HeatKW || result.Estimate.UpperKW < result.Estimate.HeatKW || result.Estimate.LowerKW == result.Estimate.UpperKW {
				t.Fatalf("wrong signed/zero estimate: %+v", result)
			}
		})
	}
}

func TestCoolingHeatInvalidScopeProfileAndEvidence(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(*CoolingDomainObservation, *ConnectorHeatProfile)
	}{
		{"wrong revision", func(o *CoolingDomainObservation, p *ConnectorHeatProfile) { p.TopologyRevision = "other" }},
		{"wrong facility", func(o *CoolingDomainObservation, p *ConnectorHeatProfile) { p.FacilityID = "other" }},
		{"different source", func(o *CoolingDomainObservation, p *ConnectorHeatProfile) { p.SourceID = "other" }},
		{"different CDU", func(o *CoolingDomainObservation, p *ConnectorHeatProfile) { p.CDUID = "other" }},
		{"different connector", func(o *CoolingDomainObservation, p *ConnectorHeatProfile) { p.ConnectorURI += "-other" }},
		{"nonfinite raw reading", func(o *CoolingDomainObservation, p *ConnectorHeatProfile) {
			o.CDUs[0].Redfish.Primary.Connectors[0].FlowLitersPerMinute.Value = math.NaN()
		}},
		{"invalid reported heat", func(o *CoolingDomainObservation, p *ConnectorHeatProfile) {
			o.CDUs[0].Redfish.Primary.Connectors[0].HeatRemovedKW.Value = math.Inf(1)
		}},
		{"unsafe sensor evidence", func(o *CoolingDomainObservation, p *ConnectorHeatProfile) {
			o.CDUs[0].Redfish.Primary.Connectors[0].FlowLitersPerMinute.DataSourceURI = "https://foreign.invalid"
		}},
		{"no calibration revision", func(o *CoolingDomainObservation, p *ConnectorHeatProfile) { p.ProfileRevision = "" }},
		{"invalid density", func(o *CoolingDomainObservation, p *ConnectorHeatProfile) { p.DensityKGPerM3 = math.Inf(1) }},
		{"invalid uncertainty", func(o *CoolingDomainObservation, p *ConnectorHeatProfile) { p.DensityErrorKGPerM3 = p.DensityKGPerM3 }},
		{"no uncertainty", func(o *CoolingDomainObservation, p *ConnectorHeatProfile) { p.TemperatureErrorCelsius = 0 }},
		{"wrong body hash", func(o *CoolingDomainObservation, p *ConnectorHeatProfile) {
			for i := range o.CDUs[0].Redfish.Resources {
				if o.CDUs[0].Redfish.Resources[i].URI == p.ConnectorURI {
					o.CDUs[0].Redfish.Resources[i].BodySHA256 = "bad"
				}
			}
		}},
		{"missing evidence", func(o *CoolingDomainObservation, p *ConnectorHeatProfile) {
			for i := range o.CDUs[0].Redfish.Resources {
				if o.CDUs[0].Redfish.Resources[i].URI == p.ConnectorURI {
					o.CDUs[0].Redfish.Resources[i].URI += "-other"
				}
			}
		}},
		{"duplicate connector", func(o *CoolingDomainObservation, p *ConnectorHeatProfile) {
			g := o.CDUs[0].Redfish.Primary
			g.Connectors = append(g.Connectors, g.Connectors[0])
		}},
		{"cross-side connector", func(o *CoolingDomainObservation, p *ConnectorHeatProfile) {
			o.CDUs[0].Redfish.Secondary.Connectors[0] = o.CDUs[0].Redfish.Primary.Connectors[0]
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := thermalFixture(t)
			p := testHeatProfile(o, o.CDUs[0].Redfish.Primary.Connectors[0])
			tc.alter(&o, &p)
			got, err := AssessCoolingHeat(o, []ConnectorHeatProfile{p}, time.Now().UTC())
			if !errors.Is(err, ErrCoolingHeatInvalid) || len(got.CDUs) != 0 {
				t.Fatalf("invalid input accepted: %+v %v", got, err)
			}
		})
	}
	o := thermalFixture(t)
	p := testHeatProfile(o, o.CDUs[0].Redfish.Primary.Connectors[0])
	if got, err := AssessCoolingHeat(o, []ConnectorHeatProfile{p, p}, time.Now().UTC()); !errors.Is(err, ErrCoolingHeatInvalid) || len(got.CDUs) != 0 {
		t.Fatalf("duplicate profile accepted: %+v %v", got, err)
	}
	if got, err := AssessCoolingHeat(o, []ConnectorHeatProfile{p}, o.ExpiresAt); !errors.Is(err, ErrCoolingHeatInvalid) || len(got.CDUs) != 0 {
		t.Fatalf("expired data accepted: %+v %v", got, err)
	}
}

func TestCoolingHeatMissingAndSeparateSideModels(t *testing.T) {
	o := thermalFixture(t)
	one, err := AssessCoolingHeat(o, nil, time.Now().UTC())
	if err != nil || one.CDUs[0].Primary[0].ReportedHeatKW == nil || one.CDUs[0].Primary[0].Estimate != nil || one.CDUs[0].Primary[0].ReasonCode != "PROFILE_MISSING" {
		t.Fatalf("reported-only result: %+v %v", one, err)
	}
	// Secondary profile alone cannot fill a missing sensor from primary.
	second := testHeatProfile(o, o.CDUs[0].Redfish.Secondary.Connectors[0])
	two, err := AssessCoolingHeat(o, []ConnectorHeatProfile{second}, time.Now().UTC())
	if err != nil || two.CDUs[0].Primary[0].Estimate != nil || two.CDUs[0].Secondary[0].ReasonCode != "READING_MISSING" {
		t.Fatalf("cross-side estimation: %+v %v", two, err)
	}
	// Separate profiles on each side, with explicit differing fluid properties.
	// Synthetic in-process input to exercise the projection, not new hardware evidence.
	c := &o.CDUs[0].Redfish.Secondary.Connectors[0]
	c.FlowLitersPerMinute = &RedfishReading{Value: 60}
	c.SupplyTemperatureCelsius = &RedfishReading{Value: 43}
	second.DensityKGPerM3 = 1050
	second.SpecificHeatJPerKGK = 3500
	first := testHeatProfile(o, o.CDUs[0].Redfish.Primary.Connectors[0])
	both, err := AssessCoolingHeat(o, []ConnectorHeatProfile{second, first}, time.Now().UTC())
	if err != nil || both.CDUs[0].Primary[0].Estimate == nil || both.CDUs[0].Secondary[0].Estimate == nil {
		t.Fatalf("separate estimation: %+v %v", both, err)
	}
	if !closeHeat(both.CDUs[0].Primary[0].Estimate.HeatKW, 29.26) || !closeHeat(both.CDUs[0].Secondary[0].Estimate.HeatKW, 18.375) {
		t.Fatalf("fluid profiles conflated: %+v", both)
	}
}
