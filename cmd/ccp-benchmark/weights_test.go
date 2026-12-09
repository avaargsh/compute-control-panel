package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/capacity"
)

func TestMemoryWeightsCommand(t *testing.T) {
	raw := []byte(`{"model_type":"llama","architectures":["LlamaForCausalLM"],"hidden_size":8,"num_attention_heads":2,"num_key_value_heads":1,"num_hidden_layers":2,"max_position_embeddings":64,"dtype":"float16"}`)
	req := capacity.HFMemoryRequest{ModelRevision: strings.Repeat("a", 40), ConfigSHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), Runtime: "sglang", RuntimeVersion: "test", RuntimeConfigSHA256: strings.Repeat("b", 64), WeightLayoutSHA256: strings.Repeat("c", 64), WeightFormat: "fp16", TotalParameters: 400, TP: 1, PP: 1, ContextTokens: 4, ConcurrentSequences: 1, BlockTokens: 4, KVBits: 16, MarginBPS: 1000, Ranks: []capacity.HFMemoryRank{{LocalLayers: 2, ResidentParameters: 400, RuntimeOverheadBytes: 100}}}
	manifest, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	header := []byte(`{"weight":{"dtype":"F16","shape":[400],"data_offsets":[0,800]}}`)
	file := make([]byte, 8+len(header)+800)
	binary.LittleEndian.PutUint64(file, uint64(len(header)))
	copy(file[8:], header)
	dir := t.TempDir()
	config := filepath.Join(dir, "config.json")
	request := filepath.Join(dir, "request.json")
	weights := filepath.Join(dir, "model.safetensors")
	for path, body := range map[string][]byte{config: raw, request: manifest, weights: file} {
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	base := []string{"memory", "-config", config, "-request", request}
	args := append(append([]string{}, base...), "-weights", weights, "-weights-header-sha256", fmt.Sprintf("%x", sha256.Sum256(header)))
	var out bytes.Buffer
	if err := run(args, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var got capacity.HFMemoryReport
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.WeightInventory == nil || got.WeightInventory.Parameters != 400 || got.EvidenceStatus != "UNATTESTED" || got.WeightInventory.EvidenceStatus != "HEADER_ONLY" {
		t.Fatalf("report: %+v %v", got, err)
	}
	for _, bad := range [][]string{args[:len(args)-2], append(append([]string{}, args[:len(args)-1]...), strings.Repeat("0", 64))} {
		out.Reset()
		if err := run(bad, &out, &bytes.Buffer{}); err == nil || out.Len() != 0 {
			t.Fatalf("accepted: %v %s", err, out.String())
		}
	}
	out.Reset()
	if err := run(base, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out.Bytes(), []byte("WeightInventory")) {
		t.Fatal("legacy report unexpectedly includes inventory")
	}
}
