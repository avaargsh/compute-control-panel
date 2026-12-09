package economics

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestEvidenceCanonicalTimestampBounds(t *testing.T) {
	at := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	late := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	early := time.Date(-1, 12, 31, 23, 0, 0, 0, time.UTC)
	last := late.Add(-time.Nanosecond)
	base := EvidenceRecord{
		ObservationID: "obs", TenantID: "tenant", ProjectID: "project", WorkloadID: "workload",
		AllocationID: "allocation", AllocationGeneration: 1, ProviderID: "provider",
		Source: "dra", AdapterVersion: "v1", NativeUID: "claim", NativeResourceVersion: "1",
		ObservedAt: at, RecordedAt: at.Add(time.Second),
		ResponseDigest: "sha256:" + strings.Repeat("a", 64), EvidenceRef: "evidence://obs",
	}
	for _, tc := range []struct {
		name  string
		edit  func(*EvidenceRecord)
		valid bool
	}{
		{"ordinary record", func(r *EvidenceRecord) {}, true},
		{"last legal instant", func(r *EvidenceRecord) { r.RecordedAt = last }, true},
		{"observed UTC underflow", func(r *EvidenceRecord) { r.ObservedAt = early }, false},
		{"recorded UTC overflow", func(r *EvidenceRecord) { r.RecordedAt = late }, false},
		{"source UTC underflow", func(r *EvidenceRecord) { r.SourceTimestamp = &early }, false},
		{"source UTC overflow", func(r *EvidenceRecord) { r.SourceTimestamp = &late }, false},
		{"source absent", func(r *EvidenceRecord) { r.SourceTimestamp = nil }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := base
			tc.edit(&r)
			err := validateEvidenceRecord(r)
			if (tc.valid && err != nil) || (!tc.valid && !errors.Is(err, ErrInvalidEvidence)) {
				t.Fatalf("record validation = %v, want valid=%v", err, tc.valid)
			}
		})
	}
	for _, tc := range []struct {
		name  string
		asOf  time.Time
		valid bool
	}{
		{"policy normal", at, true},
		{"policy UTC underflow", early, false},
		{"policy UTC overflow", late, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateEvidencePolicy(EvidencePolicy{Version: "v1", AsOf: tc.asOf})
			if (tc.valid && err != nil) || (!tc.valid && !errors.Is(err, ErrInvalidEvidencePolicy)) {
				t.Fatalf("policy validation = %v, want valid=%v", err, tc.valid)
			}
		})
	}
}
