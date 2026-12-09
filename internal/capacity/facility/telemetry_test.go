package facility

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"testing"
	"time"
)

func TestCanonicalTelemetry(t *testing.T) {
	now := time.Date(2026, 12, 5, 0, 0, 0, 123456000, time.UTC)
	zero := int64(0)
	base := TelemetrySample{SourceID: "meter-gateway", DomainID: "circuit-1", Kind: Power, Revision: 2, ObservedAt: now, ValidUntil: now.Add(time.Minute), Quality: TelemetryGood, OperationalWatts: 1000, UnmanagedWatts: &zero, ActualManagedWatts: &zero}
	encoded, err := CanonicalTelemetry(base)
	if err != nil {
		t.Fatal(err)
	}
	local := base
	local.ObservedAt = local.ObservedAt.In(time.FixedZone("UTC+8", 8*3600))
	local.ValidUntil = local.ValidUntil.In(time.FixedZone("UTC+8", 8*3600))
	other, err := CanonicalTelemetry(local)
	if err != nil || !bytes.Equal(encoded, other) {
		t.Fatalf("not canonical: %s %v", other, err)
	}
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	sig := ed25519.Sign(private, encoded)
	changed := base
	changed.Kind = Cooling
	other, err = CanonicalTelemetry(changed)
	if err != nil || ed25519.Verify(public, other, sig) {
		t.Fatal("signature not scoped to kind")
	}
	for name, mutate := range map[string]func(*TelemetrySample){
		"unknown":                 func(s *TelemetrySample) { s.UnmanagedWatts = nil },
		"unknown actual":          func(s *TelemetrySample) { s.ActualManagedWatts = nil },
		"negative":                func(s *TelemetrySample) { v := int64(-1); s.ActualManagedWatts = &v },
		"lifetime":                func(s *TelemetrySample) { s.ValidUntil = now.Add(3 * time.Minute) },
		"reverse time":            func(s *TelemetrySample) { s.ValidUntil = now },
		"precision":               func(s *TelemetrySample) { s.ObservedAt = now.Add(time.Nanosecond) },
		"invalid quality":         func(s *TelemetrySample) { s.Quality = "SIMULATED" },
		"unavailable with values": func(s *TelemetrySample) { s.Quality = TelemetryUnavailable },
		"invalid domain":          func(s *TelemetrySample) { s.DomainID = " " },
		"zero revision":           func(s *TelemetrySample) { s.Revision = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			s := base
			mutate(&s)
			if _, err := CanonicalTelemetry(s); !errors.Is(err, ErrInvalidTelemetry) {
				t.Fatalf("expected rejection: %v", err)
			}
		})
	}
	for _, field := range []string{"source", "domain"} {
		t.Run("invalid UTF-8 "+field, func(t *testing.T) {
			s := base
			invalid := string([]byte{0xff})
			if field == "source" {
				s.SourceID = invalid
			} else {
				s.DomainID = invalid
			}
			if encoded, err := CanonicalTelemetry(s); !errors.Is(err, ErrInvalidTelemetry) || encoded != nil {
				t.Fatalf("invalid identity must not produce canonical bytes: %v", err)
			}
		})
	}
	// Preserve valid Unicode identifiers exactly; no ASCII-only policy.
	unicodeSample := base
	unicodeSample.SourceID = "电表-1"
	unicodeSample.DomainID = "机柜-1"
	if encoded, err := CanonicalTelemetry(unicodeSample); err != nil || !bytes.Contains(encoded, []byte(unicodeSample.SourceID)) || !bytes.Contains(encoded, []byte(unicodeSample.DomainID)) {
		t.Fatalf("valid Unicode identity changed: %v", err)
	}
	unavailable := base
	unavailable.Quality = TelemetryUnavailable
	unavailable.OperationalWatts = 0
	unavailable.UnmanagedWatts = nil
	unavailable.ActualManagedWatts = nil
	if _, err := CanonicalTelemetry(unavailable); err != nil {
		t.Fatal(err)
	}
}
