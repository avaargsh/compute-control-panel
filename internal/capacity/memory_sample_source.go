package capacity

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"time"
)

const MaxHFMemorySampleSourceBytes = 16 << 20
const maxHFMemorySampleRows = 100000
const maxHFMemorySampleRowBytes = 16 << 10

// HFMemorySampleCoverage describes validated declared sample bytes and time
// coverage only. It does not authenticate collector, clock, device ownership or
// deployment identity, and it cannot establish the true between-sample peak.
type HFMemorySampleCoverage struct {
	Version, Status        string
	WindowStart, WindowEnd time.Time
	MaxGapNanoseconds      int64
	SampleCount, RankCount uint64
	// MaxGapNanoseconds is the caller's policy threshold, not an observation.
	ObservedMaxGapNanoseconds int64
	EvaluationTime            time.Time
	MaxAgeNanoseconds         int64
	Ranks                     []HFMemoryRankCoverage
}

// HFMemoryRankCoverage reports actual timestamp coverage of one declared
// rank/device, including gaps to both window boundaries.
type HFMemoryRankCoverage struct {
	TPRank, PPRank, SampleCount uint64
	DeviceID                    string
	FirstSampleAt, LastSampleAt time.Time
	ObservedMaxGapNanoseconds   int64
}

// CalibrateHFMemoryWithSourceV1 extends the existing descriptive comparison
// by verifying independently pinned normalized JSONL and recomputing each peak.
// The explicit window and gap are caller policy, not trusted runtime evidence.
func CalibrateHFMemoryWithSourceV1(config []byte, req HFMemoryRequest, obs HFMemoryPeakObservation, asOf time.Time, maxAge time.Duration, source []byte, start time.Time, maxGap time.Duration) (HFMemoryCalibrationReport, error) {
	fail := func(reason string) (HFMemoryCalibrationReport, error) {
		return HFMemoryCalibrationReport{}, hfError(reason)
	}
	if len(source) == 0 || len(source) > MaxHFMemorySampleSourceBytes || start.IsZero() || !start.Before(obs.ObservedAt) || maxGap <= 0 || fmt.Sprintf("%x", sha256.Sum256(source)) != obs.SourceSHA256 {
		return fail("invalid sample source digest, size or window")
	}
	out, err := CalibrateHFMemoryV1(config, req, obs, asOf, maxAge)
	if err != nil {
		return HFMemoryCalibrationReport{}, err
	}
	type series struct {
		want        HFMemoryPeakRank
		first, last time.Time
		peak, count uint64
		maxGap      time.Duration
	}
	ranks := make(map[[2]uint64]*series, len(obs.Ranks))
	for _, r := range obs.Ranks {
		ranks[[2]uint64{r.TPRank, r.PPRank}] = &series{want: r}
	}
	var total uint64
	for rest := source; len(rest) > 0; {
		var line []byte
		line, rest, _ = bytes.Cut(rest, []byte{'\n'})
		if len(line) == 0 || len(line) > maxHFMemorySampleRowBytes || total >= maxHFMemorySampleRows {
			return fail("invalid sample row size or count")
		}
		m, e := hfObject(line)
		var version, run, estimate, metric, device string
		var tp, pp, used uint64
		var at time.Time
		if e != nil || len(m) != 9 || !hfRead(m, "version", &version) || !hfRead(m, "run_id", &run) || !hfRead(m, "estimate_sha256", &estimate) || !hfRead(m, "metric", &metric) || !hfRead(m, "tp_rank", &tp) || !hfRead(m, "pp_rank", &pp) || !hfRead(m, "device_id", &device) || !hfRead(m, "at", &at) || !hfRead(m, "used_bytes", &used) || version != "ccp/hf-memory-sample/v1" || run != obs.RunID || estimate != obs.EstimateSHA256 || metric != obs.Metric || at.IsZero() || at.Before(start) || at.After(obs.ObservedAt) {
			return fail("invalid sample record or run/window binding")
		}
		s := ranks[[2]uint64{tp, pp}]
		if s == nil || device != s.want.DeviceID {
			return fail("sample rank/device mismatch")
		}
		if s.count == 0 {
			gap := at.Sub(start)
			if gap > maxGap {
				return fail("sample start gap exceeds policy")
			}
			s.first = at
			s.maxGap = gap
		} else {
			gap := at.Sub(s.last)
			if !at.After(s.last) || gap > maxGap {
				return fail("sample time order or gap exceeds policy")
			}
			s.maxGap = max(s.maxGap, gap)
		}
		s.last = at
		s.peak = max(s.peak, used)
		s.count++
		total++
	}
	coverage := &HFMemorySampleCoverage{Version: "ccp/hf-memory-sample-coverage/v1", Status: "DIGEST_MATCHED_SAMPLES", WindowStart: start.UTC(), WindowEnd: obs.ObservedAt.UTC(), MaxGapNanoseconds: int64(maxGap), SampleCount: total, RankCount: uint64(len(ranks)), EvaluationTime: asOf.UTC(), MaxAgeNanoseconds: int64(maxAge)}
	// Match the existing estimate order rather than nondeterministic map order.
	for _, rank := range out.Ranks {
		s := ranks[[2]uint64{rank.TPRank, rank.PPRank}]
		endGap := obs.ObservedAt.Sub(s.last)
		if s.count < 2 || endGap > maxGap || s.peak != s.want.PeakBytes {
			return fail("sample coverage or recomputed peak mismatch")
		}
		observedGap := int64(max(s.maxGap, endGap))
		coverage.ObservedMaxGapNanoseconds = max(coverage.ObservedMaxGapNanoseconds, observedGap)
		coverage.Ranks = append(coverage.Ranks, HFMemoryRankCoverage{TPRank: rank.TPRank, PPRank: rank.PPRank, DeviceID: rank.DeviceID, SampleCount: s.count, FirstSampleAt: s.first.UTC(), LastSampleAt: s.last.UTC(), ObservedMaxGapNanoseconds: observedGap})
	}
	out.SampleCoverage = coverage
	out.Unknowns = []string{"sample bytes and declared coverage match; collector authenticity, device identity, exclusivity and deployment are unverified", "sampled peaks may miss actual peaks; no hardware or capacity guarantee"}
	return out, nil
}
