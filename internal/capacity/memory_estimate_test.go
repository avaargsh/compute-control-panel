package capacity

import "testing"

func memoryInput() MemoryEstimateInput {
	return MemoryEstimateInput{Architecture: "dense", AttentionLayout: "full-kv", WeightFormat: "bf16", Runtime: "vllm", RuntimeVersion: "0.10.0", ModelRevision: "revision-a", TotalParameters: 1000, ResidentParameters: 500, AttentionHeads: 8, KVHeads: 2, HeadDimension: 4, Layers: 4, LocalLayers: 2, TP: 2, PP: 2, ContextTokens: 5, ConcurrentSequences: 2, BlockTokens: 4, KVBits: 16, RuntimeOverheadBytes: 100, MarginBPS: 1000}
}

func TestMemoryEstimateGQAAndBlockRounding(t *testing.T) {
	got, err := EstimateMemoryV1(memoryInput())
	if err != nil || got.Version != "ccp/memory-estimate/v1" || got.WeightBytes != 1000 || got.KVBytes != 512 || got.MarginBytes != 162 || got.RequiredBytes != 1774 {
		t.Fatalf("estimate: %+v, %v", got, err)
	}
}

func TestMemoryEstimateReplicatedKVAndMoE(t *testing.T) {
	in := memoryInput()
	in.Architecture, in.WeightFormat, in.TP = "moe", "awq-int4", 4
	in.ResidentParameters, in.WeightOverheadBytes = 501, 50
	got, err := EstimateMemoryV1(in)
	if err != nil || got.WeightBytes != 301 || got.KVBytes != 512 || got.RequiredBytes != 1005 {
		t.Fatalf("estimate: %+v, %v", got, err)
	}
}

func TestMemoryEstimateRejectsUnprovenLayout(t *testing.T) {
	for name, mutate := range map[string]func(*MemoryEstimateInput){
		"unsupported attention layout": func(in *MemoryEstimateInput) { in.AttentionLayout = "mla" },
		"missing rank weights":         func(in *MemoryEstimateInput) { in.ResidentParameters = 0 },
		"missing quant overhead":       func(in *MemoryEstimateInput) { in.WeightFormat = "gptq-int4" },
		"unsupported KV sharding":      func(in *MemoryEstimateInput) { in.AttentionHeads, in.KVHeads, in.TP = 12, 3, 4 },
		"missing runtime overhead":     func(in *MemoryEstimateInput) { in.RuntimeOverheadBytes = 0 },
		"invalid pipeline stage":       func(in *MemoryEstimateInput) { in.LocalLayers = 4 },
		"overflow":                     func(in *MemoryEstimateInput) { in.ContextTokens = ^uint64(0) },
	} {
		t.Run(name, func(t *testing.T) {
			in := memoryInput()
			mutate(&in)
			if got, err := EstimateMemoryV1(in); err == nil || got != (MemoryEstimate{}) {
				t.Fatalf("accepted: %+v, %v", got, err)
			}
		})
	}
}

func TestMemoryEstimateSingleRankRequiresAllWeights(t *testing.T) {
	for _, architecture := range []string{"dense", "moe"} {
		t.Run(architecture, func(t *testing.T) {
			in := memoryInput()
			in.Architecture = architecture
			in.TP, in.PP, in.LocalLayers = 1, 1, in.Layers
			if got, err := EstimateMemoryV1(in); err == nil || got != (MemoryEstimate{}) {
				t.Fatalf("accepted incomplete single-rank residency: %+v, %v", got, err)
			}
			in.ResidentParameters = in.TotalParameters
			got, err := EstimateMemoryV1(in)
			if err != nil || got.WeightBytes != 2000 || got.KVBytes != 2048 || got.RequiredBytes != 4563 {
				t.Fatalf("complete single-rank estimate: %+v, %v", got, err)
			}
		})
	}
}
