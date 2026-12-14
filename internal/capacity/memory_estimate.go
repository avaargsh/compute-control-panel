package capacity

import (
	"errors"
	"math/big"
	"strings"
)

var ErrUnknownMemoryEstimate = errors.New("unsupported or incomplete memory estimate inputs")

// MemoryEstimateInput describes one rank, not an average over TP/PP ranks.
// ResidentParameters includes every resident expert, replicated embedding and
// other weight on this rank; it must not be inferred from active MoE parameters.
// ContextTokens includes prompt and generated tokens. Overhead is supplied by
// the caller for the exact runtime configuration (allocator, graph, workspace).
type MemoryEstimateInput struct {
	Architecture, AttentionLayout, WeightFormat, Runtime, RuntimeVersion, ModelRevision string
	TotalParameters, ResidentParameters, WeightOverheadBytes                            uint64
	AttentionHeads, KVHeads, HeadDimension, Layers, LocalLayers, TP, PP                 uint64
	ContextTokens, ConcurrentSequences, BlockTokens, KVBits                             uint64
	RuntimeOverheadBytes, MarginBPS                                                     uint64
}

// MemoryEstimate is analytical only, not observed memory, an admission decision
// or a signed benchmark. To size a replica evaluate every rank and use the max.
type MemoryEstimate struct {
	Version                                                        string
	WeightBytes, KVBytes, RuntimeBytes, MarginBytes, RequiredBytes uint64
}

// EstimateMemoryV1 models conventional attention with separate K/V tensors,
// explicit pipeline stage residency and even KV sharding or replication. MLA,
// hybrid attention, prefix sharing and other layouts require separate models.
func EstimateMemoryV1(in MemoryEstimateInput) (MemoryEstimate, error) {
	unknown := func() (MemoryEstimate, error) { return MemoryEstimate{}, ErrUnknownMemoryEstimate }
	if in.AttentionLayout != "full-kv" || (in.Architecture != "dense" && in.Architecture != "moe") || (in.Runtime != "vllm" && in.Runtime != "sglang") || strings.TrimSpace(in.RuntimeVersion) == "" || strings.TrimSpace(in.ModelRevision) == "" ||
		in.TotalParameters == 0 || in.ResidentParameters == 0 || in.ResidentParameters > in.TotalParameters ||
		in.AttentionHeads == 0 || in.KVHeads == 0 || in.HeadDimension == 0 || in.TP == 0 || in.PP == 0 || in.PP > in.Layers || in.LocalLayers == 0 || in.LocalLayers > in.Layers-in.PP+1 || (in.PP == 1 && in.LocalLayers != in.Layers) ||
		in.AttentionHeads%in.KVHeads != 0 || in.AttentionHeads%in.TP != 0 || in.ContextTokens == 0 || in.ConcurrentSequences == 0 || in.BlockTokens == 0 || (in.KVBits != 8 && in.KVBits != 16) || in.RuntimeOverheadBytes == 0 || in.MarginBPS == 0 || in.MarginBPS > 10000 {
		return unknown()
	}
	// V1 has no expert-parallel or weight-offload layout. Without TP or PP,
	// every model parameter must reside on the single rank, including all experts.
	if in.TP == 1 && in.PP == 1 && in.ResidentParameters != in.TotalParameters {
		return unknown()
	}
	var weightBits uint64
	switch in.WeightFormat {
	case "fp32":
		weightBits = 32
	case "fp16", "bf16":
		weightBits = 16
	case "int8":
		weightBits = 8
	case "awq-int4", "gptq-int4":
		weightBits = 4
	default:
		return unknown()
	}
	if weightBits < 16 && in.WeightOverheadBytes == 0 {
		return unknown()
	}
	var rankKVHeads uint64
	switch {
	case in.KVHeads%in.TP == 0:
		rankKVHeads = in.KVHeads / in.TP
	case in.TP%in.KVHeads == 0:
		rankKVHeads = 1
	default:
		return unknown()
	}
	// Use exact arithmetic and round allocations up before checking uint64.
	product := func(values ...uint64) *big.Int {
		n := big.NewInt(1)
		for _, value := range values {
			n.Mul(n, new(big.Int).SetUint64(value))
		}
		return n
	}
	ceil := func(n *big.Int, divisor uint64) *big.Int {
		d := new(big.Int).SetUint64(divisor)
		return new(big.Int).Quo(new(big.Int).Add(n, new(big.Int).Sub(d, big.NewInt(1))), d)
	}
	weight := ceil(product(in.ResidentParameters, weightBits), 8)
	weight.Add(weight, new(big.Int).SetUint64(in.WeightOverheadBytes))
	blocks := ceil(product(in.ContextTokens), in.BlockTokens)
	kv := ceil(blocks.Mul(blocks, product(in.BlockTokens, in.ConcurrentSequences, in.LocalLayers, rankKVHeads, in.HeadDimension, 2, in.KVBits)), 8)
	subtotal := new(big.Int).Add(weight, kv)
	subtotal.Add(subtotal, new(big.Int).SetUint64(in.RuntimeOverheadBytes))
	margin := ceil(new(big.Int).Mul(subtotal, product(in.MarginBPS)), 10000)
	total := new(big.Int).Add(subtotal, margin)
	if !total.IsUint64() {
		return unknown()
	}
	return MemoryEstimate{Version: "ccp/memory-estimate/v1", WeightBytes: weight.Uint64(), KVBytes: kv.Uint64(), RuntimeBytes: in.RuntimeOverheadBytes, MarginBytes: margin.Uint64(), RequiredBytes: total.Uint64()}, nil
}
