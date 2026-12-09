package facility

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Telemetry is a normalized, domain-scoped observation, not a qualification
// or placement grant. Only explicitly measured/budgeted load may be GOOD;
// unknown readings are represented by UNAVAILABLE with no load values.
type TelemetryQuality string

const (
	TelemetryGood        TelemetryQuality = "GOOD"
	TelemetryUnavailable TelemetryQuality = "UNAVAILABLE"
	MaxTelemetryLifetime                  = 2 * time.Minute
)

var ErrInvalidTelemetry = errors.New("invalid facility telemetry sample")

type TelemetrySample struct {
	SourceID           string           `json:"source_id"`
	DomainID           string           `json:"domain_id"`
	Kind               ConstraintKind   `json:"kind"`
	Revision           int64            `json:"revision"`
	ObservedAt         time.Time        `json:"observed_at"`
	ValidUntil         time.Time        `json:"valid_until"`
	Quality            TelemetryQuality `json:"quality"`
	OperationalWatts   int64            `json:"operational_watts"`
	UnmanagedWatts     *int64           `json:"unmanaged_watts"`
	ActualManagedWatts *int64           `json:"actual_managed_watts"`
}

func telemetryLabel(s string) bool {
	return len(s) > 0 && len(s) <= 256 && utf8.ValidString(s) && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) == -1
}

// CanonicalTelemetry defines the exact signed bytes for this version. UTC and
// microsecond precision agree with durable PostgreSQL timestamps. A signature
// over a different protocol or sample cannot authorize this sample.
func CanonicalTelemetry(s TelemetrySample) ([]byte, error) {
	if !telemetryLabel(s.SourceID) || !telemetryLabel(s.DomainID) ||
		(s.Kind != Power && s.Kind != Cooling) || s.Revision <= 0 ||
		s.ObservedAt.IsZero() || s.ValidUntil.IsZero() ||
		s.ObservedAt.Nanosecond()%1000 != 0 || s.ValidUntil.Nanosecond()%1000 != 0 ||
		!s.ObservedAt.Before(s.ValidUntil) || s.ValidUntil.Sub(s.ObservedAt) > MaxTelemetryLifetime ||
		s.OperationalWatts < 0 {
		return nil, ErrInvalidTelemetry
	}
	switch s.Quality {
	case TelemetryGood:
		if s.UnmanagedWatts == nil || s.ActualManagedWatts == nil || *s.UnmanagedWatts < 0 || *s.ActualManagedWatts < 0 {
			return nil, ErrInvalidTelemetry
		}
	case TelemetryUnavailable:
		if s.OperationalWatts != 0 || s.UnmanagedWatts != nil || s.ActualManagedWatts != nil {
			return nil, ErrInvalidTelemetry
		}
	default:
		return nil, ErrInvalidTelemetry
	}
	s.ObservedAt = s.ObservedAt.UTC()
	s.ValidUntil = s.ValidUntil.UTC()
	return json.Marshal(struct {
		Schema string          `json:"schema"`
		Sample TelemetrySample `json:"sample"`
	}{"ccp.facility.telemetry.v1", s})
}
