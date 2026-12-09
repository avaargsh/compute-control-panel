package capacity

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"sort"
)

// WeightInventory describes one unquantized Safetensors file. ContentSHA256
// is present only when the complete file matches an independent content pin.
// Neither a header nor a content digest authenticates model identity or runtime
// residency. Packed quantization is unsupported.
type WeightInventory struct {
	Version, EvidenceStatus, HeaderSHA256, WeightFormat string
	TensorCount, Parameters, PayloadBytes               uint64
	ContentSHA256                                       string `json:",omitempty"`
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

// VerifyWeightContentV1 checks the full file against an independent content
// pin, using the same streamed bytes for header validation and hashing. The
// file must be stable during the read. This does not authenticate the pin,
// checkpoint completeness or runtime residency.
func VerifyWeightContentV1(r io.ReaderAt, size int64, headerDigest, contentDigest, format string, expectedParameters uint64) (WeightInventory, error) {
	fail := func(reason string) (WeightInventory, error) { return WeightInventory{}, hfError(reason) }
	if expectedParameters == 0 {
		return fail("invalid weight content expectation")
	}
	return inspectWeightContentV1(r, size, headerDigest, contentDigest, format, expectedParameters, nil)
}

// inspectWeightContentV1 shares the streaming path with sharded inventory.
// A zero expectedParameters leaves the total-count check to the shard caller.
func inspectWeightContentV1(r io.ReaderAt, size int64, headerDigest, contentDigest, format string, expectedParameters uint64, visit func(string) bool) (WeightInventory, error) {
	fail := func(reason string) (WeightInventory, error) { return WeightInventory{}, hfError(reason) }
	if r == nil || size < 8 || !hfHex(headerDigest, 32) || !hfHex(contentDigest, 32) {
		return fail("invalid weight content expectation")
	}
	hash := sha256.New()
	stream := io.TeeReader(io.NewSectionReader(r, 0, size), hash)
	var prefix [8]byte
	if _, err := io.ReadFull(stream, prefix[:]); err != nil {
		return fail("unreadable weight content prefix")
	}
	length := binary.LittleEndian.Uint64(prefix[:])
	if length == 0 || length > MaxHFConfigBytes || length > uint64(size-8) {
		return fail("invalid weight header length")
	}
	// Only the bounded header is retained. The existing inventory parser
	// needs no payload bytes when checking metadata against the file size.
	snapshot := make([]byte, 8+int(length))
	copy(snapshot, prefix[:])
	if _, err := io.ReadFull(stream, snapshot[8:]); err != nil {
		return fail("unreadable weight content header")
	}
	inventory, err := inspectWeightInventoryV1(bytes.NewReader(snapshot), size, headerDigest, format, visit)
	if err != nil {
		return WeightInventory{}, err
	}
	if expectedParameters != 0 && inventory.Parameters != expectedParameters {
		return fail("weight inventory size or parameter mismatch")
	}
	n, err := io.Copy(io.Discard, stream)
	if err != nil || n != size-int64(len(snapshot)) {
		return fail("incomplete weight content")
	}
	var extra [1]byte
	if n, err := r.ReadAt(extra[:], size); n != 0 || err != io.EOF {
		return fail("weight content size mismatch")
	}
	if fmt.Sprintf("%x", hash.Sum(nil)) != contentDigest {
		return fail("weight content digest mismatch")
	}
	inventory.ContentSHA256 = contentDigest
	inventory.EvidenceStatus = "CONTENT_DIGEST_MATCH"
	return inventory, nil
}
