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

func TestMemoryContentPin(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, body []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	pin := func(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
	config := []byte(`{"model_type":"llama","architectures":["LlamaForCausalLM"],"hidden_size":8,"num_attention_heads":2,"num_key_value_heads":1,"num_hidden_layers":2,"max_position_embeddings":64,"dtype":"float16"}`)
	req := capacity.HFMemoryRequest{ModelRevision: strings.Repeat("a", 40), ConfigSHA256: pin(config), Runtime: "vllm", RuntimeVersion: "test", RuntimeConfigSHA256: strings.Repeat("b", 64), WeightLayoutSHA256: strings.Repeat("c", 64), WeightFormat: "fp16", TotalParameters: 400, TP: 1, PP: 1, ContextTokens: 4, ConcurrentSequences: 1, BlockTokens: 4, KVBits: 16, MarginBPS: 1000, Ranks: []capacity.HFMemoryRank{{LocalLayers: 2, ResidentParameters: 400, RuntimeOverheadBytes: 100}}}
	manifest, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	header := []byte(`{"a":{"dtype":"F16","shape":[400],"data_offsets":[0,800]}}`)
	raw := make([]byte, 8+len(header)+800)
	binary.LittleEndian.PutUint64(raw, uint64(len(header)))
	copy(raw[8:], header)
	base := []string{"-config", write("config.json", config), "-request", write("request.json", manifest)}
	weights := write("model.safetensors", raw)
	legacy := append(append([]string{}, base...), "-weights", weights, "-weights-header-sha256", pin(header))
	args := append(append([]string{}, legacy...), "-weights-sha256", pin(raw))
	var out bytes.Buffer
	if err := runMemory(args, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var got capacity.HFMemoryReport
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.EvidenceStatus != "UNATTESTED" || got.WeightInventory == nil || got.WeightInventory.EvidenceStatus != "CONTENT_DIGEST_MATCH" || got.WeightInventory.ContentSHA256 != pin(raw) {
		t.Fatalf("report: %+v %v", got, err)
	}
	for _, bad := range [][]string{append(append([]string{}, base...), "-weights-sha256", pin(raw)), append(append([]string{}, legacy...), "-weights-sha256", strings.Repeat("0", 64))} {
		out.Reset()
		if err := runMemory(bad, &out, &bytes.Buffer{}); err == nil || out.Len() != 0 {
			t.Fatalf("accepted: %v %s", err, out.String())
		}
	}
	raw[len(raw)-1] ^= 1
	write("model.safetensors", raw)
	out.Reset()
	if err := runMemory(args, &out, &bytes.Buffer{}); err == nil || out.Len() != 0 {
		t.Fatalf("tampered accepted: %v %s", err, out.String())
	}
	out.Reset()
	if err := runMemory(legacy, &out, &bytes.Buffer{}); err != nil || bytes.Contains(out.Bytes(), []byte("ContentSHA256")) {
		t.Fatalf("legacy: %v %s", err, out.String())
	}
}
