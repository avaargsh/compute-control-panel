package capacity

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode"
)

// MaxWeightShards bounds the number of files opened by inventory callers.
const MaxWeightShards = 128

// ValidWeightIndexDigest checks the exact bounded index bytes against the pin.
func ValidWeightIndexDigest(index []byte, digest string) bool {
	return len(index) > 0 && len(index) <= MaxHFConfigBytes && fmt.Sprintf("%x", sha256.Sum256(index)) == digest
}

func validWeightShardName(file string) bool {
	return len(file) > len(".safetensors") && strings.HasSuffix(file, ".safetensors") && strings.TrimSpace(file) == file && !strings.ContainsAny(file, "/\\:") && strings.IndexFunc(file, unicode.IsControl) < 0
}

// ValidWeightShardPin checks basename and digest syntax before opening a file.
func ValidWeightShardPin(name, digest string) bool {
	return validWeightShardName(name) && hfHex(digest, 32)
}

// ShardedWeightExpectation binds caller-declared model identity and independent
// index pin to the expected stored parameter count. It does not authenticate
// the revision or prove that the checkpoint contains every required weight.
type ShardedWeightExpectation struct {
	ModelRevision, IndexSHA256, WeightFormat string
	TotalParameters                          uint64
}

// WeightShard is an already opened file with an independently supplied header
// pin and optional full-file pin. The verifier never opens paths.
type WeightShard struct {
	Reader        io.ReaderAt
	Size          int64
	HeaderSHA256  string
	ContentSHA256 string
}

type WeightShardReport struct {
	Name      string
	Inventory WeightInventory
}

type ShardedWeightInventory struct {
	Version, EvidenceStatus, ModelRevision, IndexSHA256, WeightFormat string
	TensorCount, Parameters, PayloadBytes                             uint64
	Shards                                                            []WeightShardReport
}

// VerifyShardedWeightInventoryV1 verifies one pinned Hugging Face weight index
// against every supplied unquantized Safetensors header. Exact tensor ownership
// is required in both directions. Full-file pins must cover every shard or none;
// all supplied content pins are checked against the same bytes as the headers.
func VerifyShardedWeightInventoryV1(index []byte, expected ShardedWeightExpectation, shards map[string]WeightShard) (ShardedWeightInventory, error) {
	fail := func(reason string) (ShardedWeightInventory, error) { return ShardedWeightInventory{}, hfError(reason) }
	if !ValidWeightIndexDigest(index, expected.IndexSHA256) || !hfHex(expected.ModelRevision, 20) || expected.TotalParameters == 0 || len(shards) == 0 || len(shards) > MaxWeightShards {
		return fail("invalid sharded inventory expectation")
	}
	fields, err := hfObject(index)
	if err != nil {
		return ShardedWeightInventory{}, err
	}
	if len(fields) != 2 {
		return fail("unsupported weight index fields")
	}
	metadata, err := hfObject(fields["metadata"])
	if err != nil {
		return ShardedWeightInventory{}, err
	}
	var payload uint64
	if !hfRead(metadata, "total_size", &payload) || payload == 0 {
		return fail("missing or invalid index total_size")
	}
	mapping, err := hfObject(fields["weight_map"])
	if err != nil || len(mapping) == 0 {
		return fail("invalid weight_map")
	}
	remaining := make(map[string]string, len(mapping))
	files := make(map[string]bool)
	for tensor, raw := range mapping {
		var file string
		if tensor == "" || tensor == "__metadata__" || json.Unmarshal(raw, &file) != nil || !validWeightShardName(file) {
			return fail("invalid tensor or shard filename")
		}
		remaining[tensor] = file
		files[file] = true
	}
	if len(files) != len(shards) {
		return fail("shard set does not match index")
	}
	names := make([]string, 0, len(files))
	for name := range files {
		if _, ok := shards[name]; !ok {
			return fail("missing indexed shard")
		}
		names = append(names, name)
	}
	contentPins := 0
	for _, shard := range shards {
		if shard.ContentSHA256 != "" {
			if !hfHex(shard.ContentSHA256, 32) {
				return fail("invalid shard content pin")
			}
			contentPins++
		}
	}
	if contentPins != 0 && contentPins != len(shards) {
		return fail("partial shard content pins")
	}
	sort.Strings(names)
	out := ShardedWeightInventory{Version: "ccp/sharded-weight-inventory/v1", EvidenceStatus: "HEADER_ONLY", ModelRevision: expected.ModelRevision, IndexSHA256: expected.IndexSHA256, WeightFormat: expected.WeightFormat}
	for _, name := range names {
		shard := shards[name]
		visit := func(tensor string) bool {
			if remaining[tensor] != name {
				return false
			}
			delete(remaining, tensor)
			return true
		}
		var inventory WeightInventory
		if contentPins == 0 {
			inventory, err = inspectWeightInventoryV1(shard.Reader, shard.Size, shard.HeaderSHA256, expected.WeightFormat, visit)
		} else {
			inventory, err = inspectWeightContentV1(shard.Reader, shard.Size, shard.HeaderSHA256, shard.ContentSHA256, expected.WeightFormat, 0, visit)
		}
		if err != nil {
			return ShardedWeightInventory{}, err
		}
		if inventory.Parameters > expected.TotalParameters-out.Parameters || inventory.PayloadBytes > payload-out.PayloadBytes {
			return fail("aggregate parameter or byte count exceeds expectation")
		}
		out.Parameters += inventory.Parameters
		out.PayloadBytes += inventory.PayloadBytes
		out.TensorCount += inventory.TensorCount
		out.Shards = append(out.Shards, WeightShardReport{Name: name, Inventory: inventory})
	}
	if len(remaining) != 0 || out.Parameters != expected.TotalParameters || out.PayloadBytes != payload {
		return fail("incomplete tensor coverage or aggregate mismatch")
	}
	if contentPins != 0 {
		out.EvidenceStatus = "CONTENT_DIGEST_MATCH"
	}
	return out, nil
}
