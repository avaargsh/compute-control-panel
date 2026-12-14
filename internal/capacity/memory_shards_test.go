package capacity

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

const shardIndex = `{"metadata":{"total_size":14},"weight_map":{"a":"a.safetensors","b":"b.safetensors"}}`

func shardInputs(index string) (ShardedWeightExpectation, map[string]WeightShard) {
	a, ad := testWeightFile(`{"a":{"dtype":"F16","shape":[2,3],"data_offsets":[0,12]}}`, 12)
	b, bd := testWeightFile(`{"b":{"dtype":"F16","shape":[],"data_offsets":[0,2]}}`, 2)
	return ShardedWeightExpectation{ModelRevision: strings.Repeat("a", 40), IndexSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(index))), WeightFormat: "fp16", TotalParameters: 7}, map[string]WeightShard{
		"a.safetensors": {Reader: bytes.NewReader(a), Size: int64(len(a)), HeaderSHA256: ad},
		"b.safetensors": {Reader: bytes.NewReader(b), Size: int64(len(b)), HeaderSHA256: bd},
	}
}

func TestShardedWeightInventory(t *testing.T) {
	expected, shards := shardInputs(shardIndex)
	got, err := VerifyShardedWeightInventoryV1([]byte(shardIndex), expected, shards)
	if err != nil || got.EvidenceStatus != "HEADER_ONLY" || got.ModelRevision != expected.ModelRevision || got.IndexSHA256 != expected.IndexSHA256 || got.Parameters != 7 || got.PayloadBytes != 14 || got.TensorCount != 2 || len(got.Shards) != 2 || got.Shards[0].Name != "a.safetensors" || got.Shards[1].Name != "b.safetensors" || got.Shards[0].Inventory.Parameters != 6 {
		t.Fatalf("inventory: %+v %v", got, err)
	}
}

func TestShardedWeightInventoryRejectsMismatch(t *testing.T) {
	for name, mutate := range map[string]func(*ShardedWeightExpectation, map[string]WeightShard){
		"missing shard": func(e *ShardedWeightExpectation, s map[string]WeightShard) { delete(s, "b.safetensors") },
		"extra shard":   func(e *ShardedWeightExpectation, s map[string]WeightShard) { s["c.safetensors"] = s["a.safetensors"] },
		"swapped shards": func(e *ShardedWeightExpectation, s map[string]WeightShard) {
			s["a.safetensors"], s["b.safetensors"] = s["b.safetensors"], s["a.safetensors"]
		},
		"duplicate tensor": func(e *ShardedWeightExpectation, s map[string]WeightShard) { s["b.safetensors"] = s["a.safetensors"] },
		"index pin":        func(e *ShardedWeightExpectation, s map[string]WeightShard) { e.IndexSHA256 = strings.Repeat("0", 64) },
		"shard pin": func(e *ShardedWeightExpectation, s map[string]WeightShard) {
			b := s["b.safetensors"]
			b.HeaderSHA256 = strings.Repeat("0", 64)
			s["b.safetensors"] = b
		},
		"parameter count":     func(e *ShardedWeightExpectation, s map[string]WeightShard) { e.TotalParameters-- },
		"revision":            func(e *ShardedWeightExpectation, s map[string]WeightShard) { e.ModelRevision = "main" },
		"packed quantization": func(e *ShardedWeightExpectation, s map[string]WeightShard) { e.WeightFormat = "gptq-int4" },
	} {
		t.Run(name, func(t *testing.T) {
			e, s := shardInputs(shardIndex)
			mutate(&e, s)
			if got, err := VerifyShardedWeightInventoryV1([]byte(shardIndex), e, s); err == nil || got.Version != "" || got.Shards != nil {
				t.Fatalf("accepted: %+v %v", got, err)
			}
		})
	}
}

func TestShardedWeightInventoryRejectsInvalidIndex(t *testing.T) {
	for name, raw := range map[string]string{
		"duplicate tensor":         `{"metadata":{"total_size":14},"weight_map":{"a":"a.safetensors","a":"b.safetensors"}}`,
		"duplicate size":           `{"metadata":{"total_size":14,"total_size":14},"weight_map":{"a":"a.safetensors","b":"b.safetensors"}}`,
		"wrong size":               strings.Replace(shardIndex, `"total_size":14`, `"total_size":12`, 1),
		"missing tensor":           strings.Replace(shardIndex, `"b":"b.safetensors"`, `"c":"b.safetensors"`, 1),
		"missing from header":      strings.Replace(shardIndex, `"b":"b.safetensors"`, `"b":"b.safetensors","c":"b.safetensors"`, 1),
		"path instead of filename": strings.Replace(shardIndex, `"a.safetensors"`, `"dir/a.safetensors"`, 1),
		"null shard":               strings.Replace(shardIndex, `"a.safetensors"`, `null`, 1),
		"trailing data":            shardIndex + `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			e, s := shardInputs(raw)
			if got, err := VerifyShardedWeightInventoryV1([]byte(raw), e, s); err == nil || got.Version != "" || got.Shards != nil {
				t.Fatalf("accepted: %+v %v", got, err)
			}
		})
	}
}
