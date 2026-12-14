package facility

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func prometheusSeconds(at time.Time) string {
	return fmt.Sprintf("%d.%06d", at.Unix(), at.Nanosecond()/1000)
}

func prometheusFixture(t *testing.T, req *http.Request, observed, scrape time.Time, source string, domain Domain) prometheusResponse {
	t.Helper()
	if req.Method != http.MethodGet || req.URL.Path != "/api/v1/query" {
		t.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
	}
	q := req.URL.Query()
	eval, err := time.Parse(time.RFC3339Nano, q.Get("time"))
	if err != nil {
		t.Error(err)
	}
	if q.Get("lookback_delta") != "2m" || q.Get("timeout") != "5s" {
		t.Error("missing bounded query parameters")
	}
	r := prometheusResponse{Status: "success"}
	r.Data.ResultType = "vector"
	values := []string{"4e4", "5000", "0", prometheusSeconds(observed), "2"}
	for i, metric := range prometheusMetrics {
		for _, timestamp := range []bool{false, true} {
			field, value := metric, values[i]
			labels := map[string]string{"source_id": source, "domain_id": domain.ID, "kind": string(domain.Kind), "job": "meter", "instance": "meter:9090"}
			if timestamp {
				field, value = metric+":timestamp", prometheusSeconds(scrape)
			} else {
				labels["__name__"] = metric
			}
			labels[prometheusField] = field
			rawValue, _ := json.Marshal(value)
			r.Data.Result = append(r.Data.Result, prometheusSeries{Metric: labels, Value: []json.RawMessage{json.RawMessage(prometheusSeconds(eval)), rawValue}})
		}
		if !strings.Contains(q.Get("query"), "timestamp("+metric+"{") {
			t.Errorf("query missing raw timestamp for %s", metric)
		}
	}
	// Response ordering is not a contract.
	slices.Reverse(r.Data.Result)
	return r
}

func TestPrometheusReaderCompleteSnapshot(t *testing.T) {
	source := `meter-"quoted"`
	domain := Domain{ID: "cooling-1", Kind: Cooling}
	scrape := time.Now().UTC().Add(-time.Second).Truncate(time.Millisecond)
	observed := scrape.Add(-10 * time.Second)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !strings.Contains(req.URL.Query().Get("query"), `source_id="meter-\"quoted\""`) ||
			!strings.Contains(req.URL.Query().Get("query"), `domain_id="cooling-1",kind="COOLING"`) {
			t.Error("query scope escaped incorrectly")
		}
		if err := json.NewEncoder(w).Encode(prometheusFixture(t, req, observed, scrape, source, domain)); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	reader, err := NewPrometheusReader(srv.URL, source, domain)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		sample, err := reader.Read(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if sample.SourceID != source || sample.DomainID != domain.ID || sample.Kind != Cooling ||
			sample.Revision != 2 || sample.Quality != TelemetryGood || sample.OperationalWatts != 40000 ||
			sample.UnmanagedWatts == nil || *sample.UnmanagedWatts != 5000 ||
			sample.ActualManagedWatts == nil || *sample.ActualManagedWatts != 0 ||
			!sample.ObservedAt.Equal(observed) || !sample.ValidUntil.Equal(observed.Add(MaxTelemetryLifetime)) {
			t.Fatalf("unexpected sample: %+v", sample)
		}
	}
}

func TestPrometheusReaderRejectsIncompleteOrUntrustedSnapshot(t *testing.T) {
	domain := Domain{ID: "power-1", Kind: Power}
	source := "meter-1"
	scrape := time.Now().UTC().Add(-time.Second).Truncate(time.Millisecond)
	observed := scrape.Add(-time.Second)
	// Fixture result is reversed: revision timestamp is index 0;
	// operational watts index 9. Select by marker to make mutations explicit.
	field := func(r *prometheusResponse, marker string) *prometheusSeries {
		for i := range r.Data.Result {
			if r.Data.Result[i].Metric[prometheusField] == marker {
				return &r.Data.Result[i]
			}
		}
		panic("fixture field missing")
	}
	set := func(r *prometheusResponse, marker, value string) {
		raw, _ := json.Marshal(value)
		field(r, marker).Value[1] = raw
	}
	tests := []struct {
		name   string
		mutate func(*prometheusResponse)
	}{
		{"missing", func(r *prometheusResponse) { r.Data.Result = r.Data.Result[1:] }},
		{"duplicate", func(r *prometheusResponse) { r.Data.Result[0] = r.Data.Result[1] }},
		{"wrong_domain", func(r *prometheusResponse) { r.Data.Result[0].Metric["domain_id"] = "foreign" }},
		{"wrong_kind", func(r *prometheusResponse) { r.Data.Result[0].Metric["kind"] = string(Cooling) }},
		{"wrong_source", func(r *prometheusResponse) { r.Data.Result[0].Metric["source_id"] = "foreign" }},
		{"mixed_instance", func(r *prometheusResponse) { r.Data.Result[0].Metric["instance"] = "replica" }},
		{"missing_instance", func(r *prometheusResponse) {
			for i := range r.Data.Result {
				delete(r.Data.Result[i].Metric, "instance")
			}
		}},
		{"missing_job", func(r *prometheusResponse) {
			for i := range r.Data.Result {
				delete(r.Data.Result[i].Metric, "job")
			}
		}},
		{"wrong_metric", func(r *prometheusResponse) { field(r, prometheusMetrics[0]).Metric["__name__"] = "gpu_power_watts" }},
		{"unknown_field", func(r *prometheusResponse) { r.Data.Result[0].Metric[prometheusField] = "unknown" }},
		{"matrix", func(r *prometheusResponse) { r.Data.ResultType = "matrix" }},
		{"warning", func(r *prometheusResponse) { r.Warnings = []string{"partial result"} }},
		{"info", func(r *prometheusResponse) { r.Infos = []string{"partial result"} }},
		{"api_error", func(r *prometheusResponse) { r.Status = "error" }},
		{"histogram", func(r *prometheusResponse) { r.Data.Result[0].Histogram = json.RawMessage(`[0,{}]`) }},
		{"mixed_scrape", func(r *prometheusResponse) {
			set(r, prometheusMetrics[0]+":timestamp", prometheusSeconds(scrape.Add(-time.Second)))
		}},
		{"future_scrape", func(r *prometheusResponse) {
			set(r, prometheusMetrics[0]+":timestamp", prometheusSeconds(time.Now().Add(time.Hour)))
		}},
		{"future_observation", func(r *prometheusResponse) { set(r, prometheusMetrics[3], prometheusSeconds(scrape.Add(time.Second))) }},
		{"expired_source_fresh_scrape", func(r *prometheusResponse) {
			set(r, prometheusMetrics[3], prometheusSeconds(scrape.Add(-3*time.Minute)))
		}},
		{"evaluation_timestamp", func(r *prometheusResponse) { r.Data.Result[0].Value[0] = json.RawMessage("1") }},
		{"non_string_value", func(r *prometheusResponse) { r.Data.Result[0].Value[1] = json.RawMessage("123") }},
		{"negative", func(r *prometheusResponse) { set(r, prometheusMetrics[1], "-1") }},
		{"nan", func(r *prometheusResponse) { set(r, prometheusMetrics[2], "NaN") }},
		{"inf", func(r *prometheusResponse) { set(r, prometheusMetrics[0], "+Inf") }},
		{"fractional", func(r *prometheusResponse) { set(r, prometheusMetrics[0], "40000.0000000000001") }},
		{"unsafe_integer", func(r *prometheusResponse) { set(r, prometheusMetrics[2], "9007199254740992") }},
		{"huge_exponent", func(r *prometheusResponse) { set(r, prometheusMetrics[0], "1e999999") }},
		{"zero_revision", func(r *prometheusResponse) { set(r, prometheusMetrics[4], "0") }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				r := prometheusFixture(t, req, observed, scrape, source, domain)
				tc.mutate(&r)
				if err := json.NewEncoder(w).Encode(r); err != nil {
					t.Error(err)
				}
			}))
			defer srv.Close()
			reader, err := NewPrometheusReader(srv.URL, source, domain)
			if err != nil {
				t.Fatal(err)
			}
			sample, err := reader.Read(context.Background())
			if !errors.Is(err, ErrInvalidTelemetry) || sample != (TelemetrySample{}) {
				t.Fatalf("invalid snapshot accepted: %+v %v", sample, err)
			}
		})
	}
}

func TestPrometheusReaderTransportBoundary(t *testing.T) {
	domain := Domain{ID: "power-1", Kind: Power}
	for _, endpoint := range []string{
		"http://remote.example", "https://user:pass@example.com", "https://example.com?query=x",
		"https://example.com/path", "https://example.com#fragment", "file:///tmp/metrics",
	} {
		if _, err := NewPrometheusReader(endpoint, "source", domain); !errors.Is(err, ErrInvalidTelemetry) {
			t.Errorf("accepted invalid endpoint %s: %v", endpoint, err)
		}
	}
	var reached atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Store(true)
	}))
	defer target.Close()
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
	}{
		{"redirect", func(w http.ResponseWriter, req *http.Request) { http.Redirect(w, req, target.URL, http.StatusFound) }},
		{"failure", func(w http.ResponseWriter, req *http.Request) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}},
		{"oversize", func(w http.ResponseWriter, req *http.Request) {
			_, _ = w.Write([]byte(strings.Repeat("x", prometheusMaxBody+1)))
		}},
		{"malformed", func(w http.ResponseWriter, req *http.Request) { _, _ = w.Write([]byte("{")) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			reader, err := NewPrometheusReader(srv.URL, "source", domain)
			if err != nil {
				t.Fatal(err)
			}
			if s, err := reader.Read(context.Background()); !errors.Is(err, ErrInvalidTelemetry) || s != (TelemetrySample{}) {
				t.Fatalf("unexpected response: %+v %v", s, err)
			}
		})
	}
	if reached.Load() {
		t.Fatal("redirect followed")
	}
	reader, err := NewPrometheusReader(target.URL, "source", domain)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if s, err := reader.Read(ctx); !errors.Is(err, ErrInvalidTelemetry) || s != (TelemetrySample{}) || reached.Load() {
		t.Fatalf("canceled read: %+v %v", s, err)
	}
}
