package capacity

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestMemorySampleCoverageReportsActualGaps(t *testing.T) {
	config, req, obs, now, source := sourceFixture(t)
	start := obs.ObservedAt.Add(-2 * time.Second)
	rows := strings.Split(strings.TrimSuffix(string(source), "\n"), "\n")
	// Rank 1 has a 750ms leading gap, 250ms trailing gap, and a 750ms
	// internal gap; rank 0 has only two samples, separated by 2s.
	rows[0] = strings.Replace(rows[0], start.Format(time.RFC3339Nano), start.Add(750*time.Millisecond).Format(time.RFC3339Nano), 1)
	rows[2] = strings.Replace(rows[2], obs.ObservedAt.Format(time.RFC3339Nano), obs.ObservedAt.Add(-250*time.Millisecond).Format(time.RFC3339Nano), 1)
	rows[3] = strings.Replace(rows[3], `"used_bytes":999`, `"used_bytes":1000`, 1)
	rows = append(rows[:4], rows[5:]...)
	source = []byte(strings.Join(rows, "\n") + "\n")
	obs.SourceSHA256 = fmt.Sprintf("%x", sha256.Sum256(source))
	got, err := CalibrateHFMemoryWithSourceV1(config, req, obs, now, time.Hour, source, start, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// Inspect public wire output: old code compiles but lacks the observed statistics.
	b, err := json.Marshal(got.SampleCoverage)
	if err != nil {
		t.Fatal(err)
	}
	var coverage struct {
		MaxGapNanoseconds, ObservedMaxGapNanoseconds, MaxAgeNanoseconds int64
		EvaluationTime                                                  time.Time
		Ranks                                                           []struct {
			TPRank, PPRank, SampleCount uint64
			DeviceID                    string
			FirstSampleAt, LastSampleAt time.Time
			ObservedMaxGapNanoseconds   int64
		}
	}
	if err := json.Unmarshal(b, &coverage); err != nil {
		t.Fatal(err)
	}
	if coverage.MaxGapNanoseconds != int64(3*time.Second) || coverage.ObservedMaxGapNanoseconds != int64(2*time.Second) || coverage.MaxAgeNanoseconds != int64(time.Hour) || !coverage.EvaluationTime.Equal(now) || len(coverage.Ranks) != 2 {
		t.Fatalf("coverage: %s", b)
	}
	a, z := coverage.Ranks[0], coverage.Ranks[1]
	if a.TPRank != 0 || a.PPRank != 0 || a.DeviceID != "gpu-a" || a.SampleCount != 2 || !a.FirstSampleAt.Equal(start) || !a.LastSampleAt.Equal(obs.ObservedAt) || a.ObservedMaxGapNanoseconds != int64(2*time.Second) {
		t.Fatalf("rank 0: %+v", a)
	}
	if z.PPRank != 1 || z.DeviceID != "gpu-b" || z.SampleCount != 3 || !z.FirstSampleAt.Equal(start.Add(750*time.Millisecond)) || !z.LastSampleAt.Equal(obs.ObservedAt.Add(-250*time.Millisecond)) || z.ObservedMaxGapNanoseconds != int64(750*time.Millisecond) {
		t.Fatalf("rank 1: %+v", z)
	}
	if got.EvidenceStatus != "UNATTESTED" {
		t.Fatalf("unexpected evidence: %s", got.EvidenceStatus)
	}
}

func TestMemorySampleCoverageBoundaryGaps(t *testing.T) {
	for _, tc := range []struct {
		name              string
		first, last, want time.Duration
	}{
		{"leading", 1500 * time.Millisecond, 2 * time.Second, 1500 * time.Millisecond},
		{"trailing", 0, 500 * time.Millisecond, 1500 * time.Millisecond},
		{"internal", 0, 2 * time.Second, 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config, req, obs, now, _ := sourceFixture(t)
			start := obs.ObservedAt.Add(-2 * time.Second)
			var rows []string
			for _, rank := range obs.Ranks {
				for _, d := range []time.Duration{tc.first, tc.last} {
					rows = append(rows, fmt.Sprintf(`{"version":"ccp/hf-memory-sample/v1","run_id":%q,"estimate_sha256":%q,"metric":%q,"tp_rank":%d,"pp_rank":%d,"device_id":%q,"at":%q,"used_bytes":%d}`, obs.RunID, obs.EstimateSHA256, obs.Metric, rank.TPRank, rank.PPRank, rank.DeviceID, start.Add(d).Format(time.RFC3339Nano), rank.PeakBytes))
				}
			}
			source := []byte(strings.Join(rows, "\n"))
			obs.SourceSHA256 = fmt.Sprintf("%x", sha256.Sum256(source))
			got, err := CalibrateHFMemoryWithSourceV1(config, req, obs, now, time.Hour, source, start, tc.want)
			if err != nil {
				t.Fatal(err)
			}
			b, err := json.Marshal(got.SampleCoverage)
			if err != nil {
				t.Fatal(err)
			}
			var coverage struct{ ObservedMaxGapNanoseconds int64 }
			if err := json.Unmarshal(b, &coverage); err != nil {
				t.Fatal(err)
			}
			if coverage.ObservedMaxGapNanoseconds != int64(tc.want) {
				t.Fatalf("coverage: %s", b)
			}
			if got, err := CalibrateHFMemoryWithSourceV1(config, req, obs, now, time.Hour, source, start, tc.want-time.Nanosecond); err == nil || got.SampleCoverage != nil {
				t.Fatalf("accepted gap beyond limit: %+v %v", got, err)
			}
		})
	}
}
