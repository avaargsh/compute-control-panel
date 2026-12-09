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

func TestMemoryShardedWeightsCLI(t *testing.T) {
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
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	config := []byte(`{"model_type":"llama","architectures":["LlamaForCausalLM"],"hidden_size":8,"num_attention_heads":2,"num_key_value_heads":1,"num_hidden_layers":2,"max_position_embeddings":64,"dtype":"float16"}`)
	req := capacity.HFMemoryRequest{ModelRevision: strings.Repeat("a", 40), ConfigSHA256: fmt.Sprintf("%x", sha256.Sum256(config)), Runtime: "vllm", RuntimeVersion: "test", RuntimeConfigSHA256: strings.Repeat("b", 64), WeightLayoutSHA256: strings.Repeat("c", 64), WeightFormat: "fp16", TotalParameters: 1024, TP: 1, PP: 1, ContextTokens: 4, ConcurrentSequences: 1, BlockTokens: 4, KVBits: 16, MarginBPS: 1000, Ranks: []capacity.HFMemoryRank{{LocalLayers: 2, ResidentParameters: 1024, RuntimeOverheadBytes: 100}}}
	pins := map[string]string{}
	for _, name := range []string{"a", "b"} {
		header := []byte(fmt.Sprintf(`{%q:{"dtype":"F16","shape":[512],"data_offsets":[0,1024]}}`, name))
		data := make([]byte, 8+len(header)+1024)
		binary.LittleEndian.PutUint64(data, uint64(len(header)))
		copy(data[8:], header)
		write(name+".safetensors", data)
		pins[name+".safetensors"] = fmt.Sprintf("%x", sha256.Sum256(header))
	}
	index := []byte(`{"metadata":{"total_size":2048},"weight_map":{"a":"a.safetensors","b":"b.safetensors"}}`)
	indexPath := write("model.safetensors.index.json", index)
	indexPin := fmt.Sprintf("%x", sha256.Sum256(index))
	pinPath := write("pins.json", marshal(pins))
	base := []string{"memory", "-config", write("config.json", config), "-request", write("request.json", marshal(req))}
	shards := []string{"-weights-index", indexPath, "-weights-index-sha256", indexPin, "-weights-shard-pins", pinPath}
	for _, tc := range []struct {
		name             string
		args             []string
		valid, inventory bool
	}{
		{"legacy", nil, true, false},
		{"valid", shards, true, true},
		{"partial", shards[:2], false, false},
		{"wrong index pin", []string{"-weights-index", indexPath, "-weights-index-sha256", strings.Repeat("0", 64), "-weights-shard-pins", pinPath}, false, false},
		{"missing shard", []string{"-weights-index", indexPath, "-weights-index-sha256", indexPin, "-weights-shard-pins", write("missing.json", marshal(map[string]string{"a.safetensors": pins["a.safetensors"]}))}, false, false},
		{"wrong header", []string{"-weights-index", indexPath, "-weights-index-sha256", indexPin, "-weights-shard-pins", write("bad.json", marshal(map[string]string{"a.safetensors": pins["a.safetensors"], "b.safetensors": strings.Repeat("0", 64)}))}, false, false},
		{"duplicate pin", []string{"-weights-index", indexPath, "-weights-index-sha256", indexPin, "-weights-shard-pins", write("duplicate.json", []byte(fmt.Sprintf(`{"a.safetensors":%q,"a.safetensors":%q}`, pins["a.safetensors"], pins["a.safetensors"])))}, false, false},
		{"mixed modes", append(append([]string{}, shards...), "-weights", filepath.Join(dir, "a.safetensors"), "-weights-header-sha256", pins["a.safetensors"]), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := run(append(append([]string{}, base...), tc.args...), &out, &bytes.Buffer{})
			if !tc.valid {
				if err == nil || out.Len() != 0 {
					t.Fatalf("accepted: %v %s", err, out.String())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				EvidenceStatus         string
				ShardedWeightInventory *capacity.ShardedWeightInventory
			}
			if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.EvidenceStatus != "UNATTESTED" || (got.ShardedWeightInventory != nil) != tc.inventory {
				t.Fatalf("report: %+v %v", got, err)
			}
			if tc.inventory {
				inv := got.ShardedWeightInventory
				if inv.EvidenceStatus != "HEADER_ONLY" || inv.Parameters != 1024 || inv.PayloadBytes != 2048 || len(inv.Shards) != 2 || inv.IndexSHA256 != indexPin {
					t.Fatalf("inventory: %+v", inv)
				}
			}
		})
	}
	var baseReport bytes.Buffer
	if err := run(base, &baseReport, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("%x\n", sha256.Sum256(bytes.TrimSuffix(baseReport.Bytes(), []byte("\n"))))
	header := []byte(`{"all":{"dtype":"F16","shape":[1024],"data_offsets":[0,2048]}}`)
	data := make([]byte, 8+len(header)+2048)
	binary.LittleEndian.PutUint64(data, uint64(len(header)))
	copy(data[8:], header)
	single := []string{"-weights", write("single.safetensors", data), "-weights-header-sha256", fmt.Sprintf("%x", sha256.Sum256(header))}
	for _, tc := range []struct {
		name  string
		args  []string
		valid bool
	}{
		{"base digest", nil, true},
		{"sharded digest", shards, true},
		{"single digest", single, true},
		{"content verified digest", append(append([]string{}, single...), "-weights-sha256", fmt.Sprintf("%x", sha256.Sum256(data))), true},
		{"invalid content digest", append(append([]string{}, single...), "-weights-sha256", strings.Repeat("0", 64)), false},
		{"invalid shard digest", []string{"-weights-index", indexPath, "-weights-index-sha256", strings.Repeat("0", 64), "-weights-shard-pins", pinPath}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			args := append(append(append([]string{}, base...), tc.args...), "-estimate-sha256")
			err := run(args, &out, &bytes.Buffer{})
			if tc.valid {
				if err != nil || out.String() != want {
					t.Fatalf("digest: %v %q want %q", err, out.String(), want)
				}
			} else if err == nil || out.Len() != 0 {
				t.Fatalf("invalid input produced digest: %v %q", err, out.String())
			}
		})
	}
}
