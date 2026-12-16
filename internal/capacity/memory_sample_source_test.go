package capacity

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"
)

func sourceFixture(t *testing.T) ([]byte, HFMemoryRequest, HFMemoryPeakObservation, time.Time, []byte) {
	t.Helper()
	config, req, obs, now := calibrationFixture(t)
	start := obs.ObservedAt.Add(-2 * time.Second)
	var rows []string
	for _, rank := range obs.Ranks {
		for i, used := range []uint64{rank.PeakBytes - 1, rank.PeakBytes, rank.PeakBytes - 2} {
			rows = append(rows, fmt.Sprintf(`{"version":"ccp/hf-memory-sample/v1","run_id":%q,"estimate_sha256":%q,"metric":%q,"tp_rank":%d,"pp_rank":%d,"device_id":%q,"at":%q,"used_bytes":%d}`, obs.RunID, obs.EstimateSHA256, obs.Metric, rank.TPRank, rank.PPRank, rank.DeviceID, start.Add(time.Duration(i)*time.Second).Format(time.RFC3339Nano), used))
		}
	}
	source := []byte(strings.Join(rows, "\n") + "\n")
	obs.SourceSHA256 = fmt.Sprintf("%x", sha256.Sum256(source))
	return config, req, obs, now, source
}

func TestMemorySampleSource(t *testing.T) {
	config, req, obs, now, source := sourceFixture(t)
	start := obs.ObservedAt.Add(-2 * time.Second)
	got, err := CalibrateHFMemoryWithSourceV1(config, req, obs, now, time.Hour, source, start, time.Second)
	if err != nil || got.EvidenceStatus != "UNATTESTED" || got.SampleCoverage == nil || got.SampleCoverage.SampleCount != 6 || got.SampleCoverage.RankCount != 2 || got.MaxAbsoluteErrorBytes != 212 {
		t.Fatalf("report: %+v %v", got, err)
	}
	legacy, err := CalibrateHFMemoryV1(config, req, obs, now, time.Hour)
	if err != nil || legacy.SampleCoverage != nil {
		t.Fatalf("legacy: %+v %v", legacy, err)
	}
}

func TestMemorySampleSourceRejectsInvalid(t *testing.T) {
	for _, name := range []string{"digest", "wrong run", "wrong estimate", "wrong metric", "wrong device", "wrong rank", "peak mismatch", "missing rank", "duplicate time", "gap", "late start", "early end", "outside window", "duplicate key", "unknown key", "null bytes", "oversize", "invalid UTF8", "zero gap"} {
		t.Run(name, func(t *testing.T) {
			config, req, obs, now, source := sourceFixture(t)
			start, gap := obs.ObservedAt.Add(-2*time.Second), time.Second
			rows := strings.Split(strings.TrimSuffix(string(source), "\n"), "\n")
			switch name {
			case "wrong run":
				rows[0] = strings.Replace(rows[0], `"run_id":"test-run"`, `"run_id":"other"`, 1)
			case "wrong estimate":
				rows[0] = strings.Replace(rows[0], obs.EstimateSHA256, strings.Repeat("0", 64), 1)
			case "wrong metric":
				rows[0] = strings.Replace(rows[0], obs.Metric, "other", 1)
			case "wrong device":
				rows[0] = strings.Replace(rows[0], `"device_id":"gpu-b"`, `"device_id":"gpu-a"`, 1)
			case "wrong rank":
				rows[0] = strings.Replace(rows[0], `"pp_rank":1`, `"pp_rank":2`, 1)
			case "peak mismatch":
				rows[1] = strings.Replace(rows[1], `"used_bytes":1500`, `"used_bytes":1499`, 1)
			case "missing rank":
				rows = rows[:3]
			case "duplicate time":
				rows[1] = rows[0]
			case "gap":
				rows = append(rows[:1], rows[2:]...)
			case "late start":
				start = start.Add(-2 * time.Second)
			case "early end":
				obs.ObservedAt = obs.ObservedAt.Add(2 * time.Second)
			case "outside window":
				start = start.Add(time.Second)
			case "duplicate key":
				rows[0] = strings.Replace(rows[0], `"used_bytes":`, `"used_bytes":1,"used_bytes":`, 1)
			case "unknown key":
				rows[0] = strings.Replace(rows[0], `"used_bytes":`, `"extra":1,"used_bytes":`, 1)
			case "null bytes":
				rows[0] = strings.Replace(rows[0], `"used_bytes":1499`, `"used_bytes":null`, 1)
			case "oversize":
				rows[0] = strings.Repeat(" ", MaxHFMemorySampleSourceBytes+1)
			case "invalid UTF8":
				rows[0] = string([]byte{0xff})
			case "zero gap":
				gap = 0
			}
			source = []byte(strings.Join(rows, "\n") + "\n")
			if name != "digest" {
				obs.SourceSHA256 = fmt.Sprintf("%x", sha256.Sum256(source))
			} else {
				obs.SourceSHA256 = strings.Repeat("0", 64)
			}
			if got, err := CalibrateHFMemoryWithSourceV1(config, req, obs, now, time.Hour, source, start, gap); err == nil || got.Version != "" || got.SampleCoverage != nil {
				t.Fatalf("accepted invalid source: %+v %v", got, err)
			}
		})
	}
}
