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

	"github.com/avaargsh/compute-control-panel/internal/capacity"
)

func TestMemoryCommand(t *testing.T) {
	raw := []byte(`{"model_type":"llama","architectures":["LlamaForCausalLM"],"hidden_size":8,"num_attention_heads":2,"num_key_value_heads":1,"num_hidden_layers":2,"max_position_embeddings":64,"dtype":"float16"}`)
	req := capacity.HFMemoryRequest{ModelRevision: strings.Repeat("a", 40), ConfigSHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), Runtime: "sglang", RuntimeVersion: "test", RuntimeConfigSHA256: strings.Repeat("b", 64), WeightLayoutSHA256: strings.Repeat("c", 64), WeightFormat: "fp16", TotalParameters: 400, TP: 1, PP: 1, ContextTokens: 4, ConcurrentSequences: 1, BlockTokens: 4, KVBits: 16, MarginBPS: 1000, Ranks: []capacity.HFMemoryRank{{LocalLayers: 2, ResidentParameters: 400, RuntimeOverheadBytes: 100}}, CandidateBytes: []uint64{500, 1500}}
	dir := t.TempDir()
	config := filepath.Join(dir, "config.json")
	request := filepath.Join(dir, "request.json")
	if err := os.WriteFile(config, raw, 0600); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(request, data, 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"memory", "-config", config, "-request", request}
	var out bytes.Buffer
	if err := run(args, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var report capacity.HFMemoryReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.Version != "ccp/hf-memory-report/v1" || report.Replica.MaxRequiredBytes != 1131 || report.EvidenceStatus != "UNATTESTED" || report.Candidates[0].FitsByBytes || !report.Candidates[1].FitsByBytes {
		t.Fatalf("report: %+v %v", report, err)
	}
	for name, body := range map[string][]byte{"unknown": append(append([]byte{}, data[:len(data)-1]...), []byte(`,"Bogus":1}`)...), "duplicate": append(append([]byte{}, data[:len(data)-1]...), []byte(`,"tp":2}`)...), "trailing": append(append([]byte{}, data...), []byte(` {}`)...), "oversized": bytes.Repeat([]byte{' '}, capacity.MaxHFConfigBytes+1)} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(request, body, 0600); err != nil {
				t.Fatal(err)
			}
			out.Reset()
			if err := run(args, &out, &bytes.Buffer{}); err == nil || out.Len() != 0 {
				t.Fatalf("accepted: %v %s", err, out.String())
			}
		})
	}
	req.TotalParameters, req.Ranks[0].ResidentParameters = 100, 100
	data, err = json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(request, data, 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err = run(args, &out, &bytes.Buffer{}); err == nil || out.Len() != 0 || !strings.Contains(err.Error(), "total parameters below") {
		t.Fatalf("impossible geometry accepted: %v %s", err, out.String())
	}
	if after, err := os.ReadFile(config); err != nil || !bytes.Equal(raw, after) {
		t.Fatal("config modified")
	}
}
