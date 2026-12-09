package economics

import (
	"errors"
	"testing"
	"time"
)

func TestEconomicsCanonicalTimestampBounds(t *testing.T) {
	tooLate := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	tooEarly := time.Date(-1, 12, 31, 23, 0, 0, 0, time.UTC)
	west := time.FixedZone("west", -3600)
	east := time.FixedZone("east", 3600)
	lateOffset := time.Date(9999, 12, 31, 23, 0, 0, 0, west)
	validOffset := time.Date(10000, 1, 1, 0, 0, 0, 0, east)
	for _, tc := range []struct {
		name string
		at   time.Time
		ok   bool
	}{
		{"late UTC", tooLate, false},
		{"early UTC", tooEarly, false},
		{"offset crosses upper bound", lateOffset, false},
		{"offset normalizes within bound", validOffset, true},
		{"last UTC instant", tooLate.Add(-time.Nanosecond), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, rates := goldenInputs(t)
			u.Start = tc.at
			u.End = tc.at.Add(time.Nanosecond)
			if tc.name == "last UTC instant" {
				u.Start = tc.at.Add(-time.Nanosecond)
				u.End = tc.at
			}
			if err := validateUsage(u); (tc.ok && err != nil) || (!tc.ok && !errors.Is(err, ErrInvalidUsage)) {
				t.Errorf("usage validation: %v; want valid=%v", err, tc.ok)
			}
			r := rates[0]
			r.EffectiveFrom = tc.at
			r.EffectiveTo = nil
			if err := validateRate(r); (tc.ok && err != nil) || (!tc.ok && !errors.Is(err, ErrInvalidRate)) {
				t.Errorf("rate validation: %v; want valid=%v", err, tc.ok)
			}
		})
	}
	for _, tc := range []struct {
		name string
		edit func(*UsageInterval, *ProviderRateCard)
		want error
	}{
		{"usage end outside range", func(u *UsageInterval, _ *ProviderRateCard) { u.End = tooLate }, ErrInvalidUsage},
		{"rate end outside range", func(_ *UsageInterval, r *ProviderRateCard) { r.EffectiveTo = &tooLate }, ErrInvalidRate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, rates := goldenInputs(t)
			r := rates[0]
			tc.edit(&u, &r)
			var err error
			if tc.want == ErrInvalidUsage {
				err = validateUsage(u)
			} else {
				err = validateRate(r)
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}
