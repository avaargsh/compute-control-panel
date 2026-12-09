package capacity

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
)

func testWeightFile(header string, payload int) ([]byte, string) {
	raw := make([]byte, 8+len(header)+payload)
	binary.LittleEndian.PutUint64(raw, uint64(len(header)))
	copy(raw[8:], header)
	return raw, fmt.Sprintf("%x", sha256.Sum256([]byte(header)))
}

func TestWeightInventory(t *testing.T) {
	const header = `{"a":{"dtype":"F16","shape":[2,3],"data_offsets":[0,12]},"b":{"dtype":"F16","shape":[],"data_offsets":[12,14]},"__metadata__":{"format":"pt"}}`
	raw, digest := testWeightFile(header, 14)
	got, err := VerifyWeightInventoryV1(bytes.NewReader(raw), int64(len(raw)), digest, "fp16", 7)
	if err != nil || got.TensorCount != 2 || got.Parameters != 7 || got.PayloadBytes != 14 || got.HeaderSHA256 != digest || got.EvidenceStatus != "HEADER_ONLY" {
		t.Fatalf("inventory: %+v %v", got, err)
	}
	if _, err := VerifyWeightInventoryV1(bytes.NewReader(raw), int64(len(raw)), digest, "fp16", 6); err == nil {
		t.Fatal("count mismatch accepted")
	}
	if _, err := VerifyWeightInventoryV1(bytes.NewReader(raw), int64(len(raw)), strings.Repeat("0", 64), "fp16", 7); err == nil {
		t.Fatal("digest mismatch accepted")
	}
	if _, err := VerifyWeightInventoryV1(bytes.NewReader(raw), int64(len(raw)), digest, "gptq-int4", 7); err == nil {
		t.Fatal("packed quantization accepted")
	}
}

func TestWeightInventoryRejectsMalformed(t *testing.T) {
	for name, header := range map[string]string{
		"duplicate tensor": `{"a":{"dtype":"F16","shape":[1],"data_offsets":[0,2]},"a":{"dtype":"F16","shape":[1],"data_offsets":[2,4]}}`,
		"duplicate field":  `{"a":{"dtype":"F16","shape":[2],"shape":[2],"data_offsets":[0,4]}}`,
		"gap":              `{"a":{"dtype":"F16","shape":[1],"data_offsets":[2,4]}}`,
		"overlap":          `{"a":{"dtype":"F16","shape":[1],"data_offsets":[0,2]},"b":{"dtype":"F16","shape":[2],"data_offsets":[0,4]}}`,
		"wrong bytes":      `{"a":{"dtype":"F16","shape":[3],"data_offsets":[0,4]}}`,
		"wrong dtype":      `{"a":{"dtype":"BF16","shape":[2],"data_offsets":[0,4]}}`,
		"zero dim":         `{"a":{"dtype":"F16","shape":[0],"data_offsets":[0,4]}}`,
		"overflow":         `{"a":{"dtype":"F16","shape":[18446744073709551615,2],"data_offsets":[0,4]}}`,
		"null shape":       `{"a":{"dtype":"F16","shape":null,"data_offsets":[0,4]}}`,
		"null offset":      `{"a":{"dtype":"F16","shape":[2],"data_offsets":[null,4]}}`,
		"trailing bytes":   `{"a":{"dtype":"F16","shape":[1],"data_offsets":[0,2]}}`,
		"unknown field":    `{"a":{"dtype":"F16","shape":[2],"data_offsets":[0,4],"extra":1}}`,
	} {
		t.Run(name, func(t *testing.T) {
			raw, digest := testWeightFile(header, 4)
			if got, err := VerifyWeightInventoryV1(bytes.NewReader(raw), int64(len(raw)), digest, "fp16", 2); err == nil || got != (WeightInventory{}) {
				t.Fatalf("accepted: %+v %v", got, err)
			}
		})
	}
}
