package capacity

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"strings"
	"unicode/utf8"
)

const MaxHFConfigBytes = 1 << 20

// HFMemoryRank is explicit caller-supplied residency, not an even TP/PP split.
type HFMemoryRank struct {
	TPRank, PPRank, LocalLayers, ResidentParameters, WeightOverheadBytes, RuntimeOverheadBytes uint64
}

// HFMemoryRequest pins model config bytes and records caller-declared runtime
// and weight-layout digests. The latter two digests are not authenticated here.
// TotalParameters counts unique model weights, including inactive MoE experts.
// Rank residency must include additional locally replicated K/V projections.
// WeightFormat must match the actual deployed representation. WeightOverheadBytes
// includes quantization metadata, padding and all higher-precision weight bytes
// beyond the nominal bits-per-parameter calculation. CandidateBytes are per-device
// usable byte budgets supplied by the caller, not discovered capacity.
type HFMemoryRequest struct {
	ModelRevision, ConfigSHA256, Runtime, RuntimeVersion, RuntimeConfigSHA256, WeightLayoutSHA256, WeightFormat string
	TotalParameters, TP, PP, ContextTokens, ConcurrentSequences, BlockTokens, KVBits, MarginBPS                 uint64
	Ranks                                                                                                       []HFMemoryRank
	CandidateBytes                                                                                              []uint64
}

type HFModelGeometry struct {
	ModelType, Architecture, AttentionLayout, DType, WeightFormat                                  string
	HiddenSize, AttentionHeads, KVHeads, HeadDimension, Layers, MaxContext, Experts, ActiveExperts uint64
	IntermediateSize                                                                               uint64 `json:",omitempty"`
}

type HFMemoryRankReport struct {
	TPRank, PPRank uint64
	Estimate       MemoryEstimate
}

type HFMemoryCandidate struct {
	CapacityBytes uint64
	FitsByBytes   bool
}

// HFMemoryReport is analytical, not an attested capacity or admission result.
// Request binds all inputs, with explicit unknowns that no calculation resolves.
type HFMemoryReport struct {
	Version, EvidenceStatus string
	Request                 HFMemoryRequest
	Model                   HFModelGeometry
	Ranks                   []HFMemoryRankReport
	Replica                 ReplicaMemoryEstimate
	Candidates              []HFMemoryCandidate
	Unknowns                []string
	WeightInventory         *WeightInventory        `json:",omitempty"`
	ShardedWeightInventory  *ShardedWeightInventory `json:",omitempty"`
}

func hfError(reason string) error { return fmt.Errorf("%w: %s", ErrUnknownMemoryEstimate, reason) }

func hfHex(s string, n int) bool {
	if len(s) != 2*n {
		return false
	}
	b, e := hex.DecodeString(s)
	return e == nil && len(b) == n && hex.EncodeToString(b) == s
}

// hfObject preserves exact field names and rejects duplicate keys at the
// interpreted object boundary (top-level config and quantization_config).
func hfObject(raw []byte) (map[string]json.RawMessage, error) {
	if len(raw) == 0 || len(raw) > MaxHFConfigBytes || !utf8.Valid(raw) {
		return nil, hfError("invalid config size or encoding")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	start, e := d.Token()
	if e != nil || start != json.Delim('{') {
		return nil, hfError("expected config object")
	}
	out := map[string]json.RawMessage{}
	for d.More() {
		k, e := d.Token()
		name, ok := k.(string)
		if e != nil || !ok {
			return nil, hfError("invalid config key")
		}
		if _, ok := out[name]; ok {
			return nil, hfError("duplicate config key")
		}
		var v json.RawMessage
		if d.Decode(&v) != nil {
			return nil, hfError("invalid config value")
		}
		out[name] = v
	}
	end, e := d.Token()
	if e != nil || end != json.Delim('}') {
		return nil, hfError("invalid config object")
	}
	if _, e = d.Token(); e != io.EOF {
		return nil, hfError("trailing config data")
	}
	return out, nil
}

func hfPresent(m map[string]json.RawMessage, k string) bool {
	return len(m[k]) > 0 && !bytes.Equal(m[k], []byte("null"))
}
func hfRead(m map[string]json.RawMessage, k string, dst any) bool {
	return hfPresent(m, k) && json.Unmarshal(m[k], dst) == nil
}

func hfGeometry(raw []byte) (HFModelGeometry, error) {
	fail := func(s string) (HFModelGeometry, error) { return HFModelGeometry{}, hfError(s) }
	m, e := hfObject(raw)
	if e != nil {
		return HFModelGeometry{}, e
	}
	var g HFModelGeometry
	var arch []string
	if !hfRead(m, "model_type", &g.ModelType) || !hfRead(m, "architectures", &arch) || len(arch) != 1 {
		return fail("missing model architecture")
	}
	names := map[string]string{"llama": "LlamaForCausalLM", "qwen2": "Qwen2ForCausalLM", "qwen3": "Qwen3ForCausalLM", "qwen3_moe": "Qwen3MoeForCausalLM"}
	if names[g.ModelType] == "" || names[g.ModelType] != arch[0] {
		return fail("unsupported model architecture")
	}
	g.AttentionLayout = "full-kv"
	g.Architecture = "dense"
	if g.ModelType == "qwen3_moe" {
		g.Architecture = "moe"
	}
	for _, k := range []string{"auto_map", "text_config", "vision_config", "layer_types", "attention_type", "attention_types", "attn_config", "attention_pattern", "sliding_window_pattern", "kv_lora_rank", "q_lora_rank", "qk_nope_head_dim", "qk_rope_head_dim", "v_head_dim", "linear_attention", "hybrid_attention"} {
		if hfPresent(m, k) {
			return fail("unsupported attention or custom layout: " + k)
		}
	}
	for _, k := range []string{"is_encoder_decoder", "use_sliding_window"} {
		if hfPresent(m, k) {
			var v bool
			if !hfRead(m, k, &v) || v {
				return fail("unsupported layout: " + k)
			}
		}
	}
	if hfPresent(m, "sliding_window") {
		var window uint64
		var enabled bool
		if !hfRead(m, "sliding_window", &window) || !strings.HasPrefix(g.ModelType, "qwen") || !hfRead(m, "use_sliding_window", &enabled) || enabled {
			return fail("sliding window not explicitly disabled")
		}
	}
	if hfPresent(m, "use_cache") {
		var v bool
		if !hfRead(m, "use_cache", &v) || !v {
			return fail("KV cache disabled or invalid")
		}
	}
	for _, field := range []struct {
		key string
		dst *uint64
	}{{"hidden_size", &g.HiddenSize}, {"num_attention_heads", &g.AttentionHeads}, {"num_key_value_heads", &g.KVHeads}, {"num_hidden_layers", &g.Layers}, {"max_position_embeddings", &g.MaxContext}} {
		if !hfRead(m, field.key, field.dst) || *field.dst == 0 {
			return fail("missing or invalid geometry: " + field.key)
		}
	}
	if hfPresent(m, "head_dim") {
		if !hfRead(m, "head_dim", &g.HeadDimension) || g.HeadDimension == 0 {
			return fail("invalid head_dim")
		}
	} else {
		if strings.HasPrefix(g.ModelType, "qwen3") || g.HiddenSize%g.AttentionHeads != 0 {
			return fail("explicit head_dim required")
		}
		g.HeadDimension = g.HiddenSize / g.AttentionHeads
	}
	if g.ModelType == "qwen2" && (g.HiddenSize%g.AttentionHeads != 0 || g.HeadDimension != g.HiddenSize/g.AttentionHeads) {
		return fail("unsupported qwen2 head_dim override")
	}
	if g.AttentionHeads%g.KVHeads != 0 {
		return fail("invalid KV head grouping")
	}
	if g.Architecture == "moe" {
		if !hfRead(m, "num_experts", &g.Experts) || !hfRead(m, "num_experts_per_tok", &g.ActiveExperts) || g.ActiveExperts == 0 || g.ActiveExperts > g.Experts {
			return fail("invalid MoE expert counts")
		}
	} else {
		for _, k := range []string{"num_experts", "num_experts_per_tok", "num_local_experts"} {
			if hfPresent(m, k) {
				return fail("unexpected expert layout")
			}
		}
	}
	// Conventional dense Llama/Qwen MLPs have gate, up and down projections.
	// Legacy configs that omit intermediate_size remain analytical only.
	if g.Architecture == "dense" {
		if _, present := m["intermediate_size"]; present && (!hfRead(m, "intermediate_size", &g.IntermediateSize) || g.IntermediateSize == 0) {
			return fail("invalid dense intermediate_size")
		}
	}
	var old, new string
	if hfPresent(m, "torch_dtype") && !hfRead(m, "torch_dtype", &old) || hfPresent(m, "dtype") && !hfRead(m, "dtype", &new) || old != "" && new != "" && old != new {
		return fail("invalid or conflicting dtype")
	}
	g.DType = old
	if new != "" {
		g.DType = new
	}
	g.WeightFormat = map[string]string{"float16": "fp16", "bfloat16": "bf16", "float32": "fp32"}[g.DType]
	if g.WeightFormat == "" {
		return fail("unsupported dtype")
	}
	if hfPresent(m, "quantization_config") {
		q, e := hfObject(m["quantization_config"])
		if e != nil {
			return HFModelGeometry{}, e
		}
		var method string
		var bits uint64
		if !hfRead(q, "quant_method", &method) || !hfRead(q, "bits", &bits) || bits != 4 || (method != "gptq" && method != "awq") {
			return fail("unsupported quantization")
		}
		g.WeightFormat = method + "-int4"
	}
	return g, nil
}

// hfAttentionFloor counts only Q, K, V and output projection weights for
// the supported conventional decoder layouts. It omits MLPs, experts,
// embeddings, biases and norms; passing this check does not prove residency.
func hfAttentionFloor(g HFModelGeometry, layers, queryHeads, kvHeads uint64) *big.Int {
	n := new(big.Int).Add(new(big.Int).SetUint64(queryHeads), new(big.Int).SetUint64(kvHeads))
	for _, v := range []uint64{2, g.HiddenSize, g.HeadDimension, layers} {
		n.Mul(n, new(big.Int).SetUint64(v))
	}
	return n
}

// EstimateHFMemoryV1 converts only supported full-KV Hugging Face decoder
// geometry, then delegates all byte arithmetic to the existing V1 estimators.
func EstimateHFMemoryV1(raw []byte, req HFMemoryRequest) (HFMemoryReport, error) {
	fail := func(s string) (HFMemoryReport, error) { return HFMemoryReport{}, hfError(s) }
	if len(raw) == 0 || len(raw) > MaxHFConfigBytes || !hfHex(req.ModelRevision, 20) || !hfHex(req.ConfigSHA256, 32) || !hfHex(req.RuntimeConfigSHA256, 32) || !hfHex(req.WeightLayoutSHA256, 32) || fmt.Sprintf("%x", sha256.Sum256(raw)) != req.ConfigSHA256 {
		return fail("invalid revision or config/evidence digest")
	}
	g, e := hfGeometry(raw)
	if e != nil {
		return HFMemoryReport{}, e
	}
	if req.WeightFormat != g.WeightFormat || req.ContextTokens > g.MaxContext || len(req.Ranks) == 0 || len(req.Ranks) > 1024 || len(req.CandidateBytes) > 64 {
		return fail("incompatible representation, context or rank/candidate count")
	}
	if hfAttentionFloor(g, g.Layers, g.AttentionHeads, g.KVHeads).Cmp(new(big.Int).SetUint64(req.TotalParameters)) > 0 {
		return fail("total parameters below attention projection minimum")
	}
	if g.IntermediateSize != 0 {
		minimum := hfAttentionFloor(g, g.Layers, g.AttentionHeads, g.KVHeads)
		mlp := big.NewInt(3)
		for _, v := range []uint64{g.HiddenSize, g.IntermediateSize, g.Layers} {
			mlp.Mul(mlp, new(big.Int).SetUint64(v))
		}
		minimum.Add(minimum, mlp)
		if minimum.Cmp(new(big.Int).SetUint64(req.TotalParameters)) > 0 {
			return fail("total parameters below attention and MLP projection minimum")
		}
	}
	if req.TP == 0 || g.AttentionHeads%req.TP != 0 {
		return fail("unsupported attention head sharding")
	}
	var rankKVHeads uint64
	switch {
	case g.KVHeads%req.TP == 0:
		rankKVHeads = g.KVHeads / req.TP
	case req.TP%g.KVHeads == 0:
		rankKVHeads = 1
	default:
		return fail("unsupported KV head sharding")
	}
	inputs := make([]MemoryRankInput, 0, len(req.Ranks))
	for _, r := range req.Ranks {
		if hfAttentionFloor(g, r.LocalLayers, g.AttentionHeads/req.TP, rankKVHeads).Cmp(new(big.Int).SetUint64(r.ResidentParameters)) > 0 {
			return fail("rank parameters below attention projection minimum")
		}
		in := MemoryEstimateInput{Architecture: g.Architecture, AttentionLayout: g.AttentionLayout, WeightFormat: req.WeightFormat, Runtime: req.Runtime, RuntimeVersion: req.RuntimeVersion, ModelRevision: req.ModelRevision, TotalParameters: req.TotalParameters, ResidentParameters: r.ResidentParameters, WeightOverheadBytes: r.WeightOverheadBytes, AttentionHeads: g.AttentionHeads, KVHeads: g.KVHeads, HeadDimension: g.HeadDimension, Layers: g.Layers, LocalLayers: r.LocalLayers, TP: req.TP, PP: req.PP, ContextTokens: req.ContextTokens, ConcurrentSequences: req.ConcurrentSequences, BlockTokens: req.BlockTokens, KVBits: req.KVBits, RuntimeOverheadBytes: r.RuntimeOverheadBytes, MarginBPS: req.MarginBPS}
		inputs = append(inputs, MemoryRankInput{TPRank: r.TPRank, PPRank: r.PPRank, Input: in})
	}
	replica, e := EstimateReplicaMemoryV1(inputs)
	if e != nil {
		return fail("invalid or incomplete rank layout or memory inputs")
	}
	// The full-KV V1 layout assumes locally resident K/V projection weights.
	// When TP exceeds the KV head count, the rank-local floor includes one
	// KV head per rank. The aggregate must also cover the additional copies
	// beyond the unique model parameters, not just the unreplicated total.
	if req.TP > g.KVHeads {
		minimum := hfAttentionFloor(g, g.Layers, 0, req.TP-g.KVHeads)
		minimum.Add(minimum, new(big.Int).SetUint64(req.TotalParameters))
		resident := new(big.Int)
		for _, r := range req.Ranks {
			resident.Add(resident, new(big.Int).SetUint64(r.ResidentParameters))
		}
		if resident.Cmp(minimum) < 0 {
			return fail("replica parameters below replicated KV projection minimum")
		}
	}
	req.Ranks = append([]HFMemoryRank(nil), req.Ranks...)
	req.CandidateBytes = append([]uint64(nil), req.CandidateBytes...)
	out := HFMemoryReport{Version: "ccp/hf-memory-report/v1", EvidenceStatus: "UNATTESTED", Request: req, Model: g, Replica: replica, Unknowns: []string{"runtime and weight layout digests are caller declarations, not authenticated", "actual tensor residency, KV layout and peak device memory are unverified", "candidate bytes do not establish device availability, compatibility or admission"}}
	for _, r := range inputs {
		est, e := EstimateMemoryV1(r.Input)
		if e != nil {
			return fail("rank estimate failed")
		}
		out.Ranks = append(out.Ranks, HFMemoryRankReport{TPRank: r.TPRank, PPRank: r.PPRank, Estimate: est})
	}
	seen := map[uint64]bool{}
	for _, n := range req.CandidateBytes {
		if n == 0 || seen[n] {
			return fail("invalid or duplicate candidate capacity")
		}
		seen[n] = true
		out.Candidates = append(out.Candidates, HFMemoryCandidate{CapacityBytes: n, FitsByBytes: replica.MaxRequiredBytes <= n})
	}
	return out, nil
}
