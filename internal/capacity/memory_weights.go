package capacity

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"sort"
)

// WeightInventory describes only the metadata of one complete, unquantized
// Safetensors file. Payload content, model identity and runtime residency are
// not authenticated. Packed quantization is unsupported.
type WeightInventory struct {
	Version, EvidenceStatus, HeaderSHA256, WeightFormat string
	TensorCount, Parameters, PayloadBytes               uint64
}

// VerifyWeightInventoryV1 reads only a bounded header and checks its pinned
// digest, tensor shapes, dtype, exact contiguous offsets and declared file size.
// The expected header digest must come from an independent source. This is a
// necessary stored-weight consistency check, not proof of checkpoint completeness.
func VerifyWeightInventoryV1(r io.ReaderAt, size int64, digest, format string, expectedParameters uint64) (WeightInventory, error) {
	if expectedParameters == 0 {
		return WeightInventory{}, hfError("unsupported weight inventory input")
	}
	inventory, err := inspectWeightInventoryV1(r, size, digest, format, nil)
	if err != nil {
		return WeightInventory{}, err
	}
	if inventory.Parameters != expectedParameters {
		return WeightInventory{}, hfError("weight inventory size or parameter mismatch")
	}
	return inventory, nil
}

// inspectWeightInventoryV1 shares the single-file parser with the sharded
// inventory verifier. visit, when supplied, checks tensor ownership.
func inspectWeightInventoryV1(r io.ReaderAt, size int64, digest, format string, visit func(string) bool) (WeightInventory, error) {
	fail := func(reason string) (WeightInventory, error) { return WeightInventory{}, hfError(reason) }
	dtype := map[string]string{"fp16": "F16", "bf16": "BF16", "fp32": "F32"}[format]
	if r == nil || size < 8 || !hfHex(digest, 32) || dtype == "" {
		return fail("unsupported weight inventory input")
	}
	width := uint64(2)
	if format == "fp32" {
		width = 4
	}
	var prefix [8]byte
	if n, err := r.ReadAt(prefix[:], 0); err != nil || n != 8 {
		return fail("invalid weight header length")
	}
	length := binary.LittleEndian.Uint64(prefix[:])
	if length == 0 || length > MaxHFConfigBytes || length > uint64(size-8) {
		return fail("invalid weight header length")
	}
	header := make([]byte, int(length))
	if n, err := r.ReadAt(header, 8); err != nil || n != len(header) || fmt.Sprintf("%x", sha256.Sum256(header)) != digest {
		return fail("weight header digest mismatch or unreadable header")
	}
	fields, err := hfObject(header)
	if err != nil {
		return WeightInventory{}, err
	}
	payload := uint64(size-8) - length
	type span struct{ start, end uint64 }
	spans := make([]span, 0, len(fields))
	var total uint64
	for name, raw := range fields {
		if name == "__metadata__" {
			if _, err := hfObject(raw); err != nil {
				return WeightInventory{}, err
			}
			continue
		}
		if name == "" {
			return fail("empty tensor name")
		}
		entry, err := hfObject(raw)
		if err != nil {
			return WeightInventory{}, err
		}
		var dt string
		var shape, offsets []*uint64
		if len(entry) != 3 || !hfRead(entry, "dtype", &dt) || dt != dtype || !hfRead(entry, "shape", &shape) || len(shape) > 64 || !hfRead(entry, "data_offsets", &offsets) || len(offsets) != 2 || offsets[0] == nil || offsets[1] == nil {
			return fail("invalid or unsupported tensor metadata")
		}
		count := uint64(1)
		for _, dim := range shape {
			if dim == nil || *dim == 0 || count > ^uint64(0) / *dim {
				return fail("invalid tensor dimensions")
			}
			count *= *dim
		}
		start, end := *offsets[0], *offsets[1]
		if count > ^uint64(0)/width || end < start || end > payload || end-start != count*width || total > ^uint64(0)-count {
			return fail("invalid tensor byte range")
		}
		if visit != nil && !visit(name) {
			return fail("tensor absent from index or assigned to another shard")
		}
		total += count
		spans = append(spans, span{start, end})
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	var cursor uint64
	for _, s := range spans {
		if s.start != cursor {
			return fail("tensor ranges overlap or have gaps")
		}
		cursor = s.end
	}
	if cursor != payload || len(spans) == 0 {
		return fail("weight inventory size or parameter mismatch")
	}
	return WeightInventory{Version: "ccp/weight-inventory/v1", EvidenceStatus: "HEADER_ONLY", HeaderSHA256: digest, WeightFormat: format, TensorCount: uint64(len(spans)), Parameters: total, PayloadBytes: payload}, nil
}
