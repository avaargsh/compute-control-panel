package capacity

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func TestHFMemoryDenseMLPParameterFloor(t *testing.T) {
	const config = `{"model_type":"qwen2","architectures":["Qwen2ForCausalLM"],"hidden_size":8,"num_attention_heads":4,"num_key_value_heads":1,"num_hidden_layers":2,"max_position_embeddings":64,"dtype":"float16","intermediate_size":16}`
	// Attention: 320; gate/up/down projections: 3*8*16*2 = 768.
	const floor = 1088
	request := func(raw string, n uint64) HFMemoryRequest {
		return HFMemoryRequest{ModelRevision: strings.Repeat("a", 40), ConfigSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(raw))), Runtime: "vllm", RuntimeVersion: "test", RuntimeConfigSHA256: strings.Repeat("b", 64), WeightLayoutSHA256: strings.Repeat("c", 64), WeightFormat: "fp16", TotalParameters: n, TP: 1, PP: 1, ContextTokens: 4, ConcurrentSequences: 1, BlockTokens: 4, KVBits: 16, MarginBPS: 1000, Ranks: []HFMemoryRank{{LocalLayers: 2, ResidentParameters: n, RuntimeOverheadBytes: 100}}}
	}
	for _, model := range []struct{ typ, arch string }{{"qwen2", "Qwen2ForCausalLM"}, {"qwen3", "Qwen3ForCausalLM"}, {"llama", "LlamaForCausalLM"}} {
		t.Run(model.typ, func(t *testing.T) {
			raw := strings.ReplaceAll(strings.ReplaceAll(config, `"qwen2"`, fmt.Sprintf("%q", model.typ)), "Qwen2ForCausalLM", model.arch)
			if model.typ == "qwen3" {
				raw = strings.TrimSuffix(raw, "}") + `,"head_dim":2}`
			}
			if got, err := EstimateHFMemoryV1([]byte(raw), request(raw, floor-1)); err == nil || got.Version != "" || !strings.Contains(err.Error(), "MLP projection minimum") {
				t.Fatalf("one below minimum: %s %v", got.Version, err)
			}
			if got, err := EstimateHFMemoryV1([]byte(raw), request(raw, floor)); err != nil || got.Model.IntermediateSize != 16 || got.Ranks[0].Estimate.WeightBytes != 2*floor {
				t.Fatalf("exact minimum: %+v %v", got, err)
			}
		})
	}
	for _, value := range []string{"0", "-1", "1.5", "null", `"16"`, "18446744073709551615"} {
		t.Run(value, func(t *testing.T) {
			raw := strings.Replace(config, `"intermediate_size":16`, `"intermediate_size":`+value, 1)
			if got, err := EstimateHFMemoryV1([]byte(raw), request(raw, floor)); err == nil || got.Version != "" {
				t.Fatalf("invalid intermediate size accepted: %s %v", got.Version, err)
			}
		})
	}
	legacy := strings.Replace(config, `,"intermediate_size":16`, "", 1)
	if _, err := EstimateHFMemoryV1([]byte(legacy), request(legacy, 400)); err != nil {
		t.Fatalf("legacy config without intermediate_size: %v", err)
	}
}
