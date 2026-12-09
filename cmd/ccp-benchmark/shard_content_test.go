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

func TestMemoryShardContentPins(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, raw []byte) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, raw, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	marshal := func(v any) []byte {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	pin := func(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }
	config := []byte(`{"model_type":"llama","architectures":["LlamaForCausalLM"],"hidden_size":8,"num_attention_heads":2,"num_key_value_heads":1,"num_hidden_layers":2,"max_position_embeddings":64,"dtype":"float16"}`)
	req := capacity.HFMemoryRequest{ModelRevision: strings.Repeat("a", 40), ConfigSHA256: pin(config), Runtime: "vllm", RuntimeVersion: "test", RuntimeConfigSHA256: strings.Repeat("b", 64), WeightLayoutSHA256: strings.Repeat("c", 64), WeightFormat: "fp16", TotalParameters: 400, TP: 1, PP: 1, ContextTokens: 4, ConcurrentSequences: 1, BlockTokens: 4, KVBits: 16, MarginBPS: 1000, Ranks: []capacity.HFMemoryRank{{LocalLayers: 2, ResidentParameters: 400, RuntimeOverheadBytes: 100}}}
	headers, content := map[string]string{}, map[string]string{}
	for _, name := range []string{"a", "b"} {
		header := []byte(fmt.Sprintf(`{%q:{"dtype":"F16","shape":[200],"data_offsets":[0,400]}}`, name))
		raw := make([]byte, 8+len(header)+400)
		binary.LittleEndian.PutUint64(raw, uint64(len(header)))
		copy(raw[8:], header)
		file := name + ".safetensors"
		write(file, raw)
		headers[file], content[file] = pin(header), pin(raw)
	}
	index := []byte(`{"metadata":{"total_size":800},"weight_map":{"a":"a.safetensors","b":"b.safetensors"}}`)
	base := []string{"-config", write("config.json", config), "-request", write("request.json", marshal(req))}
	legacy := append(append([]string{}, base...), "-weights-index", write("index.json", index), "-weights-index-sha256", pin(index), "-weights-shard-pins", write("headers.json", marshal(headers)))
	contentPath := write("content.json", marshal(content))
	args := append(append([]string{}, legacy...), "-weights-shard-content-pins", contentPath)
	var out bytes.Buffer
	if err := runMemory(args, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var got capacity.HFMemoryReport
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.EvidenceStatus != "UNATTESTED" || got.ShardedWeightInventory == nil || got.ShardedWeightInventory.EvidenceStatus != "CONTENT_DIGEST_MATCH" || len(got.ShardedWeightInventory.Shards) != 2 || got.ShardedWeightInventory.Parameters != 400 {
		t.Fatalf("report: %+v %v", got, err)
	}
	var baseDigest, verifiedDigest bytes.Buffer
	if err := runMemory(append(append([]string{}, base...), "-estimate-sha256"), &baseDigest, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	digestArgs := append(append([]string{}, args...), "-estimate-sha256")
	if err := runMemory(digestArgs, &verifiedDigest, &bytes.Buffer{}); err != nil || verifiedDigest.String() != baseDigest.String() || len(strings.TrimSpace(verifiedDigest.String())) != 64 {
		t.Fatalf("estimate digest: %v %q vs %q", err, verifiedDigest.String(), baseDigest.String())
	}
	for _, bad := range [][]byte{marshal(map[string]string{"a.safetensors": content["a.safetensors"]}), marshal(map[string]string{"a.safetensors": content["a.safetensors"], "c.safetensors": content["b.safetensors"]}), []byte("null")} {
		write("content.json", bad)
		out.Reset()
		if err := runMemory(args, &out, &bytes.Buffer{}); err == nil || out.Len() != 0 {
			t.Fatalf("accepted pins: %v %s", err, out.String())
		}
	}
	write("content.json", marshal(content))
	out.Reset()
	if err := runMemory(append(append([]string{}, base...), "-weights-shard-content-pins", contentPath), &out, &bytes.Buffer{}); err == nil || out.Len() != 0 {
		t.Fatalf("accepted pins alone: %v %s", err, out.String())
	}
	raw, err := os.ReadFile(filepath.Join(dir, "b.safetensors"))
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 1
	write("b.safetensors", raw)
	out.Reset()
	if err := runMemory(args, &out, &bytes.Buffer{}); err == nil || out.Len() != 0 {
		t.Fatalf("accepted tamper: %v %s", err, out.String())
	}
	verifiedDigest.Reset()
	if err := runMemory(digestArgs, &verifiedDigest, &bytes.Buffer{}); err == nil || verifiedDigest.Len() != 0 {
		t.Fatalf("tampered weights produced estimate digest: %v %q", err, verifiedDigest.String())
	}
	out.Reset()
	if err := runMemory(legacy, &out, &bytes.Buffer{}); err != nil || bytes.Contains(out.Bytes(), []byte("ContentSHA256")) || !bytes.Contains(out.Bytes(), []byte("HEADER_ONLY")) {
		t.Fatalf("legacy: %v %s", err, out.String())
	}
}
