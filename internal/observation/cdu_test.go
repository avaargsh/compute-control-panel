package observation

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const cduPath = "/redfish/v1/ThermalEquipment/CDUs/1"

func cduResource(uri, schema, fields string) string {
	return fmt.Sprintf(`{"@odata.id":%q,"@odata.type":%q%s}`, uri, schema, fields)
}
func cduLink(uri string) string { return fmt.Sprintf(`{"@odata.id":%q}`, uri) }
func cduConfig(s *httptest.Server) CDURedfishConfig {
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	return CDURedfishConfig{Endpoint: s.URL, CDUID: "1", SourceID: "cdu-source", Roots: roots, Username: "reader", Password: "secret", TTL: time.Minute}
}
func cduFixture() map[string]string {
	p, s := cduPath+"/PrimaryCoolantConnectors", cduPath+"/SecondaryCoolantConnectors"
	return map[string]string{
		cduPath:                         cduResource(cduPath, "#CoolingUnit.v1_5_0.CoolingUnit", `,"Id":"1","EquipmentType":"CDU","Status":{"State":"Enabled","Health":"Warning","HealthRollup":"Critical"},"PrimaryCoolantConnectors":`+cduLink(p)+`,"SecondaryCoolantConnectors":`+cduLink(s)+`,"EnvironmentMetrics":`+cduLink(cduPath+"/EnvironmentMetrics")+`,"LeakDetection":`+cduLink(cduPath+"/LeakDetection")+`,"Actions":{"target":"https://external.invalid/write"}`),
		p:                               cduResource(p, "#CoolantConnectorCollection.CoolantConnectorCollection", `,"Members@odata.count":1,"Members":[`+cduLink(p+"/a")+`]`),
		s:                               cduResource(s, "#CoolantConnectorCollection.CoolantConnectorCollection", `,"Members@odata.count":1,"Members":[`+cduLink(s+"/b")+`]`),
		p + "/a":                        cduResource(p+"/a", "#CoolantConnector.v1_3_0.CoolantConnector", `,"Id":"a","CoolantConnectorType":"Pair","FlowLitersPerMinute":{"Reading":42},"SupplyTemperatureCelsius":{"Reading":30},"ReturnTemperatureCelsius":{"Reading":40},"DeltaPressurekPa":{"Reading":138},"HeatRemovedkW":{"Reading":25.48}`),
		s + "/b":                        cduResource(s+"/b", "#CoolantConnector.v1_3_0.CoolantConnector", `,"Id":"b","CoolantConnectorType":"Pair","FlowLitersPerMinute":{"Reading":0},"SupplyTemperatureCelsius":{"Reading":null},"ReturnTemperatureCelsius":{"Reading":48},"DeltaPressurekPa":{"Reading":-34},"HeatRemovedkW":{"Reading":25.31},"RatedFlowLitersPerMinute":50,"FlowControlLitersPerMinute":{"SetPoint":43}`),
		cduPath + "/EnvironmentMetrics": cduResource(cduPath+"/EnvironmentMetrics", "#EnvironmentMetrics.v1_5_0.EnvironmentMetrics", `,"PowerWatts":{"Reading":1000}`),
		cduPath + "/LeakDetection":      cduResource(cduPath+"/LeakDetection", "#LeakDetection.v1_2_0.LeakDetection", `,"LeakDetectorGroups":[{"GroupName":"Rack 1","Detectors":[{"DeviceName":"Leak A","DataSourceUri":"/redfish/v1/Chassis/CDU/LeakDetectors/A","DetectorState":"Critical"},{"DeviceName":"Leak B"}]}]`),
	}
}
func TestCDURedfishReadOnly(t *testing.T) {
	fixture := cduFixture()
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		u, p, ok := r.BasicAuth()
		if r.Method != "GET" || !ok || u != "reader" || p != "secret" || r.URL.RawQuery != "" {
			t.Error("unexpected request")
			w.WriteHeader(400)
			return
		}
		body, ok := fixture[r.URL.Path]
		if !ok {
			t.Errorf("unexpected resource: %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}))
	defer server.Close()
	reader, err := NewCDURedfishReader(cduConfig(server))
	if err != nil {
		t.Fatal(err)
	}
	got, err := reader.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.CDUID != "1" || got.SourceID != "cdu-source" || got.Health != "Warning" || got.HealthRollup != "Critical" || got.Primary == nil || got.Secondary == nil || len(got.Primary.Connectors) != 1 || len(got.Secondary.Connectors) != 1 {
		t.Fatalf("incorrect unit: %+v", got)
	}
	a, b := got.Primary.Connectors[0], got.Secondary.Connectors[0]
	if a.FlowLitersPerMinute == nil || a.FlowLitersPerMinute.Value != 42 || a.HeatRemovedKW == nil || a.HeatRemovedKW.Value != 25.48 || b.FlowLitersPerMinute == nil || b.FlowLitersPerMinute.Value != 0 || b.SupplyTemperatureCelsius != nil || b.DeltaPressureKPa == nil || b.DeltaPressureKPa.Value != -34 {
		t.Fatalf("incorrect connector readings: %+v %+v", a, b)
	}
	if got.PowerWatts == nil || got.PowerWatts.Value != 1000 || got.LeakDetection == nil || len(got.LeakDetection.Detectors) != 2 || got.LeakDetection.Detectors[0].State != "Critical" || got.LeakDetection.Detectors[1].State != "" {
		t.Fatalf("incorrect optional sensors: %+v", got)
	}
	if len(got.Resources) != 7 || requests.Load() != 7 || !got.CollectionFreshAt(got.FinishedAt) || got.CollectionFreshAt(got.ExpiresAt) {
		t.Fatalf("incorrect evidence: %+v", got)
	}
	for _, r := range got.Resources {
		digest := sha256.Sum256([]byte(fixture[r.URI]))
		if r.BodySHA256 != hex.EncodeToString(digest[:]) || r.StartedAt.Before(got.StartedAt) || r.FinishedAt.After(got.FinishedAt) {
			t.Fatalf("bad resource proof: %+v", r)
		}
	}
}
func TestCDURedfishRejectsUnsafeAndIncompleteDiscovery(t *testing.T) {
	p := cduPath + "/PrimaryCoolantConnectors"
	for _, tc := range []struct {
		name  string
		alter func(map[string]string)
	}{
		{"foreign link", func(m map[string]string) {
			m[cduPath] = strings.Replace(m[cduPath], p, "https://external.invalid/connector", 1)
		}},
		{"wrong unit type", func(m map[string]string) {
			m[cduPath] = strings.Replace(m[cduPath], `"EquipmentType":"CDU"`, `"EquipmentType":"HeatExchanger"`, 1)
		}},
		{"pagination", func(m map[string]string) { m[p] = strings.TrimSuffix(m[p], "}") + `,"Members@odata.nextLink":"/next"}` }},
		{"count mismatch", func(m map[string]string) {
			m[p] = strings.Replace(m[p], `"Members@odata.count":1`, `"Members@odata.count":2`, 1)
		}},
		{"duplicate member", func(m map[string]string) {
			m[p] = cduResource(p, "#CoolantConnectorCollection.CoolantConnectorCollection", `,"Members@odata.count":2,"Members":[`+cduLink(p+"/a")+`,`+cduLink(p+"/a")+`]`)
		}},
		{"other CDU member", func(m map[string]string) {
			m[p] = strings.Replace(m[p], p+"/a", "/redfish/v1/ThermalEquipment/CDUs/2/PrimaryCoolantConnectors/a", 1)
		}},
		{"wrong member id", func(m map[string]string) { m[p+"/a"] = strings.Replace(m[p+"/a"], `"Id":"a"`, `"Id":"b"`, 1) }},
		{"malformed reading", func(m map[string]string) { m[p+"/a"] = strings.Replace(m[p+"/a"], `"Reading":42`, `"Reading":"42"`, 1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := cduFixture()
			tc.alter(fixture)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Error("write requested")
				}
				b, ok := fixture[r.URL.Path]
				if !ok {
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(404)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, b)
			}))
			defer server.Close()
			reader, err := NewCDURedfishReader(cduConfig(server))
			if err != nil {
				t.Fatal(err)
			}
			got, err := reader.Collect(context.Background())
			if !errors.Is(err, ErrSourceInvalid) || got.CDUID != "" || len(got.Resources) != 0 {
				t.Fatalf("invalid traversal returned %+v %v", got, err)
			}
		})
	}
}

func TestCDURedfishChildFailureReturnsNoPartialResult(t *testing.T) {
	fixture := cduFixture()
	delete(fixture, cduPath+"/LeakDetection")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := fixture[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}))
	defer server.Close()
	reader, err := NewCDURedfishReader(cduConfig(server))
	if err != nil {
		t.Fatal(err)
	}
	result, err := reader.Collect(context.Background())
	if !errors.Is(err, ErrSourceUnavailable) || result.CDUID != "" || len(result.Resources) != 0 || result.Primary != nil {
		t.Fatalf("source failure returned partial result: %+v %v", result, err)
	}
}
