package capacity

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

const hfQwen2 = `{"architectures":["Qwen2ForCausalLM"],"model_type":"qwen2","hidden_size":3584,"num_attention_heads":28,"num_key_value_heads":4,"num_hidden_layers":28,"max_position_embeddings":32768,"torch_dtype":"bfloat16","sliding_window":32768,"use_sliding_window":false}`
const hfMoE = `{"architectures":["Qwen3MoeForCausalLM"],"model_type":"qwen3_moe","hidden_size":2048,"head_dim":128,"num_attention_heads":32,"num_key_value_heads":4,"num_hidden_layers":48,"max_position_embeddings":40960,"torch_dtype":"bfloat16","num_experts":128,"num_experts_per_tok":8,"sliding_window":null,"use_sliding_window":false}`

func hfRequest(raw string) HFMemoryRequest {
	return HFMemoryRequest{ModelRevision: strings.Repeat("a", 40), ConfigSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(raw))), Runtime: "vllm", RuntimeVersion: "0.10.0", RuntimeConfigSHA256: strings.Repeat("b", 64), WeightLayoutSHA256: strings.Repeat("c", 64), WeightFormat: "bf16", TotalParameters: 8_000_000_000, TP: 1, PP: 1, ContextTokens: 128, ConcurrentSequences: 2, BlockTokens: 16, KVBits: 16, MarginBPS: 1000, Ranks: []HFMemoryRank{{LocalLayers: 28, ResidentParameters: 8_000_000_000, RuntimeOverheadBytes: 100}}, CandidateBytes: []uint64{100, 64 << 30}}
}

func TestHFMemoryConfigAndReport(t *testing.T) {
	r := hfRequest(hfQwen2)
	got, err := EstimateHFMemoryV1([]byte(hfQwen2), r)
	if err != nil || got.Model.HeadDimension != 128 || got.Model.KVHeads != 4 || got.Model.WeightFormat != "bf16" || got.EvidenceStatus != "UNATTESTED" || got.Request.ConfigSHA256 != r.ConfigSHA256 || len(got.Ranks) != 1 || got.Ranks[0].Estimate.KVBytes != 14680064 || got.Candidates[0].FitsByBytes || !got.Candidates[1].FitsByBytes {
		t.Fatalf("report: %+v %v", got, err)
	}
	r = hfRequest(hfMoE)
	r.Ranks[0].LocalLayers = 48
	got, err = EstimateHFMemoryV1([]byte(hfMoE), r)
	if err != nil || got.Model.HeadDimension != 128 || got.Model.HiddenSize != 2048 || got.Model.Experts != 128 || got.Model.ActiveExperts != 8 || got.Model.Architecture != "moe" || got.Ranks[0].Estimate.WeightBytes != 16_000_000_000 {
		t.Fatalf("moe: %+v %v", got, err)
	}
}

func TestHFMemoryUnevenRanksAndQuantization(t *testing.T) {
	raw := strings.TrimSuffix(hfQwen2, "}") + `,"quantization_config":{"quant_method":"gptq","bits":4,"group_size":128}}`
	r := hfRequest(raw)
	r.WeightFormat = "gptq-int4"
	r.TP = 2
	r.PP = 2
	r.Ranks = []HFMemoryRank{{LocalLayers: 12, ResidentParameters: 1_500_000_000, WeightOverheadBytes: 40, RuntimeOverheadBytes: 100}, {TPRank: 1, LocalLayers: 12, ResidentParameters: 1_500_000_000, WeightOverheadBytes: 40, RuntimeOverheadBytes: 100}, {PPRank: 1, LocalLayers: 16, ResidentParameters: 2_500_000_000, WeightOverheadBytes: 60, RuntimeOverheadBytes: 200}, {TPRank: 1, PPRank: 1, LocalLayers: 16, ResidentParameters: 2_500_000_000, WeightOverheadBytes: 60, RuntimeOverheadBytes: 200}}
	got, err := EstimateHFMemoryV1([]byte(raw), r)
	if err != nil || got.Model.WeightFormat != "gptq-int4" || got.Ranks[2].Estimate.WeightBytes != 1_250_000_060 || got.Replica.MaxRequiredBytes != got.Ranks[2].Estimate.RequiredBytes || got.Ranks[0].Estimate.RequiredBytes >= got.Replica.MaxRequiredBytes {
		t.Fatalf("quantized uneven: %+v %v", got, err)
	}
	r.Ranks[0].WeightOverheadBytes = 0
	if _, err = EstimateHFMemoryV1([]byte(raw), r); err == nil {
		t.Fatal("accepted missing quantization overhead")
	}
}

func TestHFMemoryRejectsUnknownOrInconsistent(t *testing.T) {
	for name, raw := range map[string]string{
		"duplicate":       strings.TrimSuffix(hfQwen2, "}") + `,"hidden_size":1}`,
		"sliding":         strings.Replace(hfQwen2, `"use_sliding_window":false`, `"use_sliding_window":true`, 1),
		"hybrid":          strings.TrimSuffix(hfQwen2, "}") + `,"layer_types":["sliding_attention"]}`,
		"mla":             strings.TrimSuffix(hfQwen2, "}") + `,"kv_lora_rank":512}`,
		"custom":          strings.TrimSuffix(hfQwen2, "}") + `,"auto_map":{"AutoModel":"custom.Model"}}`,
		"unknown model":   strings.Replace(hfQwen2, `"model_type":"qwen2"`, `"model_type":"deepseek_v3"`, 1),
		"fractional":      strings.Replace(hfQwen2, `"hidden_size":3584`, `"hidden_size":1.5`, 1),
		"dtype conflict":  strings.TrimSuffix(hfQwen2, "}") + `,"dtype":"float16"}`,
		"unknown quant":   strings.TrimSuffix(hfQwen2, "}") + `,"quantization_config":{"quant_method":"fp8","bits":8}}`,
		"duplicate quant": strings.TrimSuffix(hfQwen2, "}") + `,"quantization_config":{"quant_method":"gptq","bits":4,"bits":8}}`,
		"missing kv":      strings.Replace(hfQwen2, `"num_key_value_heads":4,`, "", 1),
		"trailing":        hfQwen2 + ` {}`,
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := EstimateHFMemoryV1([]byte(raw), hfRequest(raw)); err == nil || got.Version != "" {
				t.Fatalf("accepted: %+v %v", got, err)
			}
		})
	}
	for name, change := range map[string]func(*HFMemoryRequest){
		"digest":             func(r *HFMemoryRequest) { r.ConfigSHA256 = strings.Repeat("0", 64) },
		"revision":           func(r *HFMemoryRequest) { r.ModelRevision = "main" },
		"runtime digest":     func(r *HFMemoryRequest) { r.RuntimeConfigSHA256 = "" },
		"layout digest":      func(r *HFMemoryRequest) { r.WeightLayoutSHA256 = "" },
		"runtime dtype":      func(r *HFMemoryRequest) { r.WeightFormat = "fp16" },
		"too much context":   func(r *HFMemoryRequest) { r.ContextTokens = 32769 },
		"overflow":           func(r *HFMemoryRequest) { r.ConcurrentSequences = ^uint64(0) },
		"missing rank":       func(r *HFMemoryRequest) { r.TP = 2 },
		"missing parameters": func(r *HFMemoryRequest) { r.TotalParameters = 0 },
		"zero capacity":      func(r *HFMemoryRequest) { r.CandidateBytes = []uint64{0} },
	} {
		t.Run(name, func(t *testing.T) {
			r := hfRequest(hfQwen2)
			change(&r)
			if got, err := EstimateHFMemoryV1([]byte(hfQwen2), r); err == nil || got.Version != "" {
				t.Fatalf("accepted: %+v %v", got, err)
			}
		})
	}
}

func TestHFMemorySupportedOtherGeometry(t *testing.T) {
	raw := strings.ReplaceAll(strings.ReplaceAll(hfQwen2, "Qwen2ForCausalLM", "LlamaForCausalLM"), `"model_type":"qwen2"`, `"model_type":"llama"`)
	raw = strings.Replace(raw, `,"sliding_window":32768,"use_sliding_window":false`, "", 1)
	raw = strings.Replace(raw, `"torch_dtype":"bfloat16"`, `"dtype":"float16"`, 1)
	req := hfRequest(raw)
	req.WeightFormat = "fp16"
	if got, err := EstimateHFMemoryV1([]byte(raw), req); err != nil || got.Model.WeightFormat != "fp16" || got.Model.HeadDimension != 128 {
		t.Fatalf("llama: %+v %v", got, err)
	}
	raw = strings.ReplaceAll(strings.ReplaceAll(hfQwen2, "Qwen2ForCausalLM", "Qwen3ForCausalLM"), `"model_type":"qwen2"`, `"model_type":"qwen3"`)
	raw = strings.TrimSuffix(raw, "}") + `,"head_dim":128,"quantization_config":{"quant_method":"awq","bits":4}}`
	req = hfRequest(raw)
	req.WeightFormat = "awq-int4"
	req.Ranks[0].WeightOverheadBytes = 40
	if got, err := EstimateHFMemoryV1([]byte(raw), req); err != nil || got.Ranks[0].Estimate.WeightBytes != 4_000_000_040 {
		t.Fatalf("qwen3 awq: %+v %v", got, err)
	}
	raw = strings.TrimSuffix(hfQwen2, "}") + `,"head_dim":64}`
	if _, err := EstimateHFMemoryV1([]byte(raw), hfRequest(raw)); err == nil {
		t.Fatal("qwen2 unsupported head override accepted")
	}
}

func TestHFMemoryCandidateExactByteBoundary(t *testing.T) {
	req := hfRequest(hfQwen2)
	got, err := EstimateHFMemoryV1([]byte(hfQwen2), req)
	if err != nil {
		t.Fatal(err)
	}
	peak := got.Replica.MaxRequiredBytes
	req.CandidateBytes = []uint64{peak - 1, peak, 64 << 30}
	got, err = EstimateHFMemoryV1([]byte(hfQwen2), req)
	if err != nil || got.Candidates[0].FitsByBytes || !got.Candidates[1].FitsByBytes || !got.Candidates[2].FitsByBytes {
		t.Fatalf("byte boundary: %+v %v", got, err)
	}
	req.CandidateBytes = []uint64{peak, peak}
	if _, err = EstimateHFMemoryV1([]byte(hfQwen2), req); err == nil {
		t.Fatal("duplicate candidate accepted")
	}
}

func TestHFMemoryRejectsImpossibleAttentionParameterCounts(t *testing.T) {
	r := hfRequest(hfQwen2)
	r.TotalParameters, r.Ranks[0].ResidentParameters = 1000, 1000
	if got, err := EstimateHFMemoryV1([]byte(hfQwen2), r); err == nil || got.Version != "" {
		t.Fatalf("impossible total accepted: %+v %v", got, err)
	}
	r = hfRequest(hfQwen2)
	r.TotalParameters = 8_000_000_000
	r.TP = 2
	r.Ranks = []HFMemoryRank{{LocalLayers: 28, ResidentParameters: 1, RuntimeOverheadBytes: 100}, {TPRank: 1, LocalLayers: 28, ResidentParameters: 8_000_000_000, RuntimeOverheadBytes: 100}}
	if got, err := EstimateHFMemoryV1([]byte(hfQwen2), r); err == nil || got.Version != "" {
		t.Fatalf("impossible rank accepted: %+v %v", got, err)
	}
}

func TestHFMemoryAttentionFloorBoundary(t *testing.T) {
	const floor = 822_083_584
	r := hfRequest(hfQwen2)
	r.TotalParameters, r.Ranks[0].ResidentParameters = floor, floor
	if got, err := EstimateHFMemoryV1([]byte(hfQwen2), r); err != nil || got.Ranks[0].Estimate.WeightBytes != 2*floor {
		t.Fatalf("minimum: %+v %v", got, err)
	}
	r.TotalParameters, r.Ranks[0].ResidentParameters = floor-1, floor-1
	if _, err := EstimateHFMemoryV1([]byte(hfQwen2), r); err == nil {
		t.Fatal("accepted one parameter below minimum")
	}
	// Qwen3 permits head_dim independent of hidden_size; use an enormous
	// explicit dimension to exercise exact arithmetic before uint64 conversion.
	raw := strings.Replace(hfMoE, `"head_dim":128`, `"head_dim":18446744073709551615`, 1)
	r = hfRequest(raw)
	r.TotalParameters, r.Ranks[0].ResidentParameters = ^uint64(0), ^uint64(0)
	r.Ranks[0].LocalLayers = 48
	if _, err := EstimateHFMemoryV1([]byte(raw), r); err == nil || !strings.Contains(err.Error(), "total parameters below") {
		t.Fatalf("overflow floor: %v", err)
	}
}

func TestHFMemoryReplicatedKVRankFloor(t *testing.T) {
	// Qwen3 geometry: 32 query heads, 4 KV heads, TP=8. Each rank
	// must retain 4 query heads and one replicated KV head per layer.
	r := hfRequest(hfMoE)
	r.TP = 8
	r.Ranks = nil
	const rankFloor = 125_829_120
	for i := uint64(0); i < r.TP; i++ {
		r.Ranks = append(r.Ranks, HFMemoryRank{TPRank: i, LocalLayers: 48, ResidentParameters: 1_000_000_000, RuntimeOverheadBytes: 100})
	}
	r.Ranks[0].ResidentParameters = rankFloor
	// Account for four extra K/V projection heads across all 48 layers.
	r.Ranks[1].ResidentParameters = 2_000_000_000 - rankFloor + 100_663_296
	if _, err := EstimateHFMemoryV1([]byte(hfMoE), r); err != nil {
		t.Fatalf("replicated KV boundary: %v", err)
	}
	r.Ranks[0].ResidentParameters--
	r.Ranks[1].ResidentParameters++
	if _, err := EstimateHFMemoryV1([]byte(hfMoE), r); err == nil || !strings.Contains(err.Error(), "rank parameters below") {
		t.Fatalf("replicated KV floor: %v", err)
	}
}
