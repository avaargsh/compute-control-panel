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

func TestMemoryExplicitWeightFlagsFailClosed(t *testing.T) {
	dir := t.TempDir()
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
	pin := func(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }
	config := []byte(`{"model_type":"llama","architectures":["LlamaForCausalLM"],"hidden_size":8,"num_attention_heads":2,"num_key_value_heads":1,"num_hidden_layers":2,"max_position_embeddings":64,"dtype":"float16"}`)
	req := capacity.HFMemoryRequest{ModelRevision: strings.Repeat("a", 40), ConfigSHA256: pin(config), Runtime: "vllm", RuntimeVersion: "test", RuntimeConfigSHA256: strings.Repeat("b", 64), WeightLayoutSHA256: strings.Repeat("c", 64), WeightFormat: "fp16", TotalParameters: 1024, TP: 1, PP: 1, ContextTokens: 4, ConcurrentSequences: 1, BlockTokens: 4, KVBits: 16, MarginBPS: 1000, Ranks: []capacity.HFMemoryRank{{LocalLayers: 2, ResidentParameters: 1024, RuntimeOverheadBytes: 100}}}
	base := []string{"-config", write("config.json", config), "-request", write("request.json", marshal(req))}
	header := []byte(`{"a":{"dtype":"F16","shape":[1024],"data_offsets":[0,2048]}}`)
	raw := make([]byte, 8+len(header)+2048)
	binary.LittleEndian.PutUint64(raw, uint64(len(header)))
	copy(raw[8:], header)
	weight := write("a.safetensors", raw)
	index := []byte(`{"metadata":{"total_size":2048},"weight_map":{"a":"a.safetensors"}}`)
	single := []string{"-weights", weight, "-weights-header-sha256", pin(header)}
	sharded := []string{"-weights-index", write("index.json", index), "-weights-index-sha256", pin(index), "-weights-shard-pins", write("headers.json", marshal(map[string]string{"a.safetensors": pin(header)}))}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"base", nil, "UNATTESTED"},
		{"single header", single, "HEADER_ONLY"},
		{"sharded header", sharded, "HEADER_ONLY"},
		{"single content", append(append([]string{}, single...), "-weights-sha256", pin(raw)), "CONTENT_DIGEST_MATCH"},
		{"sharded content", append(append([]string{}, sharded...), "-weights-shard-content-pins", write("content.json", marshal(map[string]string{"a.safetensors": pin(raw)}))), "CONTENT_DIGEST_MATCH"},
		{"empty single path", []string{"-weights", ""}, ""},
		{"empty header", []string{"-weights-header-sha256", ""}, ""},
		{"empty content pin", []string{"-weights-sha256", ""}, ""},
		{"empty index", []string{"-weights-index", ""}, ""},
		{"empty index digest", []string{"-weights-index-sha256", ""}, ""},
		{"empty header pins", []string{"-weights-shard-pins", ""}, ""},
		{"empty content pins", []string{"-weights-shard-content-pins", ""}, ""},
		{"single content downgrade", append(append([]string{}, single...), "-weights-sha256", ""), ""},
		{"sharded content downgrade", append(append([]string{}, sharded...), "-weights-shard-content-pins", ""), ""},
		{"digest downgrade", append(append([]string{}, sharded...), "-weights-shard-content-pins=", "-estimate-sha256"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := runMemory(append(append([]string{}, base...), tc.args...), &out, &bytes.Buffer{})
			if tc.want == "" {
				if err == nil || out.Len() != 0 {
					t.Fatalf("explicit empty verification flag accepted: %v %q", err, out.String())
				}
				return
			}
			if err != nil || !bytes.Contains(out.Bytes(), []byte(tc.want)) {
				t.Fatalf("valid mode rejected: %v %q", err, out.String())
			}
		})
	}
}
