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

func TestCalibrateCommand(t *testing.T) {
	dir := t.TempDir()
	config := []byte(`{"model_type":"llama","architectures":["LlamaForCausalLM"],"hidden_size":8,"num_attention_heads":2,"num_key_value_heads":1,"num_hidden_layers":2,"max_position_embeddings":64,"dtype":"float16"}`)
	req := capacity.HFMemoryRequest{ModelRevision: strings.Repeat("a", 40), ConfigSHA256: fmt.Sprintf("%x", sha256.Sum256(config)), Runtime: "vllm", RuntimeVersion: "test", RuntimeConfigSHA256: strings.Repeat("b", 64), WeightLayoutSHA256: strings.Repeat("c", 64), WeightFormat: "fp16", TotalParameters: 1024, TP: 1, PP: 2, ContextTokens: 4, ConcurrentSequences: 1, BlockTokens: 4, KVBits: 16, MarginBPS: 1000, Ranks: []capacity.HFMemoryRank{{LocalLayers: 1, ResidentParameters: 512, RuntimeOverheadBytes: 100}, {PPRank: 1, LocalLayers: 1, ResidentParameters: 512, RuntimeOverheadBytes: 200}}}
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
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	cfg, request := write("config.json", config), write("request.json", marshal(req))
	var estimate bytes.Buffer
	if err := run([]string{"memory", "-config", cfg, "-request", request}, &estimate, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	obs := capacity.HFMemoryPeakObservation{Version: "ccp/hf-memory-peak/v1", EstimateSHA256: fmt.Sprintf("%x", sha256.Sum256(bytes.TrimSuffix(estimate.Bytes(), []byte("\n")))), RunID: "synthetic-run", SourceSHA256: strings.Repeat("d", 64), Metric: "exclusive-device-sampled-used-bytes", ObservedAt: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC), Ranks: []capacity.HFMemoryPeakRank{{DeviceID: "gpu-a", PeakBytes: 1000}, {PPRank: 1, DeviceID: "gpu-b", PeakBytes: 1500}}}
	original := marshal(obs)
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"valid", original},
		{"wrong estimate", bytes.Replace(original, []byte(obs.EstimateSHA256), []byte(strings.Repeat("0", 64)), 1)},
		{"duplicate", append([]byte(`{"VERSION":"ccp/hf-memory-peak/v1",`), original[1:]...)},
		{"unknown", append([]byte(`{"extra":1,`), original[1:]...)},
		{"trailing", append(append([]byte{}, original...), []byte(`{}`)...)},
		{"invalid UTF8", []byte{0xff}},
		{"oversize", bytes.Repeat([]byte(" "), capacity.MaxHFConfigBytes+1)},
		{"stale", bytes.Replace(original, []byte("2026-12-09T12:00:00Z"), []byte("2026-12-09T10:00:00Z"), 1)},
		{"future", bytes.Replace(original, []byte("2026-12-09T12:00:00Z"), []byte("2026-12-09T13:00:00Z"), 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := write("observation.json", tc.raw)
			var out bytes.Buffer
			err := run([]string{"calibrate", "-config", cfg, "-request", request, "-observation", path, "-as-of", "2026-12-09T12:01:00Z", "-max-age", "1h"}, &out, &bytes.Buffer{})
			if tc.name != "valid" {
				if err == nil || out.Len() != 0 {
					t.Fatalf("accepted: %v %s", err, out.String())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got capacity.HFMemoryCalibrationReport
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Version != "ccp/hf-memory-calibration/v1" || got.EvidenceStatus != "UNATTESTED" || got.EstimateSHA256 != obs.EstimateSHA256 || got.MaxAbsoluteErrorBytes != 212 || len(got.Ranks) != 2 || !got.Ranks[1].ExceedsRequiredBytes {
				t.Fatalf("unexpected report: %+v", got)
			}
			if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, original) {
				t.Fatalf("observation modified: %v", err)
			}
		})
	}
}

func TestCalibrateArguments(t *testing.T) {
	var out, diagnostic bytes.Buffer
	if err := run([]string{"calibrate", "-help"}, &out, &diagnostic); err != nil || out.Len() != 0 || !strings.Contains(diagnostic.String(), "-observation") {
		t.Fatalf("help: %v %s", err, diagnostic.String())
	}
	for _, args := range [][]string{{"calibrate"}, {"calibrate", "-max-age", "-1s"}, {"calibrate", "-as-of", "invalid"}, {"calibrate", "extra"}} {
		if err := run(args, &out, &diagnostic); err == nil || out.Len() != 0 {
			t.Fatalf("accepted: %v", args)
		}
	}
}
