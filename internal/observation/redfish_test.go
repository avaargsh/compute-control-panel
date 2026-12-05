package observation

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testMetricsPath = "/redfish/v1/Chassis/Chassis1/EnvironmentMetrics"

func metricsBody(fields string) string {
	return `{"@odata.id":"` + testMetricsPath + `","@odata.type":"#EnvironmentMetrics.v1_5_0.EnvironmentMetrics"` + fields + `}`
}

func redfishConfig(s *httptest.Server) RedfishConfig {
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	return RedfishConfig{Endpoint: s.URL, ChassisID: "Chassis1", SourceID: "bmc-1", Roots: roots, Username: "reader", Password: "secret", TTL: time.Minute}
}

func TestRedfishEnvironmentMetrics(t *testing.T) {
	body := metricsBody(`,"PowerWatts":{"Reading":0,"DataSourceUri":"/redfish/v1/Chassis/Chassis1/Sensors/TotalPower"},"TemperatureCelsius":{"Reading":23.5}`)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, auth := r.BasicAuth()
		if r.Method != http.MethodGet || r.URL.RequestURI() != testMetricsPath || !auth || user != "reader" || password != "secret" {
			t.Errorf("unexpected request: %s %s (authenticated=%v)", r.Method, r.URL.Path, auth)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}))
	defer server.Close()
	r, err := NewRedfishReader(redfishConfig(server))
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.SourceID != "bmc-1" || got.ChassisID != "Chassis1" || got.ResourceURI != testMetricsPath || got.Schema != "#EnvironmentMetrics.v1_5_0.EnvironmentMetrics" || got.BodySHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(body))) {
		t.Fatalf("missing provenance: %+v", got)
	}
	if got.PowerWatts == nil || got.PowerWatts.Value != 0 || got.PowerWatts.DataSourceURI != "/redfish/v1/Chassis/Chassis1/Sensors/TotalPower" || got.TemperatureCelsius == nil || got.TemperatureCelsius.Value != 23.5 {
		t.Fatalf("incorrect readings: %+v", got)
	}
	if got.FinishedAt.Before(got.StartedAt) || got.ExpiresAt != got.StartedAt.Add(time.Minute) || !got.CollectionFreshAt(got.FinishedAt) || got.CollectionFreshAt(got.ExpiresAt) || got.CollectionFreshAt(got.StartedAt.Add(-time.Second)) {
		t.Fatalf("incorrect collection window: %+v", got)
	}
}

func TestRedfishMissingAndInvalidReadings(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		invalid    bool
	}{
		{"missing", metricsBody(""), false},
		{"null", metricsBody(`,"PowerWatts":null,"TemperatureCelsius":{"Reading":null}`), false},
		{"negative-power", metricsBody(`,"PowerWatts":{"Reading":-1}`), true},
		{"impossible-temperature", metricsBody(`,"TemperatureCelsius":{"Reading":-274}`), true},
		{"bad-type", metricsBody(`,"PowerWatts":{"Reading":"100"}`), true},
		{"overflow", metricsBody(`,"PowerWatts":{"Reading":1e999}`), true},
		{"wrong-resource", strings.Replace(metricsBody(""), "Chassis1", "OtherChassis", 1), true},
		{"wrong-schema", strings.Replace(metricsBody(""), "#EnvironmentMetrics.v1_5_0.EnvironmentMetrics", "#Sensor.v1_0_0.Sensor", 1), true},
		{"foreign-source", metricsBody(`,"PowerWatts":{"Reading":4,"DataSourceUri":"https://other.example/sensor"}`), true},
		{"duplicate-reading", metricsBody(`,"PowerWatts":{"Reading":4,"Reading":5}`), true},
		{"duplicate-field", metricsBody(`,"PowerWatts":{"Reading":4},"PowerWatts":{"Reading":5}`), true},
		{"case-variant", metricsBody(`,"PowerWatts":{"reading":4}`), false},
		{"trailing", metricsBody("") + ` {}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, tc.body)
			}))
			defer s.Close()
			r, err := NewRedfishReader(redfishConfig(s))
			if err != nil {
				t.Fatal(err)
			}
			got, err := r.Collect(context.Background())
			if tc.invalid {
				if !errors.Is(err, ErrSourceInvalid) || got.SourceID != "" {
					t.Fatalf("expected empty invalid result, got %+v %v", got, err)
				}
				return
			}
			if err != nil || got.PowerWatts != nil || got.TemperatureCelsius != nil {
				t.Fatalf("missing metrics are not zero: %+v %v", got, err)
			}
		})
	}
}

func TestRedfishTrustAndFailureBoundaries(t *testing.T) {
	var redirected atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected.Add(1); w.WriteHeader(200) }))
	defer target.Close()
	for _, tc := range []struct {
		name              string
		code              int
		contentType, body string
		want              error
	}{
		{"authentication", 401, "", "credential detail", ErrSourceAuthentication},
		{"permission", 403, "", "permission detail", ErrSourcePermission},
		{"unsupported-endpoint", 404, "", "", ErrSourceUnavailable},
		{"redirect", 302, "", "", ErrSourceUnavailable},
		{"bad-content-type", 200, "text/html", metricsBody(""), ErrSourceInvalid},
		{"oversized", 200, "application/json", strings.Repeat("x", 64<<10+1), ErrSourceInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", target.URL)
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(tc.code)
				fmt.Fprint(w, tc.body)
			}))
			defer s.Close()
			r, err := NewRedfishReader(redfishConfig(s))
			if err != nil {
				t.Fatal(err)
			}
			got, err := r.Collect(context.Background())
			if !errors.Is(err, tc.want) || got.SourceID != "" {
				t.Fatalf("want %v, got %+v %v", tc.want, got, err)
			}
		})
	}
	if redirected.Load() != 0 {
		t.Fatal("followed redirect")
	}
	cfg := redfishConfig(target)
	cfg.Roots = x509.NewCertPool()
	r, err := NewRedfishReader(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Collect(context.Background()); !errors.Is(err, ErrSourceUnavailable) {
		t.Fatalf("untrusted TLS accepted: %v", err)
	}
	for _, apply := range []func(*RedfishConfig){func(c *RedfishConfig) { c.Endpoint = "http://example.com" }, func(c *RedfishConfig) { c.Endpoint += "/redfish" }, func(c *RedfishConfig) { c.ChassisID = "../Other" }, func(c *RedfishConfig) { c.Roots = nil }, func(c *RedfishConfig) { c.TTL = 0 }, func(c *RedfishConfig) { c.Username = "x:y" }, func(c *RedfishConfig) { c.Password = "" }} {
		cfg := redfishConfig(target)
		apply(&cfg)
		if _, err := NewRedfishReader(cfg); err == nil {
			t.Fatal("invalid configuration accepted")
		}
	}
}

func TestRedfishCancellation(t *testing.T) {
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer s.Close()
	r, err := NewRedfishReader(redfishConfig(s))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	got, err := r.Collect(ctx)
	if !errors.Is(err, ErrSourceUnavailable) || got.SourceID != "" {
		t.Fatalf("cancelled read returned %+v %v", got, err)
	}
}
