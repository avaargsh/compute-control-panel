package capacity

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func calibrationFixture(t *testing.T) ([]byte, HFMemoryRequest, HFMemoryPeakObservation, time.Time) {
	t.Helper()
	raw := []byte(`{"model_type":"llama","architectures":["LlamaForCausalLM"],"hidden_size":8,"num_attention_heads":2,"num_key_value_heads":1,"num_hidden_layers":2,"max_position_embeddings":64,"dtype":"float16"}`)
	req := HFMemoryRequest{ModelRevision: strings.Repeat("a", 40), ConfigSHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), Runtime: "vllm", RuntimeVersion: "test", RuntimeConfigSHA256: strings.Repeat("b", 64), WeightLayoutSHA256: strings.Repeat("c", 64), WeightFormat: "fp16", TotalParameters: 1024, TP: 1, PP: 2, ContextTokens: 4, ConcurrentSequences: 1, BlockTokens: 4, KVBits: 16, MarginBPS: 1000, Ranks: []HFMemoryRank{{PPRank: 0, LocalLayers: 1, ResidentParameters: 512, RuntimeOverheadBytes: 100}, {PPRank: 1, LocalLayers: 1, ResidentParameters: 512, RuntimeOverheadBytes: 200}}}
	estimate, err := EstimateHFMemoryV1(raw, req)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(estimate)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	obs := HFMemoryPeakObservation{Version: "ccp/hf-memory-peak/v1", EstimateSHA256: fmt.Sprintf("%x", sha256.Sum256(encoded)), RunID: "test-run", SourceSHA256: strings.Repeat("d", 64), Metric: "exclusive-device-sampled-used-bytes", ObservedAt: now.Add(-time.Minute), Ranks: []HFMemoryPeakRank{{PPRank: 1, DeviceID: "gpu-b", PeakBytes: 1500}, {PPRank: 0, DeviceID: "gpu-a", PeakBytes: 1000}}}
	return raw, req, obs, now
}

func TestHFMemoryCalibration(t *testing.T) {
	raw, req, obs, now := calibrationFixture(t)
	got, err := CalibrateHFMemoryV1(raw, req, obs, now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// Base bytes: rank0=1024+64+100=1188; rank1=1288.
	if got.Version != "ccp/hf-memory-calibration/v1" || got.EvidenceStatus != "UNATTESTED" || got.EstimateSHA256 != obs.EstimateSHA256 || got.SourceSHA256 != obs.SourceSHA256 || got.MaxObservedPeakBytes != 1500 || got.MaxAbsoluteErrorBytes != 212 || len(got.Ranks) != 2 {
		t.Fatalf("unexpected report: %+v", got)
	}
	a, b := got.Ranks[0], got.Ranks[1]
	if a.PPRank != 0 || a.PredictedBytes != 1188 || a.AbsoluteErrorBytes != 188 || a.Underestimated || a.ExceedsRequiredBytes || b.PPRank != 1 || b.PredictedBytes != 1288 || b.AbsoluteErrorBytes != 212 || !b.Underestimated || !b.ExceedsRequiredBytes {
		t.Fatalf("unexpected rank comparison: %+v %+v", a, b)
	}
	if a.AbsoluteErrorPercent != 18.8 || b.AbsoluteErrorPercent < 14.13 || b.AbsoluteErrorPercent > 14.14 {
		t.Fatalf("relative errors: %+v %+v", a, b)
	}
}

func TestHFMemoryCalibrationRejectsMismatch(t *testing.T) {
	for name, mutate := range map[string]func(*HFMemoryRequest, *HFMemoryPeakObservation, *time.Time, *time.Duration){
		"version": func(_ *HFMemoryRequest, o *HFMemoryPeakObservation, _ *time.Time, _ *time.Duration) {
			o.Version = "other"
		},
		"wrong estimate": func(_ *HFMemoryRequest, o *HFMemoryPeakObservation, _ *time.Time, _ *time.Duration) {
			o.EstimateSHA256 = strings.Repeat("0", 64)
		},
		"runtime drift": func(r *HFMemoryRequest, _ *HFMemoryPeakObservation, _ *time.Time, _ *time.Duration) {
			r.RuntimeVersion = "other"
		},
		"context drift": func(r *HFMemoryRequest, _ *HFMemoryPeakObservation, _ *time.Time, _ *time.Duration) {
			r.ContextTokens++
		},
		"bad source digest": func(_ *HFMemoryRequest, o *HFMemoryPeakObservation, _ *time.Time, _ *time.Duration) {
			o.SourceSHA256 = "none"
		},
		"missing run": func(_ *HFMemoryRequest, o *HFMemoryPeakObservation, _ *time.Time, _ *time.Duration) { o.RunID = "" },
		"wrong metric": func(_ *HFMemoryRequest, o *HFMemoryPeakObservation, _ *time.Time, _ *time.Duration) {
			o.Metric = "process-allocated"
		},
		"missing rank": func(_ *HFMemoryRequest, o *HFMemoryPeakObservation, _ *time.Time, _ *time.Duration) {
			o.Ranks = o.Ranks[:1]
		},
		"duplicate rank": func(_ *HFMemoryRequest, o *HFMemoryPeakObservation, _ *time.Time, _ *time.Duration) {
			o.Ranks[1].PPRank = 1
		},
		"unknown rank": func(_ *HFMemoryRequest, o *HFMemoryPeakObservation, _ *time.Time, _ *time.Duration) {
			o.Ranks[1].PPRank = 2
		},
		"duplicate device": func(_ *HFMemoryRequest, o *HFMemoryPeakObservation, _ *time.Time, _ *time.Duration) {
			o.Ranks[1].DeviceID = o.Ranks[0].DeviceID
		},
		"missing device": func(_ *HFMemoryRequest, o *HFMemoryPeakObservation, _ *time.Time, _ *time.Duration) {
			o.Ranks[1].DeviceID = ""
		},
		"zero peak": func(_ *HFMemoryRequest, o *HFMemoryPeakObservation, _ *time.Time, _ *time.Duration) {
			o.Ranks[1].PeakBytes = 0
		},
		"future": func(_ *HFMemoryRequest, o *HFMemoryPeakObservation, n *time.Time, _ *time.Duration) {
			o.ObservedAt = n.Add(time.Second)
		},
		"stale": func(_ *HFMemoryRequest, o *HFMemoryPeakObservation, n *time.Time, _ *time.Duration) {
			o.ObservedAt = n.Add(-2 * time.Hour)
		},
		"no age": func(_ *HFMemoryRequest, _ *HFMemoryPeakObservation, _ *time.Time, a *time.Duration) { *a = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			raw, req, obs, now := calibrationFixture(t)
			age := time.Hour
			mutate(&req, &obs, &now, &age)
			got, err := CalibrateHFMemoryV1(raw, req, obs, now, age)
			if err == nil || got.Version != "" || got.Ranks != nil {
				t.Fatalf("accepted invalid: %+v %v", got, err)
			}
		})
	}
}

func TestHFMemoryCalibrationBoundaries(t *testing.T) {
	raw, req, obs, now := calibrationFixture(t)
	obs.ObservedAt = now.Add(-time.Hour)
	obs.Ranks[0].PeakBytes = 1300 // Above prediction but within safety margin.
	obs.Ranks[1].PeakBytes = ^uint64(0)
	got, err := CalibrateHFMemoryV1(raw, req, obs, now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if got.Ranks[0].AbsoluteErrorBytes != ^uint64(0)-1188 || got.MaxObservedPeakBytes != ^uint64(0) || !got.Ranks[1].Underestimated || got.Ranks[1].ExceedsRequiredBytes {
		t.Fatalf("boundary comparison: %+v", got)
	}
}
