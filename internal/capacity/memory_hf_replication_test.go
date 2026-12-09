package capacity

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

// The declared total includes unique weights only. Replicated K/V projection
// heads increase the required resident parameter sum even if every rank
// independently satisfies the attention floor.
func TestHFMemoryReplicatedKVReplicaFloor(t *testing.T) {
	const raw = `{"model_type":"qwen2","architectures":["Qwen2ForCausalLM"],"hidden_size":8,"num_attention_heads":4,"num_key_value_heads":1,"num_hidden_layers":2,"max_position_embeddings":64,"dtype":"float16"}`
	for _, pp := range []uint64{1, 2} {
		t.Run(fmt.Sprintf("pp=%d", pp), func(t *testing.T) {
			req := HFMemoryRequest{ModelRevision: strings.Repeat("a", 40), ConfigSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(raw))), Runtime: "vllm", RuntimeVersion: "test", RuntimeConfigSHA256: strings.Repeat("b", 64), WeightLayoutSHA256: strings.Repeat("c", 64), WeightFormat: "fp16", TotalParameters: 400, TP: 2, PP: pp, ContextTokens: 4, ConcurrentSequences: 1, BlockTokens: 4, KVBits: 16, MarginBPS: 1000}
			for p := uint64(0); p < pp; p++ {
				for tp := uint64(0); tp < req.TP; tp++ {
					req.Ranks = append(req.Ranks, HFMemoryRank{TPRank: tp, PPRank: p, LocalLayers: 2 / pp, ResidentParameters: 200 / pp, RuntimeOverheadBytes: 100})
				}
			}
			if got, err := EstimateHFMemoryV1([]byte(raw), req); err == nil || got.Version != "" || !strings.Contains(err.Error(), "replicated KV") {
				t.Fatalf("missing replicated weights accepted: max bytes=%d err=%v", got.Replica.MaxRequiredBytes, err)
			}
			// 2 projections * hidden 8 * head dimension 2 * 1 extra KV head * 2 layers = 64.
			for i := range req.Ranks {
				req.Ranks[i].ResidentParameters += 32 / pp
			}
			got, err := EstimateHFMemoryV1([]byte(raw), req)
			if err != nil || got.Version == "" || got.Ranks[0].Estimate.WeightBytes != 464/pp {
				t.Fatalf("exact replica bound: %+v %v", got, err)
			}
			req.Ranks[0].ResidentParameters--
			if got, err := EstimateHFMemoryV1([]byte(raw), req); err == nil || got.Version != "" || !strings.Contains(err.Error(), "replicated KV") {
				t.Fatalf("one below replica bound accepted: %+v %v", got, err)
			}
		})
	}
}
