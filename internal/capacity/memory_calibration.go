package capacity

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// HFMemoryPeakObservation carries declared sampled peaks from one run. It is
// not a GPU collector or attestation. SourceSHA256 is a reference to original
// evidence, not a verified digest of bytes supplied to this function. V1 only
// compares distinct, declared exclusive devices, with one device per TP/PP rank.
// EstimateSHA256 is the base-report digest from HFMemoryEstimateSHA256V1.
type HFMemoryPeakObservation struct {
	Version, EstimateSHA256, RunID, SourceSHA256, Metric string
	ObservedAt                                           time.Time
	Ranks                                                []HFMemoryPeakRank
}

type HFMemoryPeakRank struct {
	TPRank, PPRank uint64
	DeviceID       string
	PeakBytes      uint64
}

// PredictedBytes excludes the configured safety margin. RequiredBytes includes
// it. AbsoluteErrorPercent uses the observed sampled peak as denominator.
type HFMemoryCalibrationRank struct {
	TPRank, PPRank                                   uint64
	DeviceID                                         string
	PredictedBytes, RequiredBytes, ObservedPeakBytes uint64
	AbsoluteErrorBytes                               uint64
	AbsoluteErrorPercent                             float64
	Underestimated, ExceedsRequiredBytes             bool
}

type HFMemoryCalibrationReport struct {
	Version, EvidenceStatus, EstimateSHA256, RunID, SourceSHA256, Metric string
	ObservedAt                                                           time.Time
	MaxObservedPeakBytes, MaxAbsoluteErrorBytes                          uint64
	Ranks                                                                []HFMemoryCalibrationRank
	Unknowns                                                             []string
	SampleCoverage                                                       *HFMemorySampleCoverage `json:",omitempty"`
}

// HFMemoryEstimateSHA256V1 hashes the compact base estimate report, excluding
// optional header inventories. It does not authenticate the report or weights.
func HFMemoryEstimateSHA256V1(report HFMemoryReport) (string, error) {
	report.WeightInventory = nil
	report.ShardedWeightInventory = nil
	encoded, err := json.Marshal(report)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(encoded)), nil
}

func calibrationID(s string) bool {
	return s != "" && len(s) <= 256 && strings.TrimSpace(s) == s && utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}

// CalibrateHFMemoryV1 recomputes the analytical estimate before comparing it
// with a complete, matching declared observation. asOf and maxAge are explicit
// caller policy inputs, not proof of clock or collector trust. The result is
// always UNATTESTED; never use it as a signed benchmark, capacity commitment or
// admission decision. Per-rank peaks need not occur simultaneously.
func CalibrateHFMemoryV1(raw []byte, req HFMemoryRequest, obs HFMemoryPeakObservation, asOf time.Time, maxAge time.Duration) (HFMemoryCalibrationReport, error) {
	fail := func(reason string) (HFMemoryCalibrationReport, error) {
		return HFMemoryCalibrationReport{}, hfError(reason)
	}
	if obs.Version != "ccp/hf-memory-peak/v1" || obs.Metric != "exclusive-device-sampled-used-bytes" || !calibrationID(obs.RunID) || !hfHex(obs.SourceSHA256, 32) || !hfHex(obs.EstimateSHA256, 32) || asOf.IsZero() || obs.ObservedAt.IsZero() || maxAge <= 0 || obs.ObservedAt.After(asOf) || obs.ObservedAt.Before(asOf.Add(-maxAge)) {
		return fail("invalid peak evidence reference, metric or observation age")
	}
	estimate, err := EstimateHFMemoryV1(raw, req)
	if err != nil {
		return HFMemoryCalibrationReport{}, err
	}
	digest, err := HFMemoryEstimateSHA256V1(estimate)
	if err != nil || digest != obs.EstimateSHA256 || len(obs.Ranks) != len(estimate.Ranks) {
		return fail("peak observation does not match estimate or rank count")
	}
	observed := make(map[[2]uint64]HFMemoryPeakRank, len(obs.Ranks))
	devices := make(map[string]bool, len(obs.Ranks))
	for _, r := range obs.Ranks {
		key := [2]uint64{r.TPRank, r.PPRank}
		if _, ok := observed[key]; ok || devices[r.DeviceID] || !calibrationID(r.DeviceID) || r.PeakBytes == 0 {
			return fail("invalid or duplicate rank/device peak")
		}
		observed[key] = r
		devices[r.DeviceID] = true
	}
	out := HFMemoryCalibrationReport{Version: "ccp/hf-memory-calibration/v1", EvidenceStatus: "UNATTESTED", EstimateSHA256: obs.EstimateSHA256, RunID: obs.RunID, SourceSHA256: obs.SourceSHA256, Metric: obs.Metric, ObservedAt: obs.ObservedAt.UTC(), Unknowns: []string{"source digest, device identity, exclusivity and sampling coverage are unverified", "sampled peaks may miss actual peaks; no hardware or capacity guarantee"}}
	for _, r := range estimate.Ranks {
		peak, ok := observed[[2]uint64{r.TPRank, r.PPRank}]
		if !ok {
			return fail("missing matching rank peak")
		}
		predicted := r.Estimate.RequiredBytes - r.Estimate.MarginBytes
		delta := max(predicted, peak.PeakBytes) - min(predicted, peak.PeakBytes)
		out.Ranks = append(out.Ranks, HFMemoryCalibrationRank{TPRank: r.TPRank, PPRank: r.PPRank, DeviceID: peak.DeviceID, PredictedBytes: predicted, RequiredBytes: r.Estimate.RequiredBytes, ObservedPeakBytes: peak.PeakBytes, AbsoluteErrorBytes: delta, AbsoluteErrorPercent: float64(delta) / float64(peak.PeakBytes) * 100, Underestimated: predicted < peak.PeakBytes, ExceedsRequiredBytes: r.Estimate.RequiredBytes < peak.PeakBytes})
		out.MaxObservedPeakBytes = max(out.MaxObservedPeakBytes, peak.PeakBytes)
		out.MaxAbsoluteErrorBytes = max(out.MaxAbsoluteErrorBytes, delta)
	}
	return out, nil
}
