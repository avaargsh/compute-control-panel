package observation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
)

const maxCDUConnectors = 16 // per side; no partial pagination or unbounded discovery
const maxCDULeakDetectors = 64

// CDURedfishConfig pins one provisioned CDU at a trusted Redfish origin.
// It does not enroll equipment or establish CoolingDomain membership.
type CDURedfishConfig struct {
	Endpoint, CDUID, SourceID string
	Roots                     *x509.CertPool
	Username, Password        string
	TTL                       time.Duration
}
type CDURedfishReader struct {
	redfishHTTP
	cduID, resource string
}

func NewCDURedfishReader(c CDURedfishConfig) (*CDURedfishReader, error) {
	if !redfishID.MatchString(c.CDUID) {
		return nil, ErrSourceInvalid
	}
	h, err := newRedfishHTTP(c.Endpoint, c.SourceID, c.Roots, c.Username, c.Password, c.TTL)
	if err != nil {
		return nil, err
	}
	return &CDURedfishReader{redfishHTTP: h, cduID: c.CDUID, resource: "/redfish/v1/ThermalEquipment/CDUs/" + c.CDUID}, nil
}

// CDUResourceEvidence preserves each resource's collection interval and body
// digest. These are source observations, not sensor timestamps or signatures.
type CDUResourceEvidence struct {
	URI        string    `json:"resource_uri"`
	Schema     string    `json:"schema"`
	BodySHA256 string    `json:"body_sha256"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
}
type CDUConnector struct {
	ID                       string          `json:"id"`
	ResourceURI              string          `json:"resource_uri"`
	ConnectorType            string          `json:"connector_type,omitempty"`
	FlowLitersPerMinute      *RedfishReading `json:"flow_liters_per_minute,omitempty"`
	SupplyTemperatureCelsius *RedfishReading `json:"supply_temperature_celsius,omitempty"`
	ReturnTemperatureCelsius *RedfishReading `json:"return_temperature_celsius,omitempty"`
	DeltaTemperatureCelsius  *RedfishReading `json:"delta_temperature_celsius,omitempty"`
	SupplyPressureKPa        *RedfishReading `json:"supply_pressure_kpa,omitempty"`
	ReturnPressureKPa        *RedfishReading `json:"return_pressure_kpa,omitempty"`
	DeltaPressureKPa         *RedfishReading `json:"delta_pressure_kpa,omitempty"`
	HeatRemovedKW            *RedfishReading `json:"heat_removed_kw,omitempty"`
}
type CDUConnectorGroup struct {
	ResourceURI string         `json:"resource_uri"`
	Connectors  []CDUConnector `json:"connectors"`
}
type CDULeakDetector struct {
	GroupName     string `json:"group_name,omitempty"`
	DeviceName    string `json:"device_name,omitempty"`
	State         string `json:"detector_state,omitempty"`
	DataSourceURI string `json:"data_source_uri,omitempty"`
}
type CDULeakObservation struct {
	ResourceURI string            `json:"resource_uri"`
	Detectors   []CDULeakDetector `json:"detectors"`
}

// CDUSnapshot preserves FWS/primary and TCS/secondary independently. A nil
// group/reading is unknown, not zero or a healthy state. No sum of side heat,
// capacity, leak-free assertion, or admission permission is produced.
type CDUSnapshot struct {
	SourceID      string                `json:"source_id"`
	CDUID         string                `json:"cdu_id"`
	State         string                `json:"state,omitempty"`
	Health        string                `json:"health,omitempty"`
	HealthRollup  string                `json:"health_rollup,omitempty"`
	Primary       *CDUConnectorGroup    `json:"primary,omitempty"`
	Secondary     *CDUConnectorGroup    `json:"secondary,omitempty"`
	PowerWatts    *RedfishReading       `json:"power_watts,omitempty"`
	LeakDetection *CDULeakObservation   `json:"leak_detection,omitempty"`
	Resources     []CDUResourceEvidence `json:"resources"`
	StartedAt     time.Time             `json:"started_at"`
	FinishedAt    time.Time             `json:"finished_at"`
	ExpiresAt     time.Time             `json:"expires_at"`
}

func (s CDUSnapshot) CollectionFreshAt(now time.Time) bool {
	return s.SourceID != "" && s.CDUID != "" && len(s.Resources) > 0 && !s.StartedAt.IsZero() && !s.FinishedAt.Before(s.StartedAt) && !now.Before(s.FinishedAt) && now.Before(s.ExpiresAt)
}

var cduSchema = regexp.MustCompile(`^#CoolingUnit\.v[0-9]+_[0-9]+_[0-9]+\.CoolingUnit$`)
var connectorSchema = regexp.MustCompile(`^#CoolantConnector\.v[0-9]+_[0-9]+_[0-9]+\.CoolantConnector$`)
var connectorCollectionSchema = regexp.MustCompile(`^#CoolantConnectorCollection\.CoolantConnectorCollection$`)
var leakSchema = regexp.MustCompile(`^#LeakDetection\.v[0-9]+_[0-9]+_[0-9]+\.LeakDetection$`)

// Collect follows only the known child links of one CoolingUnit. Collection
// and member paths must stay beneath this exact CDU; no arbitrary dereference,
// redirects, control targets, OEM fallback or writes. All advertised child
// reads in this slice must succeed or no correlated snapshot is returned.
func (r *CDURedfishReader) Collect(ctx context.Context) (CDUSnapshot, error) {
	var zero CDUSnapshot
	if r == nil || r.client == nil || ctx == nil {
		return zero, ErrSourceInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, min(10*time.Second, r.ttl))
	defer cancel()
	s := CDUSnapshot{SourceID: r.sourceID, CDUID: r.cduID, StartedAt: time.Now().UTC()}
	s.ExpiresAt = s.StartedAt.Add(r.ttl)
	root, err := r.read(ctx, &s, r.resource, cduSchema)
	if err != nil {
		return zero, err
	}
	id, err := cduString(root["Id"])
	if err != nil || id != r.cduID {
		return zero, ErrSourceInvalid
	}
	kind, err := cduString(root["EquipmentType"])
	if err != nil || kind != "CDU" {
		return zero, ErrSourceInvalid
	}
	if raw := root["Status"]; !absentCDU(raw) {
		f, err := redfishObject(raw)
		if err != nil {
			return zero, err
		}
		for _, x := range []struct {
			k string
			p *string
		}{{"State", &s.State}, {"Health", &s.Health}, {"HealthRollup", &s.HealthRollup}} {
			*x.p, err = cduString(f[x.k])
			if err != nil {
				return zero, err
			}
		}
	}
	for _, x := range []struct {
		k string
		p **CDUConnectorGroup
	}{{"PrimaryCoolantConnectors", &s.Primary}, {"SecondaryCoolantConnectors", &s.Secondary}} {
		link, err := cduChild(root[x.k], r.resource+"/"+x.k)
		if err != nil {
			return zero, err
		}
		if link != "" {
			*x.p, err = r.connectors(ctx, &s, link)
			if err != nil {
				return zero, err
			}
		}
	}
	link, err := cduChild(root["EnvironmentMetrics"], r.resource+"/EnvironmentMetrics")
	if err != nil {
		return zero, err
	}
	if link != "" {
		f, err := r.read(ctx, &s, link, environmentSchema)
		if err != nil {
			return zero, err
		}
		s.PowerWatts, err = readRedfishExcerpt(f["PowerWatts"], 0)
		if err != nil {
			return zero, err
		}
	}
	link, err = cduChild(root["LeakDetection"], r.resource+"/LeakDetection")
	if err != nil {
		return zero, err
	}
	if link != "" {
		s.LeakDetection, err = r.leaks(ctx, &s, link)
		if err != nil {
			return zero, err
		}
	}
	s.FinishedAt = time.Now().UTC()
	if ctx.Err() != nil {
		return zero, ErrSourceUnavailable
	}
	if !s.CollectionFreshAt(s.FinishedAt) || s.FinishedAt.Before(s.Resources[len(s.Resources)-1].FinishedAt) {
		return zero, ErrSourceInvalid
	}
	return s, nil
}
func (r *CDURedfishReader) read(ctx context.Context, s *CDUSnapshot, uri string, schema *regexp.Regexp) (map[string]json.RawMessage, error) {
	at := time.Now().UTC()
	body, err := r.get(ctx, uri)
	if err != nil {
		return nil, err
	}
	finished := time.Now().UTC()
	if finished.Before(at) || at.Before(s.StartedAt) || !finished.Before(s.ExpiresAt) ||
		(len(s.Resources) > 0 && at.Before(s.Resources[len(s.Resources)-1].FinishedAt)) {
		return nil, ErrSourceInvalid
	}
	f, err := redfishObject(body)
	if err != nil {
		return nil, err
	}
	id, err := cduString(f["@odata.id"])
	if err != nil || id != uri {
		return nil, ErrSourceInvalid
	}
	typ, err := cduString(f["@odata.type"])
	if err != nil || !schema.MatchString(typ) {
		return nil, ErrSourceInvalid
	}
	hash := sha256.Sum256(body)
	s.Resources = append(s.Resources, CDUResourceEvidence{URI: uri, Schema: typ, BodySHA256: hex.EncodeToString(hash[:]), StartedAt: at, FinishedAt: finished})
	return f, nil
}
func absentCDU(raw json.RawMessage) bool {
	return len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}
func cduString(raw json.RawMessage) (string, error) {
	if absentCDU(raw) {
		return "", nil
	}
	var s string
	if json.Unmarshal(raw, &s) != nil || len(s) > 1024 || strings.ContainsAny(s, "\r\n\x00") {
		return "", ErrSourceInvalid
	}
	return s, nil
}
func cduChild(raw json.RawMessage, exact string) (string, error) {
	if absentCDU(raw) {
		return "", nil
	}
	f, err := redfishObject(raw)
	if err != nil {
		return "", err
	}
	id, err := cduString(f["@odata.id"])
	if err != nil || id != exact {
		return "", ErrSourceInvalid
	}
	return id, nil
}
func cduArray(raw json.RawMessage, limit int) ([]json.RawMessage, error) {
	var a []json.RawMessage
	if absentCDU(raw) || json.Unmarshal(raw, &a) != nil || a == nil || len(a) > limit {
		return nil, ErrSourceInvalid
	}
	return a, nil
}
func (r *CDURedfishReader) connectors(ctx context.Context, s *CDUSnapshot, uri string) (*CDUConnectorGroup, error) {
	f, err := r.read(ctx, s, uri, connectorCollectionSchema)
	if err != nil {
		return nil, err
	}
	if !absentCDU(f["Members@odata.nextLink"]) {
		return nil, ErrSourceInvalid
	}
	members, err := cduArray(f["Members"], maxCDUConnectors)
	if err != nil {
		return nil, err
	}
	var count *int
	if json.Unmarshal(f["Members@odata.count"], &count) != nil || count == nil || *count != len(members) {
		return nil, ErrSourceInvalid
	}
	paths := make([]string, 0, len(members))
	seen := map[string]bool{}
	for _, raw := range members {
		m, err := redfishObject(raw)
		if err != nil {
			return nil, err
		}
		p, err := cduString(m["@odata.id"])
		if err != nil || !strings.HasPrefix(p, uri+"/") || !redfishID.MatchString(strings.TrimPrefix(p, uri+"/")) || seen[p] {
			return nil, ErrSourceInvalid
		}
		seen[p] = true
		paths = append(paths, p)
	}
	slices.Sort(paths)
	group := &CDUConnectorGroup{ResourceURI: uri, Connectors: make([]CDUConnector, 0, len(paths))}
	for _, p := range paths {
		f, err := r.read(ctx, s, p, connectorSchema)
		if err != nil {
			return nil, err
		}
		id, err := cduString(f["Id"])
		if err != nil || id != strings.TrimPrefix(p, uri+"/") {
			return nil, ErrSourceInvalid
		}
		c := CDUConnector{ID: id, ResourceURI: p}
		c.ConnectorType, err = cduString(f["CoolantConnectorType"])
		if err != nil {
			return nil, err
		}
		for _, x := range []struct {
			k   string
			p   **RedfishReading
			min float64
		}{{"FlowLitersPerMinute", &c.FlowLitersPerMinute, math.Inf(-1)}, {"SupplyTemperatureCelsius", &c.SupplyTemperatureCelsius, -273.15}, {"ReturnTemperatureCelsius", &c.ReturnTemperatureCelsius, -273.15}, {"DeltaTemperatureCelsius", &c.DeltaTemperatureCelsius, math.Inf(-1)}, {"SupplyPressurekPa", &c.SupplyPressureKPa, math.Inf(-1)}, {"ReturnPressurekPa", &c.ReturnPressureKPa, math.Inf(-1)}, {"DeltaPressurekPa", &c.DeltaPressureKPa, math.Inf(-1)}, {"HeatRemovedkW", &c.HeatRemovedKW, math.Inf(-1)}} {
			*x.p, err = readRedfishExcerpt(f[x.k], x.min)
			if err != nil {
				return nil, err
			}
		}
		group.Connectors = append(group.Connectors, c)
	}
	return group, nil
}
func (r *CDURedfishReader) leaks(ctx context.Context, s *CDUSnapshot, uri string) (*CDULeakObservation, error) {
	f, err := r.read(ctx, s, uri, leakSchema)
	if err != nil {
		return nil, err
	}
	out := &CDULeakObservation{ResourceURI: uri}
	if absentCDU(f["LeakDetectorGroups"]) {
		return out, nil
	}
	groups, err := cduArray(f["LeakDetectorGroups"], maxCDULeakDetectors)
	if err != nil {
		return nil, err
	}
	out.Detectors = make([]CDULeakDetector, 0)
	for _, raw := range groups {
		g, err := redfishObject(raw)
		if err != nil {
			return nil, err
		}
		name, err := cduString(g["GroupName"])
		if err != nil {
			return nil, err
		}
		if absentCDU(g["Detectors"]) {
			continue
		}
		ds, err := cduArray(g["Detectors"], maxCDULeakDetectors-len(out.Detectors))
		if err != nil {
			return nil, err
		}
		for _, raw := range ds {
			d, err := redfishObject(raw)
			if err != nil {
				return nil, err
			}
			v := CDULeakDetector{GroupName: name}
			for _, x := range []struct {
				k string
				p *string
			}{{"DeviceName", &v.DeviceName}, {"DetectorState", &v.State}, {"DataSourceUri", &v.DataSourceURI}} {
				*x.p, err = cduString(d[x.k])
				if err != nil {
					return nil, err
				}
			}
			if v.DataSourceURI != "" && !validRedfishLocalURI(v.DataSourceURI) {
				return nil, ErrSourceInvalid
			}
			out.Detectors = append(out.Detectors, v)
		}
	}
	return out, nil
}
