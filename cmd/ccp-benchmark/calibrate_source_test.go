package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/capacity"
)

func TestCalibrateSourceCLI(t *testing.T) {
	dir := t.TempDir()
	config := []byte(`{"model_type":"llama","architectures":["LlamaForCausalLM"],"hidden_size":8,"num_attention_heads":2,"num_key_value_heads":1,"num_hidden_layers":2,"max_position_embeddings":64,"dtype":"float16"}`)
	req := capacity.HFMemoryRequest{ModelRevision: strings.Repeat("a", 40), ConfigSHA256: fmt.Sprintf("%x", sha256.Sum256(config)), Runtime: "vllm", RuntimeVersion: "test", RuntimeConfigSHA256: strings.Repeat("b", 64), WeightLayoutSHA256: strings.Repeat("c", 64), WeightFormat: "fp16", TotalParameters: 1024, TP: 1, PP: 1, ContextTokens: 4, ConcurrentSequences: 1, BlockTokens: 4, KVBits: 16, MarginBPS: 1000, Ranks: []capacity.HFMemoryRank{{LocalLayers: 2, ResidentParameters: 1024, RuntimeOverheadBytes: 100}}}
	write := func(name string, raw []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	marshal := func(v any) []byte {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	est, err := capacity.EstimateHFMemoryV1(config, req)
	if err != nil {
		t.Fatal(err)
	}
	obs := capacity.HFMemoryPeakObservation{Version: "ccp/hf-memory-peak/v1", EstimateSHA256: fmt.Sprintf("%x", sha256.Sum256(marshal(est))), RunID: "synthetic", Metric: "exclusive-device-sampled-used-bytes", ObservedAt: time.Date(2026, 12, 9, 12, 0, 2, 0, time.UTC), Ranks: []capacity.HFMemoryPeakRank{{DeviceID: "gpu-a", PeakBytes: 2500}}}
	row := func(at string, used uint64) string {
		return fmt.Sprintf(`{"version":"ccp/hf-memory-sample/v1","run_id":%q,"estimate_sha256":%q,"metric":%q,"tp_rank":0,"pp_rank":0,"device_id":"gpu-a","at":%q,"used_bytes":%d}`, obs.RunID, obs.EstimateSHA256, obs.Metric, at, used)
	}
	source := []byte(row("2026-12-09T12:00:00Z", 2000) + "\n" + row("2026-12-09T12:00:01Z", 2500) + "\n" + row("2026-12-09T12:00:02Z", 2200) + "\n")
	obs.SourceSHA256 = fmt.Sprintf("%x", sha256.Sum256(source))
	base := []string{"calibrate", "-config", write("config.json", config), "-request", write("request.json", marshal(req)), "-observation", write("obs.json", marshal(obs)), "-as-of", "2026-12-09T12:01:00Z", "-max-age", "1h"}
	path := write("source.jsonl", source)
	bad := write("bad.jsonl", append(append([]byte{}, source...), '\n'))
	for _, tc := range []struct {
		name            string
		extra           []string
		valid, coverage bool
	}{
		{"legacy", nil, true, false},
		{"verified bytes", []string{"-source", path, "-window-start", "2026-12-09T12:00:00Z", "-max-sample-gap", "1s"}, true, true},
		{"incomplete flags", []string{"-source", path}, false, false},
		{"wrong source", []string{"-source", bad, "-window-start", "2026-12-09T12:00:00Z", "-max-sample-gap", "1s"}, false, false},
		{"invalid window", []string{"-source", path, "-window-start", "invalid", "-max-sample-gap", "1s"}, false, false},
		{"insufficient coverage", []string{"-source", path, "-window-start", "2026-12-09T12:00:00Z", "-max-sample-gap", "500ms"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := run(append(append([]string{}, base...), tc.extra...), &out, &bytes.Buffer{})
			if !tc.valid {
				if err == nil || out.Len() != 0 {
					t.Fatalf("accepted: %v %s", err, out.String())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got capacity.HFMemoryCalibrationReport
			if err = json.Unmarshal(out.Bytes(), &got); err != nil || got.EvidenceStatus != "UNATTESTED" || (got.SampleCoverage != nil) != tc.coverage {
				t.Fatalf("report: %+v %v", got, err)
			}
			if tc.coverage && got.SampleCoverage.SampleCount != 3 {
				t.Fatalf("coverage: %+v", got.SampleCoverage)
			}
		})
	}
}
