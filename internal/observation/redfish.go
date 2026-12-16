package observation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

const maxRedfishBody = 64 << 10
const redfishTimeout = 5 * time.Second

var redfishID = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,127}$`)
var environmentSchema = regexp.MustCompile(`^#EnvironmentMetrics\.v[0-9]+_[0-9]+_[0-9]+\.EnvironmentMetrics$`)

// RedfishConfig is trusted operator configuration, not a tenant request.
// Provision a read-only BMC identity and an explicit trust store. SourceID is
// a configured BMC route identifier, not a verified physical host identity.
type RedfishConfig struct {
	Endpoint, ChassisID, SourceID string
	Roots                         *x509.CertPool
	Username, Password            string
	TTL                           time.Duration
}

// RedfishReading is a BMC-reported sensor excerpt. Value has the unit named
// by its owning field; DataSourceURI is optional provenance, never followed.
type RedfishReading struct {
	Value         float64 `json:"value"`
	DataSourceURI string  `json:"data_source_uri,omitempty"`
}

// RedfishSnapshot is read-only, unauthenticated as physical inventory, and
// contains no sample timestamp: collection time is NOT sensor measurement time.
// Nil readings represent absent/unsupported values, not zero. This evidence is
// not sufficient for energy integration, admission, or workload attribution.
type RedfishSnapshot struct {
	SourceID           string          `json:"source_id"`
	ChassisID          string          `json:"chassis_id"`
	ResourceURI        string          `json:"resource_uri"`
	Schema             string          `json:"schema"`
	BodySHA256         string          `json:"body_sha256"`
	StartedAt          time.Time       `json:"started_at"`
	FinishedAt         time.Time       `json:"finished_at"`
	ExpiresAt          time.Time       `json:"expires_at"`
	PowerWatts         *RedfishReading `json:"power_watts,omitempty"`
	TemperatureCelsius *RedfishReading `json:"temperature_celsius,omitempty"`
}

// CollectionFreshAt checks only the bounded poll window, not sensor freshness.
func (s RedfishSnapshot) CollectionFreshAt(now time.Time) bool {
	return !s.StartedAt.IsZero() && !s.FinishedAt.Before(s.StartedAt) &&
		!now.Before(s.FinishedAt) && now.Before(s.ExpiresAt)
}

type redfishHTTP struct {
	endpoint, sourceID, username, password string
	ttl                                    time.Duration
	client                                 *http.Client
}

type RedfishReader struct {
	redfishHTTP
	resourceURI, chassisID string
}

func newRedfishHTTP(endpoint, sourceID string, roots *x509.CertPool, username, password string, ttl time.Duration) (redfishHTTP, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" ||
		(u.Path != "" && u.Path != "/") || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		!redfishID.MatchString(sourceID) || roots == nil || ttl <= 0 || username == "" || password == "" || strings.ContainsAny(username, ":\r\n\x00") || strings.ContainsAny(password, "\r\n\x00") {
		return redfishHTTP{}, errors.New("invalid Redfish reader configuration")
	}
	return redfishHTTP{endpoint: "https://" + u.Host, sourceID: sourceID, username: username, password: password, ttl: ttl,
		client: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots.Clone()}, DisableKeepAlives: true, MaxResponseHeaderBytes: maxRedfishBody}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// NewRedfishReader fixes the HTTPS origin and chassis path at construction.
// This experimental reader is not mounted on any HTTP API or Console.
func NewRedfishReader(c RedfishConfig) (*RedfishReader, error) {
	if !redfishID.MatchString(c.ChassisID) {
		return nil, errors.New("invalid Redfish reader configuration")
	}
	h, err := newRedfishHTTP(c.Endpoint, c.SourceID, c.Roots, c.Username, c.Password, c.TTL)
	if err != nil {
		return nil, err
	}
	return &RedfishReader{redfishHTTP: h, resourceURI: "/redfish/v1/Chassis/" + c.ChassisID + "/EnvironmentMetrics", chassisID: c.ChassisID}, nil
}

// get is only used with validated, fixed same-origin resource paths; callers
// bound the entire observation context, including multi-resource discovery.
func (r *redfishHTTP) get(ctx context.Context, resource string) ([]byte, error) {
	if !validRedfishLocalURI(resource) {
		return nil, ErrSourceInvalid
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.endpoint+resource, nil)
	if err != nil {
		return nil, ErrSourceInvalid
	}
	req.SetBasicAuth(r.username, r.password)
	req.Header.Set("Accept", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, ErrSourceUnavailable
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return nil, ErrSourceAuthentication
	case http.StatusForbidden:
		return nil, ErrSourcePermission
	default:
		return nil, ErrSourceUnavailable
	}
	ct, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || ct != "application/json" {
		return nil, ErrSourceInvalid
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRedfishBody+1))
	if err != nil {
		return nil, ErrSourceUnavailable
	}
	if len(body) > maxRedfishBody {
		return nil, ErrSourceInvalid
	}
	return body, nil
}

func validRedfishLocalURI(uri string) bool {
	u, err := url.Parse(uri)
	return err == nil && !u.IsAbs() && u.Host == "" && u.RawPath == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && strings.HasPrefix(u.Path, "/redfish/v1/") && path.Clean(u.Path) == u.Path && uri == u.Path
}

// Collect performs exactly one bounded, TLS-verified GET of EnvironmentMetrics.
// There is no discovery, redirect, legacy fallback, proxy or write path.
// All errors are coarse source categories, never BMC bodies or credentials.
func (r *RedfishReader) Collect(ctx context.Context) (RedfishSnapshot, error) {
	var zero RedfishSnapshot
	if r == nil || r.client == nil || ctx == nil {
		return zero, ErrSourceInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, min(redfishTimeout, r.ttl))
	defer cancel()
	started := time.Now().UTC()
	body, err := r.get(ctx, r.resourceURI)
	if err != nil {
		return zero, err
	}
	fields, err := redfishObject(body)
	if err != nil {
		return zero, ErrSourceInvalid
	}
	var id, schema string
	if json.Unmarshal(fields["@odata.id"], &id) != nil || id != r.resourceURI ||
		json.Unmarshal(fields["@odata.type"], &schema) != nil || !environmentSchema.MatchString(schema) {
		return zero, ErrSourceInvalid
	}
	power, err := readRedfishExcerpt(fields["PowerWatts"], 0)
	if err != nil {
		return zero, ErrSourceInvalid
	}
	temperature, err := readRedfishExcerpt(fields["TemperatureCelsius"], -273.15)
	if err != nil {
		return zero, ErrSourceInvalid
	}
	finished := time.Now().UTC()
	expires := started.Add(r.ttl)
	if ctx.Err() != nil {
		return zero, ErrSourceUnavailable
	}
	if finished.Before(started) || !finished.Before(expires) {
		return zero, ErrSourceInvalid
	}
	digest := sha256.Sum256(body)
	return RedfishSnapshot{SourceID: r.sourceID, ChassisID: r.chassisID, ResourceURI: id, Schema: schema,
		BodySHA256: hex.EncodeToString(digest[:]), StartedAt: started, FinishedAt: finished, ExpiresAt: expires,
		PowerWatts: power, TemperatureCelsius: temperature}, nil
}

// Decode objects with exact keys and reject duplicate members rather than
// silently letting a later reading override its predecessor. Unknown fields
// are ignored for schema evolution, including OEM extensions.
func redfishObject(raw []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return nil, ErrSourceInvalid
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, ErrSourceInvalid
		}
		if _, exists := fields[key]; exists {
			return nil, ErrSourceInvalid
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, ErrSourceInvalid
		}
		fields[key] = value
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') {
		return nil, ErrSourceInvalid
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, ErrSourceInvalid
	}
	return fields, nil
}

func readRedfishExcerpt(raw json.RawMessage, minimum float64) (*RedfishReading, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	fields, err := redfishObject(raw)
	if err != nil {
		return nil, err
	}
	var uri string
	if v := fields["DataSourceUri"]; len(v) != 0 {
		if json.Unmarshal(v, &uri) != nil {
			return nil, ErrSourceInvalid
		}
		if uri != "" {
			if !validRedfishLocalURI(uri) {
				return nil, ErrSourceInvalid
			}
		}
	}
	v := fields["Reading"]
	if len(v) == 0 || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		return nil, nil
	}
	var value float64
	if json.Unmarshal(v, &value) != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < minimum {
		return nil, ErrSourceInvalid
	}
	return &RedfishReading{Value: value, DataSourceURI: uri}, nil
}
