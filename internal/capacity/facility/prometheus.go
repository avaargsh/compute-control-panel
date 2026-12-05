package facility

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	prometheusTimeout = 5 * time.Second
	prometheusMaxBody = 256 << 10
	prometheusField   = "ccp_adapter_field"
)

// These are normalized exporter gauges, not generic GPU or facility metrics.
// All five must describe one complete domain snapshot: electrical watts for
// POWER and thermal watts for COOLING. The source owns the durable revision
// and observation timestamp (not the scrape or query time). It must report
// an operational limit and complete unmanaged and managed load separately.
var prometheusMetrics = [...]string{
	"ccp_facility_operational_watts",
	"ccp_facility_unmanaged_watts",
	"ccp_facility_actual_managed_watts",
	"ccp_facility_observed_timestamp_seconds",
	"ccp_facility_snapshot_revision",
}

// PrometheusReader is an unmounted read-only candidate adapter. Endpoint and
// identity are operator inputs, never workload parameters. Normalization does
// not establish qualification, source enrollment, signature or admission.
type PrometheusReader struct {
	endpoint url.URL
	sourceID string
	domain   Domain
	client   *http.Client
}

// NewPrometheusReader accepts an HTTPS base URL (or numeric loopback HTTP for
// a disposable rehearsal). Redirects, URL credentials and arbitrary PromQL
// are not supported. Production transport and enrollment are not wired here.
func NewPrometheusReader(endpoint, sourceID string, domain Domain) (*PrometheusReader, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.Opaque != "" || (u.Path != "" && u.Path != "/") ||
		(u.Scheme != "https" && (u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback())) ||
		!telemetryLabel(sourceID) || !telemetryLabel(domain.ID) ||
		(domain.Kind != Power && domain.Kind != Cooling) {
		return nil, fmt.Errorf("%w: prometheus reader configuration", ErrInvalidTelemetry)
	}
	u.Path = "/api/v1/query"
	u.RawPath = ""
	client := &http.Client{
		Timeout: prometheusTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &PrometheusReader{endpoint: *u, sourceID: sourceID, domain: domain, client: client}, nil
}

func (r *PrometheusReader) query() string {
	scope := fmt.Sprintf("{source_id=%s,domain_id=%s,kind=%s,%s=\"\"}", strconv.Quote(r.sourceID), strconv.Quote(r.domain.ID), strconv.Quote(string(r.domain.Kind)), prometheusField)
	var branches []string
	for _, metric := range prometheusMetrics {
		selector := metric + scope
		// Query values AND their raw sample timestamps in one instant
		// evaluation. Unlike a range selector, instant selectors respect
		// Prometheus stale markers; timestamp() exposes the sample time.
		// Unique synthetic labels prevent the OR from collapsing series.
		branches = append(branches,
			fmt.Sprintf("label_replace(%s,%q,%q,\"source_id\",\".+\")", selector, prometheusField, metric),
			fmt.Sprintf("label_replace(timestamp(%s),%q,%q,\"source_id\",\".+\")", selector, prometheusField, metric+":timestamp"))
	}
	return strings.Join(branches, " or ")
}

type prometheusSeries struct {
	Metric    map[string]string `json:"metric"`
	Value     []json.RawMessage `json:"value"`
	Histogram json.RawMessage   `json:"histogram,omitempty"`
}

type prometheusResponse struct {
	Status   string   `json:"status"`
	Warnings []string `json:"warnings"`
	Infos    []string `json:"infos"`
	Data     struct {
		ResultType string             `json:"resultType"`
		Result     []prometheusSeries `json:"result"`
	} `json:"data"`
}

// Decimal parsing is deliberately exact: no NaN, infinity, fractional watts,
// float rounding or unbounded exponent allocations. Prometheus gauges are
// IEEE754; restrict integer measurements and revision to exact-safe values.
var prometheusDecimal = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?([eE][+-]?[0-9]{1,2})?$`)

func exactPrometheusNumber(s string, scale, limit int64) (int64, bool) {
	if len(s) > 40 || !prometheusDecimal.MatchString(s) {
		return 0, false
	}
	n, ok := new(big.Rat).SetString(s)
	if !ok {
		return 0, false
	}
	n.Mul(n, big.NewRat(scale, 1))
	if !n.IsInt() || !n.Num().IsInt64() || n.Num().Int64() > limit {
		return 0, false
	}
	return n.Num().Int64(), true
}

const (
	maxExactGauge = int64(1<<53 - 1)
	maxTimestamp  = int64(1<<63 - 1)
)

func prometheusTimestamp(s string) (time.Time, bool) {
	us, ok := exactPrometheusNumber(s, 1_000_000, maxTimestamp)
	return time.UnixMicro(us).UTC(), ok && us > 0
}

// Read returns a complete, unsigned observation or an error, never guessed
// zero or GOOD on an outage. An existing signed sample can remain valid only
// until its original expiry; this reader does not renew that expiry.
func (r *PrometheusReader) Read(ctx context.Context) (TelemetrySample, error) {
	fail := func(reason string) (TelemetrySample, error) {
		return TelemetrySample{}, fmt.Errorf("%w: prometheus %s", ErrInvalidTelemetry, reason)
	}
	eval := time.Now().UTC().Truncate(time.Millisecond)
	u := r.endpoint
	params := url.Values{
		"query":          {r.query()},
		"time":           {eval.Format(time.RFC3339Nano)},
		"lookback_delta": {"2m"},
		"timeout":        {"5s"},
	}
	u.RawQuery = params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return fail("request")
	}
	resp, err := r.client.Do(req)
	if err != nil {
		// Do not expose endpoint credentials or upstream URLs in errors.
		return fail("request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fail("HTTP status")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, prometheusMaxBody+1))
	if err != nil || len(body) > prometheusMaxBody {
		return fail("response size/read")
	}
	var result prometheusResponse
	if json.Unmarshal(body, &result) != nil || result.Status != "success" ||
		len(result.Warnings) != 0 || len(result.Infos) != 0 ||
		result.Data.ResultType != "vector" || len(result.Data.Result) != 2*len(prometheusMetrics) {
		return fail("incomplete or annotated vector")
	}

	values := make(map[string]string, 2*len(prometheusMetrics))
	var identity []string
	for _, series := range result.Data.Result {
		field := series.Metric[prometheusField]
		metric := strings.TrimSuffix(field, ":timestamp")
		if !slices.Contains(prometheusMetrics[:], metric) ||
			series.Metric["source_id"] != r.sourceID || series.Metric["domain_id"] != r.domain.ID ||
			series.Metric["kind"] != string(r.domain.Kind) ||
			!telemetryLabel(series.Metric["job"]) || !telemetryLabel(series.Metric["instance"]) ||
			(series.Metric["__name__"] != "" && series.Metric["__name__"] != metric) ||
			len(series.Value) != 2 || len(series.Histogram) != 0 {
			return fail("wrong series identity or type")
		}
		if field == metric && series.Metric["__name__"] != metric {
			return fail("missing metric name")
		}
		if _, exists := values[field]; exists {
			return fail("duplicate series")
		}
		// All five gauges and their timestamp counterparts must originate
		// from the same scrape target/label set, not independently merged
		// instances or partially populated exporter replicas.
		labels := make([]string, 0, len(series.Metric))
		for k, v := range series.Metric {
			if k != "__name__" && k != prometheusField {
				labels = append(labels, strconv.Quote(k)+":"+strconv.Quote(v))
			}
		}
		slices.Sort(labels)
		if identity == nil {
			identity = labels
		} else if !slices.Equal(identity, labels) {
			return fail("mixed scrape targets")
		}
		at, ok := prometheusTimestamp(string(series.Value[0]))
		var value string
		if !ok || !at.Equal(eval) || json.Unmarshal(series.Value[1], &value) != nil {
			return fail("invalid evaluation or value")
		}
		values[field] = value
	}

	var scrape time.Time
	for _, metric := range prometheusMetrics {
		at, ok := prometheusTimestamp(values[metric+":timestamp"])
		if !ok || at.After(eval) || (!scrape.IsZero() && !at.Equal(scrape)) {
			return fail("mixed or future scrape timestamps")
		}
		scrape = at
	}
	operational, ok1 := exactPrometheusNumber(values[prometheusMetrics[0]], 1, maxExactGauge)
	unmanaged, ok2 := exactPrometheusNumber(values[prometheusMetrics[1]], 1, maxExactGauge)
	managed, ok3 := exactPrometheusNumber(values[prometheusMetrics[2]], 1, maxExactGauge)
	observed, ok4 := prometheusTimestamp(values[prometheusMetrics[3]])
	revision, ok5 := exactPrometheusNumber(values[prometheusMetrics[4]], 1, maxExactGauge)
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || observed.After(scrape) ||
		!time.Now().Before(observed.Add(MaxTelemetryLifetime)) {
		return fail("invalid or stale source observation")
	}
	sample := TelemetrySample{
		SourceID: r.sourceID, DomainID: r.domain.ID, Kind: r.domain.Kind,
		Revision: revision, ObservedAt: observed, ValidUntil: observed.Add(MaxTelemetryLifetime),
		Quality: TelemetryGood, OperationalWatts: operational,
		UnmanagedWatts: &unmanaged, ActualManagedWatts: &managed,
	}
	if _, err := CanonicalTelemetry(sample); err != nil {
		return fail("invalid canonical observation")
	}
	return sample, nil
}
